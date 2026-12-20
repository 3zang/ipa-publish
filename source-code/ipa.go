package main

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"howett.net/plist"
)

const (
	maxInfoPlistBytes = 8 << 20
	maxIconBytes      = 20 << 20
	maxIconPixels     = 16_000_000
	maxIconDimension  = 8192
)

type App struct {
	ID           string
	Name         string
	BundleID     string
	Version      string
	BuildVersion string
	MinimumOS    string
	FileName     string
	RelativePath string
	FilePath     string
	Size         int64
	ModTime      time.Time
	HasIcon      bool
	IconPNG      []byte
}

type ScanIssue struct {
	File    string `json:"file"`
	Message string `json:"message"`
}

type ScanResult struct {
	Apps   []*App
	Errors []ScanIssue
}

type cacheEntry struct {
	size    int64
	modTime time.Time
	app     *App
	err     string
}

type Catalog struct {
	root string

	mu      sync.Mutex
	cache   map[string]*cacheEntry
	byID    map[string]*App
	scanned bool
}

func NewCatalog(root string) *Catalog {
	return &Catalog{
		root:  filepath.Clean(root),
		cache: make(map[string]*cacheEntry),
		byID:  make(map[string]*App),
	}
}

func (c *Catalog) Scan() (ScanResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	rootInfo, err := os.Stat(c.root)
	if err != nil {
		return ScanResult{}, fmt.Errorf("读取发布目录失败: %w", err)
	}
	if !rootInfo.IsDir() {
		return ScanResult{}, fmt.Errorf("发布目录不是文件夹: %s", c.root)
	}

	type ipaFile struct {
		rel     string
		abs     string
		size    int64
		modTime time.Time
	}

	var files []ipaFile
	var issues []ScanIssue
	walkErr := filepath.WalkDir(c.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			issues = append(issues, ScanIssue{File: p, Message: walkErr.Error()})
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".ipa") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			issues = append(issues, ScanIssue{File: p, Message: err.Error()})
			return nil
		}
		rel, err := filepath.Rel(c.root, p)
		if err != nil {
			issues = append(issues, ScanIssue{File: p, Message: err.Error()})
			return nil
		}
		files = append(files, ipaFile{
			rel:     filepath.ToSlash(rel),
			abs:     p,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		return nil
	})
	if walkErr != nil {
		return ScanResult{}, fmt.Errorf("遍历发布目录失败: %w", walkErr)
	}

	sort.Slice(files, func(i, j int) bool {
		return strings.ToLower(files[i].rel) < strings.ToLower(files[j].rel)
	})

	nextCache := make(map[string]*cacheEntry, len(files))
	nextByID := make(map[string]*App, len(files))
	apps := make([]*App, 0, len(files))

	for _, file := range files {
		entry, ok := c.cache[file.rel]
		if !ok || entry.size != file.size || !entry.modTime.Equal(file.modTime) {
			app, parseErr := parseIPA(file.abs, file.rel, file.size, file.modTime)
			entry = &cacheEntry{size: file.size, modTime: file.modTime}
			if parseErr != nil {
				entry.err = parseErr.Error()
			} else {
				entry.app = app
			}
		}
		nextCache[file.rel] = entry
		if entry.err != "" {
			issues = append(issues, ScanIssue{File: file.rel, Message: entry.err})
			continue
		}
		if entry.app != nil {
			apps = append(apps, entry.app)
			nextByID[entry.app.ID] = entry.app
		}
	}

	sort.Slice(apps, func(i, j int) bool {
		left := strings.ToLower(apps[i].Name)
		right := strings.ToLower(apps[j].Name)
		if left != right {
			return left < right
		}
		if !apps[i].ModTime.Equal(apps[j].ModTime) {
			return apps[i].ModTime.After(apps[j].ModTime)
		}
		return strings.ToLower(apps[i].RelativePath) < strings.ToLower(apps[j].RelativePath)
	})

	c.cache = nextCache
	c.byID = nextByID
	c.scanned = true
	return ScanResult{Apps: apps, Errors: issues}, nil
}

