package main

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const defaultConfigText = `; IPA 发布器配置
; 请将此文件与 IPA发布器.exe 放在同一目录。

[server]
; 要发布并扫描 IPA 的目录。相对路径以 config.ini 所在目录为基准。
directory = ipas

; HTTP 监听端口。
port = 8080

; 监听地址。0.0.0.0 表示允许局域网设备访问；127.0.0.1 表示仅本机访问。
bind = 0.0.0.0

; 启动后自动打开浏览器。
open_browser = true

; 可选：当服务通过 HTTPS 反向代理对外提供时，填写外部访问地址。
; 例如：public_url = https://ipa.example.com
; 留空时自动使用当前访问地址或本机局域网 IP。
public_url =

; 可选：通过反向代理在子路径下提供访问时填写。
; 例如 base_path = /install，可同时访问 /install/ 和根路径。
base_path =

; 上传密钥。外部客户端携带此密钥后，可通过 POST /api/upload 上传 IPA。
; 留空时禁用 HTTP 上传。
upload_pass =

; 是否显示文件目录入口。设为 false 后，/files/ 也会停止对外提供。
show_file_directory = true
`

type Config struct {
	Directory         string
	Port              int
	Bind              string
	OpenBrowser       bool
	PublicURL         string
	BasePath          string
	UploadPass        string
	HideFileDirectory bool
	ConfigDir         string
	StatsPath         string
}

func ensureConfig(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, []byte(defaultConfigText), 0o644)
}

func loadConfig(path string) (Config, error) {
	if err := ensureConfig(path); err != nil {
		return Config{}, fmt.Errorf("创建 config.ini 失败: %w", err)
	}

	cfg := Config{
		Directory:   "ipas",
		Port:        8080,
		Bind:        "0.0.0.0",
		OpenBrowser: true,
		ConfigDir:   filepath.Dir(path),
	}

	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("打开 config.ini 失败: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\uFEFF"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			continue
		}

		idx := strings.IndexAny(line, "=:")
		if idx < 0 {
			return Config{}, fmt.Errorf("config.ini 第 %d 行格式错误，应为 key = value", lineNo)
		}

		key := strings.ToLower(strings.TrimSpace(line[:idx]))
		value := strings.TrimSpace(line[idx+1:])
		value = strings.Trim(value, `"'`)

		switch key {
		case "directory", "dir":
			if value == "" {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 directory 不能为空", lineNo)
			}
			cfg.Directory = os.ExpandEnv(value)
		case "port":
			port, err := strconv.Atoi(value)
			if err != nil || port < 1 || port > 65535 {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 port 必须是 1-65535 之间的整数", lineNo)
			}
			cfg.Port = port
		case "bind", "address":
			if value == "" {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 bind 不能为空", lineNo)
			}
			cfg.Bind = value
		case "open_browser":
			parsed, err := parseConfigBool(value)
			if err != nil {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 open_browser 无效: %w", lineNo, err)
			}
			cfg.OpenBrowser = parsed
		case "public_url":
			cfg.PublicURL = strings.TrimRight(strings.TrimSpace(value), "/")
		case "base_path", "basepath":
			basePath, err := normalizeBasePath(value)
			if err != nil {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 base_path 无效: %w", lineNo, err)
			}
			cfg.BasePath = basePath
		case "upload_pass":
			cfg.UploadPass = value
		case "show_file_directory", "show_files":
			parsed, err := parseConfigBool(value)
			if err != nil {
				return Config{}, fmt.Errorf("config.ini 第 %d 行 %s 无效: %w", lineNo, key, err)
			}
			cfg.HideFileDirectory = !parsed
		}
	}
	if err := scanner.Err(); err != nil {
		return Config{}, fmt.Errorf("读取 config.ini 失败: %w", err)
	}

	if cfg.PublicURL != "" && !strings.HasPrefix(strings.ToLower(cfg.PublicURL), "http://") && !strings.HasPrefix(strings.ToLower(cfg.PublicURL), "https://") {
		return Config{}, fmt.Errorf("config.ini 中 public_url 必须以 http:// 或 https:// 开头")
	}

	if !filepath.IsAbs(cfg.Directory) {
		cfg.Directory = filepath.Join(cfg.ConfigDir, cfg.Directory)
	}
	cfg.Directory = filepath.Clean(cfg.Directory)

	if err := os.MkdirAll(cfg.Directory, 0o755); err != nil {
		return Config{}, fmt.Errorf("创建发布目录失败: %w", err)
	}

	return cfg, nil
}

func normalizeBasePath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return "", nil
	}
	if strings.ContainsAny(value, "\\?#\x00") {
		return "", fmt.Errorf("只能填写 URL 路径，不能包含反斜杠、查询参数或片段")
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	for _, part := range strings.Split(strings.Trim(value, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("不能包含空路径段、. 或 ..")
		}
	}
	clean := path.Clean(value)
	if clean == "/" {
		return "", nil
	}
	return clean, nil
}

func parseConfigBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on", "y":
		return true, nil
	case "0", "false", "no", "off", "n":
		return false, nil
	default:
		return false, fmt.Errorf("应为 true/false")
	}
}
