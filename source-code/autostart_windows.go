//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	autostartValueName = "IPAPublisher"
	autostartRunKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
)

var (
	advapi32            = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
	procRegSetValueExW  = advapi32.NewProc("RegSetValueExW")
	procRegDeleteValueW = advapi32.NewProc("RegDeleteValueW")
)

func autostartCommand(configPath string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("获取程序路径失败: %w", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return "", fmt.Errorf("解析程序路径失败: %w", err)
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return "", fmt.Errorf("解析配置文件路径失败: %w", err)
	}
	return fmt.Sprintf(`"%s" -config "%s" -autostart`, filepath.Clean(executable), filepath.Clean(configPath)), nil
}

func isAutostartEnabled(configPath string) (bool, error) {
	expected, err := autostartCommand(configPath)
	if err != nil {
		return false, err
	}

	subkey, _ := syscall.UTF16PtrFromString(autostartRunKey)
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subkey, 0, syscall.KEY_QUERY_VALUE, &key); err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
			return false, nil
		}
		return false, fmt.Errorf("打开自启注册表失败: %w", err)
	}
	defer syscall.RegCloseKey(key)

	valueName, _ := syscall.UTF16PtrFromString(autostartValueName)
	var valueType uint32
	var size uint32
	if err := syscall.RegQueryValueEx(key, valueName, nil, &valueType, nil, &size); err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
			return false, nil
		}
		return false, fmt.Errorf("读取自启注册表失败: %w", err)
	}
	if valueType != uint32(syscall.REG_SZ) || size == 0 {
		return false, nil
	}

	buffer := make([]uint16, size/2+1)
	if err := syscall.RegQueryValueEx(key, valueName, nil, &valueType, (*byte)(unsafe.Pointer(&buffer[0])), &size); err != nil {
		return false, fmt.Errorf("读取自启命令失败: %w", err)
	}
	if valueType != uint32(syscall.REG_SZ) {
		return false, nil
	}
	value := strings.TrimSpace(syscall.UTF16ToString(buffer))
	return strings.EqualFold(value, expected), nil
}

func setAutostartEnabled(enabled bool, configPath string) error {
	if enabled {
		return addAutostart(configPath)
	}
	return removeAutostart()
}

func addAutostart(configPath string) error {
	command, err := autostartCommand(configPath)
	if err != nil {
		return err
	}
	subkey, _ := syscall.UTF16PtrFromString(autostartRunKey)
	var key syscall.Handle
	var disposition uint32
	result, _, _ := procRegCreateKeyExW.Call(
		uintptr(syscall.HKEY_CURRENT_USER),
		uintptr(unsafe.Pointer(subkey)),
		0,
		0,
		0,
		uintptr(syscall.KEY_SET_VALUE),
		0,
		uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&disposition)),
	)
	if result != 0 {
		return fmt.Errorf("创建自启注册表项失败: %w", syscall.Errno(result))
	}
	defer syscall.RegCloseKey(key)

	valueName, _ := syscall.UTF16PtrFromString(autostartValueName)
	data := syscall.StringToUTF16(command)
	result, _, _ = procRegSetValueExW.Call(
		uintptr(key),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(syscall.REG_SZ),
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)*2),
	)
	if result != 0 {
		return fmt.Errorf("写入自启命令失败: %w", syscall.Errno(result))
	}
	return nil
}

func removeAutostart() error {
	subkey, _ := syscall.UTF16PtrFromString(autostartRunKey)
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subkey, 0, syscall.KEY_SET_VALUE, &key); err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
			return nil
		}
		return fmt.Errorf("打开自启注册表失败: %w", err)
	}
	defer syscall.RegCloseKey(key)

	valueName, _ := syscall.UTF16PtrFromString(autostartValueName)
	result, _, _ := procRegDeleteValueW.Call(uintptr(key), uintptr(unsafe.Pointer(valueName)))
	if result != 0 && !errors.Is(syscall.Errno(result), syscall.ERROR_FILE_NOT_FOUND) {
		return fmt.Errorf("删除自启命令失败: %w", syscall.Errno(result))
	}
	return nil
}