func (c *Catalog) Find(id string) (*App, bool) {
	c.mu.Lock()
	if c.scanned {
		app, ok := c.byID[id]
		c.mu.Unlock()
		return app, ok
	}
	c.mu.Unlock()

	if _, err := c.Scan(); err != nil {
		return nil, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	app, ok := c.byID[id]
	return app, ok
}

func parseIPA(absPath, relativePath string, size int64, modTime time.Time) (*App, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, fmt.Errorf("无法打开 IPA: %w", err)
	}
	defer zr.Close()

	infoFile, appPrefix := findMainInfoPlist(zr)
	if infoFile == nil {
		return nil, fmt.Errorf("IPA 中未找到 Payload/*.app/Info.plist")
	}

	infoBytes, err := readZipFile(infoFile, maxInfoPlistBytes)
	if err != nil {
		return nil, fmt.Errorf("读取 Info.plist 失败: %w", err)
	}

	var info map[string]interface{}
	if _, err := plist.Unmarshal(infoBytes, &info); err != nil {
		return nil, fmt.Errorf("解析 Info.plist 失败: %w", err)
	}

	bundleID := plistString(info["CFBundleIdentifier"])
	if bundleID == "" {
		return nil, fmt.Errorf("Info.plist 缺少 CFBundleIdentifier")
	}

	fileName := path.Base(strings.ReplaceAll(relativePath, "\\", "/"))
	name := plistString(info["CFBundleDisplayName"])
	if name == "" {
		name = plistString(info["CFBundleName"])
	}
	if name == "" {
		name = strings.TrimSuffix(fileName, filepath.Ext(fileName))
	}

	version := plistString(info["CFBundleShortVersionString"])
	buildVersion := plistString(info["CFBundleVersion"])
	if version == "" {
		version = buildVersion
	}
	if version == "" {
		version = "1.0"
	}

	app := &App{
		ID:           appID(relativePath),
		Name:         name,
		BundleID:     bundleID,
		Version:      version,
		BuildVersion: buildVersion,
		MinimumOS:    plistString(info["MinimumOSVersion"]),
		FileName:     fileName,
		RelativePath: relativePath,
		FilePath:     absPath,
		Size:         size,
		ModTime:      modTime,
	}

	icon, err := extractBestIcon(zr, appPrefix, iconNamesFromInfo(info))
	if err != nil {
		return nil, fmt.Errorf("读取应用图标失败: %w", err)
	}
	if len(icon) > 0 {
		app.IconPNG = icon
		app.HasIcon = true
	}

	return app, nil
}

func findMainInfoPlist(zr *zip.ReadCloser) (*zip.File, string) {
	var best *zip.File
	bestDepth := int(^uint(0) >> 1)
	bestPrefix := ""

	for _, file := range zr.File {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(file.Name, "\\", "/")), "/")
		parts := strings.Split(clean, "/")
		if len(parts) < 3 {
			continue
		}
		if !strings.EqualFold(parts[0], "Payload") || !strings.HasSuffix(strings.ToLower(parts[1]), ".app") {
			continue
		}
		if !strings.EqualFold(parts[len(parts)-1], "Info.plist") {
			continue
		}
		if len(parts) < bestDepth {
			best = file
			bestDepth = len(parts)
			bestPrefix = strings.Join(parts[:len(parts)-1], "/") + "/"
		}
	}
	return best, bestPrefix
}

func readZipFile(file *zip.File, maxBytes int64) ([]byte, error) {
	if file.UncompressedSize64 > uint64(maxBytes) {
		return nil, fmt.Errorf("文件超过 %d 字节限制", maxBytes)
	}
	rc, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("文件超过 %d 字节限制", maxBytes)
	}
	return data, nil
}

func appID(relativePath string) string {
	normalized := strings.ToLower(filepath.ToSlash(filepath.Clean(relativePath)))
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:8])
}

func iconNamesFromInfo(info map[string]interface{}) []string {
	var names []string
	add := func(value interface{}) {
		for _, name := range plistStrings(value) {
			name = strings.TrimSpace(name)
			if name != "" {
				names = append(names, name)
			}
		}
	}

	for _, key := range []string{"CFBundleIcons", "CFBundleIcons~iphone", "CFBundleIcons~ipad"} {
		icons := plistMap(info[key])
		if icons == nil {
			continue
		}
		primary := plistMap(icons["CFBundlePrimaryIcon"])
		if primary != nil {
			add(primary["CFBundleIconFiles"])
			add(primary["CFBundleIconName"])
		}
		alternates := plistMap(icons["CFBundleAlternateIcons"])
		for _, alternate := range alternates {
			alternateMap := plistMap(alternate)
			if alternateMap == nil {
				continue
			}
			add(alternateMap["CFBundleIconFiles"])
			add(alternateMap["CFBundleIconName"])
		}
	}

	add(info["CFBundleIconFiles"])
	add(info["CFBundleIconFile"])
	add(info["CFBundleIconName"])

	seen := make(map[string]bool, len(names))
	unique := names[:0]
	for _, name := range names {
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, name)
	}
	return unique
}

