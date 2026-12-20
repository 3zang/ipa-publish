package main

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestCgBIIconIsConvertedToStandardPNG(t *testing.T) {
	root := t.TempDir()
	ipaPath := filepath.Join(root, "CgBI.ipa")
	createCgBITestIPA(t, ipaPath, map[string][]byte{
		"AppIcon60x60@2x.png": makeTestCgBIPNG(t, 64, 64),
	})

	info, err := os.Stat(ipaPath)
	if err != nil {
		t.Fatal(err)
	}
	app, err := parseIPA(ipaPath, "CgBI.ipa", info.Size(), info.ModTime())
	if err != nil {
		t.Fatal(err)
	}
	if !app.HasIcon || len(app.IconPNG) == 0 {
		t.Fatal("CgBI icon was not extracted")
	}
	if bytes.Contains(app.IconPNG, []byte("CgBI")) {
		t.Fatal("converted icon still contains the CgBI chunk")
	}

	img, format, err := image.Decode(bytes.NewReader(app.IconPNG))
	if err != nil || format != "png" {
		t.Fatalf("converted icon is not a standard PNG: format=%q err=%v", format, err)
	}
	if got := img.Bounds().Size(); got.X != 64 || got.Y != 64 {
		t.Fatalf("converted icon size = %v, want 64x64", got)
	}

	opaque := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	if opaque != (color.NRGBA{R: 10, G: 100, B: 240, A: 255}) {
		t.Fatalf("opaque pixel = %+v, want RGBA(10,100,240,255)", opaque)
	}
	partial := color.NRGBAModel.Convert(img.At(5, 5)).(color.NRGBA)
	if absInt(int(partial.R)-200) > 2 || absInt(int(partial.G)-100) > 2 || absInt(int(partial.B)-50) > 2 || partial.A != 128 {
		t.Fatalf("semi-transparent pixel = %+v, want approximately RGBA(200,100,50,128)", partial)
	}

	appServer, err := NewAppServer(Config{Directory: root, Port: 8080, Bind: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	assertPNG(t, appServer.Handler(), "http://127.0.0.1:8080/icon/"+app.ID+".png")
}

func TestCgBIInvalidPreferredIconFallsBack(t *testing.T) {
	root := t.TempDir()
	ipaPath := filepath.Join(root, "Fallback.ipa")
	createCgBITestIPA(t, ipaPath, map[string][]byte{
		"AppIcon60x60.png":    makeBrokenCgBIPNG(64, 64),
		"AppIcon60x60@2x.png": makeTestCgBIPNG(t, 64, 64),
	})

	info, err := os.Stat(ipaPath)
	if err != nil {
		t.Fatal(err)
	}
	app, err := parseIPA(ipaPath, "Fallback.ipa", info.Size(), info.ModTime())
	if err != nil {
		t.Fatal(err)
	}
	if !app.HasIcon {
		t.Fatal("fallback icon was not extracted")
	}
	if _, format, err := image.Decode(bytes.NewReader(app.IconPNG)); err != nil || format != "png" {
		t.Fatalf("fallback icon is not a valid PNG: format=%q err=%v", format, err)
	}
}

func createCgBITestIPA(t *testing.T, target string, icons map[string][]byte) {
	t.Helper()
	file, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	writer := zip.NewWriter(file)
	info, err := writer.Create("Payload/Test.app/Info.plist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := info.Write([]byte(testInfoPlist)); err != nil {
		t.Fatal(err)
	}
	for name, data := range icons {
		icon, err := writer.Create("Payload/Test.app/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := icon.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func makeTestCgBIPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	raw := make([]byte, 0, height*(1+width*4))
	for y := 0; y < height; y++ {
		raw = append(raw, 0)
		for x := 0; x < width; x++ {
			pixel := color.NRGBA{R: 10, G: 100, B: 240, A: 255}
			if x == 5 && y == 5 {
				pixel = color.NRGBA{R: 200, G: 100, B: 50, A: 128}
			}
			raw = append(raw,
				premultiplyTestChannel(pixel.B, pixel.A),
				premultiplyTestChannel(pixel.G, pixel.A),
				premultiplyTestChannel(pixel.R, pixel.A),
				pixel.A,
			)
		}
	}

	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	output.WriteString(pngSignature)
	writePNGChunk(&output, "CgBI", []byte{0x50, 0x00, 0x20, 0x02})
	writePNGChunk(&output, "IHDR", makeTestIHDR(width, height))
	writePNGChunk(&output, "IDAT", compressed.Bytes())
	writePNGChunk(&output, "IEND", nil)
	return output.Bytes()
}

func makeBrokenCgBIPNG(width, height int) []byte {
	var output bytes.Buffer
	output.WriteString(pngSignature)
	writePNGChunk(&output, "CgBI", []byte{0x50, 0x00, 0x20, 0x02})
	writePNGChunk(&output, "IHDR", makeTestIHDR(width, height))
	writePNGChunk(&output, "IDAT", []byte{0xff, 0xff, 0xff, 0xff})
	writePNGChunk(&output, "IEND", nil)
	return output.Bytes()
}

func makeTestIHDR(width, height int) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(width))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(height))
	ihdr[8] = 8
	ihdr[9] = 6
	return ihdr
}

func premultiplyTestChannel(value, alpha byte) byte {
	return byte((int(value)*int(alpha) + 127) / 255)
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}
