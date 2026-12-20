//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	trayWindowClass = "IPAPublisherTrayWindow"
	trayWindowTitle = "IPA 发布器"
	trayIconID      = 1
	trayCallbackMsg = wmApp + 1

	wmApp           = 0x8000
	wmNull          = 0x0000
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	wsPopup         = 0x80000000
	wsExToolWindow  = 0x00000080
	nimAdd          = 0x00000000
	nimModify       = 0x00000001
	nimDelete       = 0x00000002
	nifMessage      = 0x00000001
	nifIcon         = 0x00000002
	nifTip          = 0x00000004
	idiApplication  = 32512
	mfString        = 0x00000000
	mfChecked       = 0x00000008
	mfSeparator     = 0x00000800
	tpmRightButton  = 0x00000002
	tpmNoNotify     = 0x00000080
	tpmReturnCmd    = 0x0100
	mbOK            = 0x00000000
	mbIconError     = 0x00000010
	mbSetForeground = 0x00010000
	menuAutostart   = 1001
	menuRestart     = 1002
	menuExit        = 1003
)

const errorClassAlreadyExists syscall.Errno = 1410

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procRegisterWindowMsgW  = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procLoadIconW           = user32.NewProc("LoadIconW")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")

	trayWindowProc = syscall.NewCallback(trayWndProc)
	trayWindows    sync.Map
	taskbarCreated uint32
)

type trayApp struct {
	cfg        Config
	configPath string
	restartCh  chan<- struct{}
	quitCh     chan<- struct{}
	hwnd       syscall.Handle
	icon       syscall.Handle
	done       chan struct{}
	closeOnce  sync.Once
}

type point struct {
	x int32
	y int32
}

type message struct {
	hwnd    syscall.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type windowClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   syscall.Handle
	icon       syscall.Handle
	cursor     syscall.Handle
	background syscall.Handle
	menuName   *uint16
	className  *uint16
	smallIcon  syscall.Handle
}

type notifyIconData struct {
	size             uint32
	hwnd             syscall.Handle
	id               uint32
	flags            uint32
	callbackMessage  uint32
	icon             syscall.Handle
	tip              [128]uint16
	state            uint32
	stateMask        uint32
	info             [256]uint16
	timeoutOrVersion uint32
	infoTitle        [64]uint16
	infoFlags        uint32
	guidItem         syscall.GUID
	balloonIcon      syscall.Handle
}

func startTray(cfg Config, configPath string, restartCh, quitCh chan<- struct{}) (*trayApp, error) {
	app := &trayApp{
		cfg:        cfg,
		configPath: configPath,
		restartCh:  restartCh,
		quitCh:     quitCh,
		done:       make(chan struct{}),
	}
	ready := make(chan error, 1)
	go app.messageLoop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return app, nil
}

func (app *trayApp) messageLoop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(app.done)

	instance, _, _ := procGetModuleHandleW.Call(0)
	icon, _, iconErr := procLoadIconW.Call(0, idiApplication)
	if icon == 0 {
		ready <- fmt.Errorf("加载托盘图标失败: %v", iconErr)
		return
	}
	app.icon = syscall.Handle(icon)

	className, _ := syscall.UTF16PtrFromString(trayWindowClass)
	windowTitle, _ := syscall.UTF16PtrFromString(trayWindowTitle)
	class := windowClassEx{
		size:      uint32(unsafe.Sizeof(windowClassEx{})),
		wndProc:   trayWindowProc,
		instance:  syscall.Handle(instance),
		icon:      app.icon,
		className: className,
	}
	atom, _, registerErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&class)))
	if atom == 0 && registerErr != errorClassAlreadyExists {
		ready <- fmt.Errorf("注册托盘窗口失败: %v", registerErr)
		return
	}

	hwnd, _, createErr := procCreateWindowExW.Call(
		wsExToolWindow,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowTitle)),
		wsPopup,
		0, 0, 0, 0,
		0, 0, instance, 0,
	)
	if hwnd == 0 {
		ready <- fmt.Errorf("创建托盘窗口失败: %v", createErr)
		return
	}
	app.hwnd = syscall.Handle(hwnd)
	trayWindows.Store(app.hwnd, app)

	taskbarName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	taskbarCreatedValue, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarName)))
	taskbarCreated = uint32(taskbarCreatedValue)

	if err := app.addIcon(); err != nil {
		trayWindows.Delete(app.hwnd)
		procDestroyWindow.Call(hwnd)
		ready <- err
		return
	}
	defer app.removeIcon()

	ready <- nil

	var msg message
	for {
		result, _, getErr := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(result) == -1 {
			fmt.Printf("托盘消息循环异常：%v\n", getErr)
			return
		}
		if result == 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (app *trayApp) addIcon() error {
	data := notifyIconData{
		size:            uint32(unsafe.Sizeof(notifyIconData{})),
		hwnd:            app.hwnd,
		id:              trayIconID,
		flags:           nifMessage | nifIcon | nifTip,
		callbackMessage: trayCallbackMsg,
		icon:            app.icon,
	}
	copy(data.tip[:], syscall.StringToUTF16(trayWindowTitle))

	ok, _, err := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&data)))
	if ok == 0 {
		ok, _, err = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&data)))
	}
	if ok == 0 {
		return fmt.Errorf("添加托盘图标失败: %v", err)
	}
	return nil
}