func plistMap(value interface{}) map[string]interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return typed
	case map[interface{}]interface{}:
		result := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			keyString, ok := key.(string)
			if ok {
				result[keyString] = item
			}
		}
		return result
	default:
		return nil
	}
}

func plistStrings(value interface{}) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []string:
		return typed
	case []interface{}:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func plistString(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return ""
	}
}

type iconCandidate struct {
	file       *zip.File
	format     string
	width      int
	height     int
	matchScore int64
}

func extractBestIcon(zr *zip.ReadCloser, appPrefix string, names []string) ([]byte, error) {
	var candidates []iconCandidate
	for _, file := range zr.File {
		name := strings.ReplaceAll(file.Name, "\\", "/")
		base := path.Base(name)
		lowerBase := strings.ToLower(base)
		isRootArtwork := strings.HasPrefix(lowerBase, "itunesartwork")
		if !strings.HasPrefix(name, appPrefix) && !isRootArtwork {
			continue
		}

		ext := strings.ToLower(path.Ext(base))
		if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && !isRootArtwork {
			continue
		}

		matchScore := iconMatchScore(base, names)
		if isRootArtwork {
			matchScore = max64(matchScore, 600)
		}
		if matchScore == 0 {
			continue
		}

		format, width, height, err := imageInfo(file)
		if err != nil || width < 32 || height < 32 {
			continue
		}
		candidates = append(candidates, iconCandidate{
			file:       file,
			format:     format,
			width:      width,
			height:     height,
			matchScore: matchScore,
		})
	}

	if len(candidates) == 0 {
		return nil, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].matchScore != candidates[j].matchScore {
			return candidates[i].matchScore > candidates[j].matchScore
		}
		leftArea := int64(candidates[i].width) * int64(candidates[i].height)
		rightArea := int64(candidates[j].width) * int64(candidates[j].height)
		if leftArea != rightArea {
			return leftArea > rightArea
		}
		return candidates[i].file.UncompressedSize64 > candidates[j].file.UncompressedSize64
	})

	for _, candidate := range candidates {
		data, err := readZipFile(candidate.file, maxIconBytes)
		if err != nil {
			continue
		}

		if header, ok := parsePNGHeader(data); ok && header.cgbi {
			img, err := decodeCgBIPNG(data)
			if err != nil {
				continue
			}
			var output bytes.Buffer
			if err := png.Encode(&output, img); err != nil {
				continue
			}
			return output.Bytes(), nil
		}

		if candidate.format == "png" {
			if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
				continue
			}
			return data, nil
		}

		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			continue
		}
		var output bytes.Buffer
		if err := png.Encode(&output, img); err != nil {
			continue
		}
		return output.Bytes(), nil
	}

	return nil, nil
}

func iconMatchScore(base string, names []string) int64 {
	lowerBase := strings.ToLower(base)
	fileStem := strings.TrimSuffix(lowerBase, strings.ToLower(path.Ext(lowerBase)))
	var score int64

	for _, name := range names {
		nameBase := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
		nameStem := strings.TrimSuffix(nameBase, path.Ext(nameBase))
		if nameStem == "" {
			continue
		}
		switch {
		case fileStem == nameStem:
			score = max64(score, 1000)
		case strings.HasPrefix(fileStem, nameStem+"@"):
			score = max64(score, 900)
		case strings.HasPrefix(fileStem, nameStem+"~"):
			score = max64(score, 850)
		case strings.Contains(fileStem, nameStem):
			score = max64(score, 700)
		}
	}

	if strings.Contains(fileStem, "appicon") {
		score = max64(score, 500)
	}
	if strings.Contains(fileStem, "icon") {
		score = max64(score, 400)
	}
	return score
}

const pngSignature = "\x89PNG\r\n\x1a\n"

type pngHeaderInfo struct {
	width       int
	height      int
	bitDepth    byte
	colorType   byte
	compression byte
	filter      byte
	interlace   byte
	cgbi        bool
}

