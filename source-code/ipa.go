package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

	best := candidates[0]
	data, err := readZipFile(best.file, maxIconBytes)
	if err != nil {
		return nil, err
	}
	if best.format == "png" {
		return data, nil
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	if err := png.Encode(&output, img); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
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

func imageInfo(file *zip.File) (string, int, int, error) {
	rc, err := file.Open()
	if err != nil {
		return "", 0, 0, err
	}
	defer rc.Close()

	cfg, format, err := image.DecodeConfig(rc)
	if err != nil {
		return "", 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxIconDimension || cfg.Height > maxIconDimension {
		return "", 0, 0, fmt.Errorf("图标尺寸无效")
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxIconPixels {
		return "", 0, 0, fmt.Errorf("图标像素过大")
	}
	return format, cfg.Width, cfg.Height, nil
}

func max64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
