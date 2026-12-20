//go:build !windows

package main

type trayApp struct{}

func startTray(cfg Config, configPath string, restartCh, quitCh chan<- struct{}) (*trayApp, error) {
	return nil, nil
}

func (app *trayApp) Close() {}