func parsePNGHeader(data []byte) (pngHeaderInfo, bool) {
	if len(data) < 8 || string(data[:8]) != pngSignature {
		return pngHeaderInfo{}, false
	}

	var header pngHeaderInfo
	for offset := 8; offset+12 <= len(data); {
		length := binary.BigEndian.Uint32(data[offset : offset+4])
		if uint64(length)+12 > uint64(len(data)-offset) {
			return pngHeaderInfo{}, false
		}
		chunkType := string(data[offset+4 : offset+8])
		chunkData := data[offset+8 : offset+8+int(length)]
		switch chunkType {
		case "CgBI":
			header.cgbi = true
		case "IHDR":
			if len(chunkData) != 13 {
				return pngHeaderInfo{}, false
			}
			header.width = int(binary.BigEndian.Uint32(chunkData[0:4]))
			header.height = int(binary.BigEndian.Uint32(chunkData[4:8]))
			header.bitDepth = chunkData[8]
			header.colorType = chunkData[9]
			header.compression = chunkData[10]
			header.filter = chunkData[11]
			header.interlace = chunkData[12]
			return header, true
		}
		offset += 12 + int(length)
	}
	return pngHeaderInfo{}, false
}

func imageInfo(file *zip.File) (string, int, int, error) {
	rc, err := file.Open()
	if err != nil {
		return "", 0, 0, err
	}
	defer rc.Close()

	prefix, err := io.ReadAll(io.LimitReader(rc, 128))
	if err != nil {
		return "", 0, 0, err
	}
	if header, ok := parsePNGHeader(prefix); ok && header.cgbi {
		if err := validateIconDimensions(header.width, header.height); err != nil {
			return "", 0, 0, err
		}
		return "cgbi", header.width, header.height, nil
	}

	cfg, format, err := image.DecodeConfig(io.MultiReader(bytes.NewReader(prefix), rc))
	if err != nil {
		return "", 0, 0, err
	}
	if err := validateIconDimensions(cfg.Width, cfg.Height); err != nil {
		return "", 0, 0, err
	}
	return format, cfg.Width, cfg.Height, nil
}

func validateIconDimensions(width, height int) error {
	if width <= 0 || height <= 0 || width > maxIconDimension || height > maxIconDimension {
		return fmt.Errorf("图标尺寸无效")
	}
	if int64(width)*int64(height) > maxIconPixels {
		return fmt.Errorf("图标像素过大")
	}
	return nil
}

func decodeCgBIPNG(data []byte) (image.Image, error) {
	header, ok := parsePNGHeader(data)
	if !ok || !header.cgbi {
		return nil, fmt.Errorf("不是有效的 CgBI PNG")
	}
	if err := validateIconDimensions(header.width, header.height); err != nil {
		return nil, err
	}
	if header.bitDepth != 8 || (header.colorType != 2 && header.colorType != 6) || header.compression != 0 || header.filter != 0 || header.interlace > 1 {
		return nil, fmt.Errorf("不支持的 CgBI PNG 格式")
	}

	var ihdr []byte
	var compressed bytes.Buffer
	hasCgBI := false
	for offset := 8; offset < len(data); {
		if len(data)-offset < 12 {
			return nil, fmt.Errorf("CgBI PNG 数据块不完整")
		}
		length := binary.BigEndian.Uint32(data[offset : offset+4])
		if length > uint32(maxIconBytes) || uint64(length)+12 > uint64(len(data)-offset) {
			return nil, fmt.Errorf("CgBI PNG 数据块过大")
		}
		chunkType := string(data[offset+4 : offset+8])
		chunkData := data[offset+8 : offset+8+int(length)]
		switch chunkType {
		case "CgBI":
			hasCgBI = true
		case "IHDR":
			if ihdr != nil {
				return nil, fmt.Errorf("CgBI PNG 包含重复 IHDR")
			}
			ihdr = append([]byte(nil), chunkData...)
		case "IDAT":
			if ihdr == nil {
				return nil, fmt.Errorf("CgBI PNG 的 IDAT 位于 IHDR 之前")
			}
			compressed.Write(chunkData)
		}
		offset += 12 + int(length)
		if chunkType == "IEND" {
			break
		}
	}
	if !hasCgBI || len(ihdr) != 13 || compressed.Len() == 0 {
		return nil, fmt.Errorf("CgBI PNG 缺少必要数据块")
	}

	bytesPerPixel := 3
	if header.colorType == 6 {
		bytesPerPixel = 4
	}
	expectedSize := expectedPNGDataSize(header.width, header.height, bytesPerPixel, header.interlace)
	flateReader := flate.NewReader(bytes.NewReader(compressed.Bytes()))
	raw, err := io.ReadAll(io.LimitReader(flateReader, expectedSize+1))
	closeErr := flateReader.Close()
	if err != nil {
		return nil, fmt.Errorf("解压 CgBI PNG 失败: %w", err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("解压 CgBI PNG 失败: %w", closeErr)
	}
	if int64(len(raw)) != expectedSize {
		return nil, fmt.Errorf("CgBI PNG 解压后尺寸无效")
	}

	var zlibData bytes.Buffer
	zlibWriter, err := zlib.NewWriterLevel(&zlibData, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := zlibWriter.Write(raw); err != nil {
		return nil, err
	}
	if err := zlibWriter.Close(); err != nil {
		return nil, err
	}

	var rebuilt bytes.Buffer
	rebuilt.WriteString(pngSignature)
	writePNGChunk(&rebuilt, "IHDR", ihdr)
	writePNGChunk(&rebuilt, "IDAT", zlibData.Bytes())
	writePNGChunk(&rebuilt, "IEND", nil)

	img, err := png.Decode(&rebuilt)
	if err != nil {
		return nil, fmt.Errorf("重建标准 PNG 失败: %w", err)
	}
	return normalizeCgBIImage(img, header.colorType)
}

func expectedPNGDataSize(width, height, bytesPerPixel int, interlace byte) int64 {
	if interlace == 0 {
		return int64(height) * (1 + int64(width)*int64(bytesPerPixel))
	}

	startX := [...]int{0, 4, 0, 2, 0, 1, 0}
	startY := [...]int{0, 0, 4, 0, 2, 0, 1}
	stepX := [...]int{8, 8, 4, 4, 2, 2, 1}
	stepY := [...]int{8, 8, 8, 4, 4, 2, 2}
	var total int64
	for i := 0; i < len(startX); i++ {
		if width <= startX[i] || height <= startY[i] {
			continue
		}
		passWidth := (width - startX[i] + stepX[i] - 1) / stepX[i]
		passHeight := (height - startY[i] + stepY[i] - 1) / stepY[i]
		total += int64(passHeight) * (1 + int64(passWidth)*int64(bytesPerPixel))
	}
	return total
}

func writePNGChunk(dst *bytes.Buffer, chunkType string, data []byte) {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(data)))
	dst.Write(length[:])
	dst.WriteString(chunkType)
	dst.Write(data)

	checksum := crc32.NewIEEE()
	_, _ = checksum.Write([]byte(chunkType))
	_, _ = checksum.Write(data)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], checksum.Sum32())
	dst.Write(crc[:])
}

