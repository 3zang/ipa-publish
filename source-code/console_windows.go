//go:build windows

package main

import (
	"syscall"
	"time"
	"unsafe"
)

const (
	swHide                  = 0
	consoleAutoHideDelay    = 20 * time.Second
	consoleProcessListLimit = 32
)

var (
	consoleKernel32           = syscall.NewLazyDLL("kernel32.dll")
	consoleUser32             = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow      = consoleKernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcessList = consoleKernel32.NewProc("GetConsoleProcessList")
	procShowWindow            = consoleUser32.NewProc("ShowWindow")
	procFreeConsole           = consoleKernel32.NewProc("FreeConsole")
)

// scheduleConsoleAutoHide hides the console only when this process owns it,
// which is the normal result of double-clicking the executable. When launched
// from an existing terminal, the terminal is shared and must stay visible.
func scheduleConsoleAutoHide() bool {
	if !ownsConsole() {
		return false
	}

	go func() {
		time.Sleep(consoleAutoHideDelay)
		if !ownsConsole() {
			return
		}

		window, _, _ := procGetConsoleWindow.Call()
		if window != 0 {
			_, _, _ = procShowWindow.Call(window, swHide)
		}

		// FreeConsole also closes the tab when Windows Terminal hosts the console.
		_, _, _ = procFreeConsole.Call()
	}()
	return true
}

func ownsConsole() bool {
	var processes [consoleProcessListLimit]uint32
	count, _, _ := procGetConsoleProcessList.Call(
		uintptr(unsafe.Pointer(&processes[0])),
		uintptr(len(processes)),
	)
	return count == 1
}
