//go:build !windows

package main

func scheduleConsoleAutoHide() bool {
	return false
}