func normalizeCgBIImage(img image.Image, colorType byte) (image.Image, error) {
	bounds := img.Bounds()
	switch colorType {
	case 6:
		src, ok := img.(*image.NRGBA)
		if !ok {
			return nil, fmt.Errorf("不支持的 CgBI RGBA 图像类型 %T", img)
		}
		dst := image.NewNRGBA(bounds)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				srcOffset := src.PixOffset(x, y)
				dstOffset := dst.PixOffset(x, y)
				blue := src.Pix[srcOffset]
				green := src.Pix[srcOffset+1]
				red := src.Pix[srcOffset+2]
				alpha := src.Pix[srcOffset+3]
				if alpha == 0 {
					red, green, blue = 0, 0, 0
				} else if alpha != 255 {
					red = unpremultiplyChannel(red, alpha)
					green = unpremultiplyChannel(green, alpha)
					blue = unpremultiplyChannel(blue, alpha)
				}
				dst.Pix[dstOffset] = red
				dst.Pix[dstOffset+1] = green
				dst.Pix[dstOffset+2] = blue
				dst.Pix[dstOffset+3] = alpha
			}
		}
		return dst, nil
	case 2:
		src, ok := img.(*image.RGBA)
		if !ok {
			return nil, fmt.Errorf("不支持的 CgBI RGB 图像类型 %T", img)
		}
		dst := image.NewRGBA(bounds)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				srcOffset := src.PixOffset(x, y)
				dstOffset := dst.PixOffset(x, y)
				dst.Pix[dstOffset] = src.Pix[srcOffset+2]
				dst.Pix[dstOffset+1] = src.Pix[srcOffset+1]
				dst.Pix[dstOffset+2] = src.Pix[srcOffset]
				dst.Pix[dstOffset+3] = src.Pix[srcOffset+3]
			}
		}
		return dst, nil
	default:
		return nil, fmt.Errorf("不支持的 CgBI 颜色类型")
	}
}

func unpremultiplyChannel(value, alpha byte) byte {
	if alpha == 0 {
		return 0
	}
	unmultiplied := (int(value)*255 + int(alpha)/2) / int(alpha)
	if unmultiplied > 255 {
		unmultiplied = 255
	}
	return byte(unmultiplied)
}

func max64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
