package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const version = "1.2.1"

func main() {
	configFlag := flag.String("config", "", "config.ini 路径（默认使用程序同目录下的 config.ini）")
	autostartFlag := flag.Bool("autostart", false, "由开机自启启动，不自动打开浏览器")
	showVersion := flag.Bool("version", false, "显示版本号")
	flag.Parse()

	if *showVersion {
		fmt.Printf("IPA 发布器 %s\n", version)
		return
	}

	configPath, err := resolveConfigPath(*configFlag)
	if err != nil {
		exitWithError(err)
	}
	if err := run(configPath, *autostartFlag); err != nil {
		exitWithError(err)
	}
}

func exitWithError(err error) {
	fmt.Fprintf(os.Stderr, "\n启动失败：%v\n", err)
	fmt.Fprintln(os.Stderr, "请检查 config.ini、发布目录和端口占用情况。")
	fmt.Fprintln(os.Stderr, "按回车键退出……")
	_, _ = fmt.Scanln()
	os.Exit(1)
}

func resolveConfigPath(flagValue string) (string, error) {
	path := strings.TrimSpace(flagValue)
	if path == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("无法获取程序路径: %w", err)
		}
		path = filepath.Join(filepath.Dir(executable), "config.ini")
	} else if !filepath.IsAbs(path) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("解析配置文件路径失败: %w", err)
		}
		path = absolute
	}
	return filepath.Clean(path), nil
}

func run(configPath string, autostart bool) error {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	server, err := NewAppServer(cfg)
	if err != nil {
		return err
	}

	result, err := server.catalog.Scan()
	if err != nil {
		return err
	}

	address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("监听 %s 失败（端口可能已被占用）: %w", address, err)
	}
	defer listener.Close()

	autoHideConsole := scheduleConsoleAutoHide()
	printBanner(cfg, len(result.Apps), len(result.Errors), autoHideConsole)

	httpServer := &http.Server{
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	shutdownContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	restartRequested := make(chan struct{}, 1)
	quitRequested := make(chan struct{}, 1)
	tray, trayErr := startTray(cfg, configPath, restartRequested, quitRequested)
	if trayErr != nil {
		fmt.Printf("托盘图标启动失败：%v\n", trayErr)
		fmt.Println("HTTP 服务仍会继续运行。")
	} else if tray != nil {
		defer tray.Close()
	}

	serveError := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveError <- err
			return
		}
		serveError <- nil
	}()

	if cfg.OpenBrowser && !autostart {
		target := browserURL(cfg)
		go func() {
			time.Sleep(350 * time.Millisecond)
			if err := openBrowser(target); err != nil {
				fmt.Printf("无法自动打开浏览器：%v\n请手动访问 %s\n", err, target)
			}
		}()
	}

	select {
	case err := <-serveError:
		if err != nil {
			return fmt.Errorf("HTTP 服务异常退出: %w", err)
		}
		return nil
	case <-shutdownContext.Done():
		fmt.Println("\n正在停止服务……")
		if err := stopHTTPServer(httpServer, listener); err != nil {
			return err
		}
		fmt.Println("服务已停止。")
		return nil
	case <-quitRequested:
		fmt.Println("\n正在退出……")
		if err := stopHTTPServer(httpServer, listener); err != nil {
			return err
		}
		if tray != nil {
			tray.Close()
		}
		fmt.Println("程序已退出。")
		return nil
	case <-restartRequested:
		fmt.Println("\n正在重启应用……")
		if err := stopHTTPServer(httpServer, listener); err != nil {
			return err
		}
		if tray != nil {
			tray.Close()
		}
		if err := relaunch(configPath); err != nil {
			return fmt.Errorf("重启失败: %w", err)
		}
		fmt.Println("新进程已启动。")
		return nil
	}
}

func stopHTTPServer(httpServer *http.Server, listener net.Listener) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		_ = httpServer.Close()
		_ = listener.Close()
		return fmt.Errorf("关闭服务失败: %w", err)
	}
	_ = listener.Close()
	return nil
}

func relaunch(configPath string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取程序路径失败: %w", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return fmt.Errorf("解析程序路径失败: %w", err)
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("解析配置文件路径失败: %w", err)
	}

	command := exec.Command(executable, "-config", configPath, "-autostart")
	command.Dir = filepath.Dir(executable)
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

func printBanner(cfg Config, appCount, issueCount int, autoHideConsole bool) {
	fmt.Println("")
	fmt.Println("  IPA 发布器 " + version)
	fmt.Println("  ─────────────────────────────────────")
	fmt.Printf("  发布目录：%s\n", cfg.Directory)
	fmt.Printf("  已发现：%d 个应用", appCount)
	if issueCount > 0 {
		fmt.Printf("，%d 个文件解析失败", issueCount)
	}
	fmt.Println("")
	fmt.Println("")
	fmt.Println("  本机访问：")
	fmt.Printf("    http://127.0.0.1:%d\n", cfg.Port)

	if cfg.PublicURL != "" {
		fmt.Println("")
		fmt.Println("  对外访问：")
		fmt.Printf("    %s\n", cfg.PublicURL)
	} else if !isLoopbackHost(cfg.Bind) {
		ips := accessIPv4s(cfg)
		if len(ips) > 0 {
			fmt.Println("")
			fmt.Println("  局域网访问（iPhone 请使用以下地址）：")
			for _, ip := range ips {
				fmt.Printf("    http://%s:%d\n", formatHost(ip), cfg.Port)
			}
		}
	}

	fmt.Println("")
	fmt.Println("  托盘图标：双击打开网页，右键选择开机自启、重启或退出。")
	if autoHideConsole {
		fmt.Println("  当前窗口将在 20 秒后自动隐藏；服务会继续在后台运行。")
	}
	fmt.Println("  按 Ctrl+C 停止服务。")
	fmt.Println("")
}

func accessIPv4s(cfg Config) []string {
	if ip := net.ParseIP(strings.Trim(cfg.Bind, "[]")); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
		return []string{ip.String()}
	}
	return localIPv4s()
}

func browserURL(cfg Config) string {
	if cfg.PublicURL != "" {
		return cfg.PublicURL
	}
	if ip := net.ParseIP(strings.Trim(cfg.Bind, "[]")); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
		return fmt.Sprintf("http://%s:%d", formatHost(ip.String()), cfg.Port)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
}

func openBrowser(target string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", target).Start()
	case "darwin":
		return exec.Command("open", target).Start()
	default:
		return exec.Command("xdg-open", target).Start()
	}
}