func (app *trayApp) removeIcon() {
	if app.hwnd == 0 {
		return
	}
	data := notifyIconData{
		size: uint32(unsafe.Sizeof(notifyIconData{})),
		hwnd: app.hwnd,
		id:   trayIconID,
	}
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&data)))
}

func (app *trayApp) Close() {
	app.closeOnce.Do(func() {
		if app.hwnd != 0 {
			procPostMessageW.Call(uintptr(app.hwnd), wmClose, 0, 0)
		}
		<-app.done
	})
}

func (app *trayApp) showMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	enabled, err := isAutostartEnabled(app.configPath)
	if err != nil {
		fmt.Printf("读取开机自启状态失败：%v\n", err)
	}
	autostartFlags := uintptr(mfString)
	if enabled {
		autostartFlags |= mfChecked
	}
	appendMenuItem(menu, autostartFlags, menuAutostart, "开机自启")
	appendMenuItem(menu, mfSeparator, 0, "")
	appendMenuItem(menu, mfString, menuRestart, "重启")
	appendMenuItem(menu, mfSeparator, 0, "")
	appendMenuItem(menu, mfString, menuExit, "退出")

	var cursor point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&cursor)))
	procSetForegroundWindow.Call(uintptr(app.hwnd))
	command, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmRightButton|tpmNoNotify|tpmReturnCmd,
		uintptr(cursor.x),
		uintptr(cursor.y),
		0,
		uintptr(app.hwnd),
		0,
	)
	procPostMessageW.Call(uintptr(app.hwnd), wmNull, 0, 0)
	if command != 0 {
		app.handleMenuCommand(uint32(command))
	}
}

func appendMenuItem(menu, flags, id uintptr, label string) {
	var labelPtr *uint16
	if label != "" {
		labelPtr, _ = syscall.UTF16PtrFromString(label)
	}
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(labelPtr)))
}

func (app *trayApp) handleMenuCommand(command uint32) {
	switch command {
	case menuAutostart:
		enabled, err := isAutostartEnabled(app.configPath)
		if err != nil {
			showTrayError("读取开机自启状态失败", err.Error())
			return
		}
		if err := setAutostartEnabled(!enabled, app.configPath); err != nil {
			showTrayError("设置开机自启失败", err.Error())
			return
		}
	case menuRestart:
		select {
		case app.restartCh <- struct{}{}:
		default:
		}
	case menuExit:
		select {
		case app.quitCh <- struct{}{}:
		default:
		}
	}
}

func showTrayError(title, text string) {
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	textPtr, _ := syscall.UTF16PtrFromString(text)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), mbOK|mbIconError|mbSetForeground)
}

func trayWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	value, ok := trayWindows.Load(hwnd)
	if ok {
		app := value.(*trayApp)
		switch msg {
		case trayCallbackMsg:
			switch uint32(lParam & 0xffff) {
			case wmLButtonDblClk:
				target := browserURL(app.cfg)
				go func() {
					if err := openBrowser(target); err != nil {
						fmt.Printf("无法打开浏览器：%v\n请手动访问 %s\n", err, target)
					}
				}()
				return 0
			case wmRButtonUp:
				app.showMenu()
				return 0
			}
		case wmCommand:
			app.handleMenuCommand(uint32(wParam & 0xffff))
			return 0
		case wmClose:
			app.removeIcon()
			procDestroyWindow.Call(uintptr(hwnd))
			return 0
		case wmDestroy:
			trayWindows.Delete(hwnd)
			procPostQuitMessage.Call(0)
			return 0
		}
	}

	if msg == taskbarCreated && taskbarCreated != 0 {
		if ok {
			if err := value.(*trayApp).addIcon(); err != nil {
				fmt.Printf("恢复托盘图标失败：%v\n", err)
			}
		}
		return 0
	}

	result, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}
