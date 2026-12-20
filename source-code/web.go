package main

import (
	"embed"
	"io/fs"
)

//go:embed web/*
var embeddedWeb embed.FS

var webAssets fs.FS

func init() {
	sub, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		panic(err)
	}
	webAssets = sub
}
