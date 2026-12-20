package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html"
	"html/template"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"
)

const (
	genPlistAPIURL        = "https://api.palera.in/genPlist"
	implicitInstallPrefix = "/install"
)

type requestBasePathKey struct{}

type AppServer struct {
	cfg             Config
	catalog         *Catalog
	preferredBase   string
	homeTemplate    *template.Template
	installTemplate *template.Template
	fileTemplate    *template.Template
	stats           *installStats
}

func NewAppServer(cfg Config) (*AppServer, error) {
	absDir, err := filepath.Abs(cfg.Directory)
	if err != nil {
		return nil, fmt.Errorf("解析发布目录失败: %w", err)
	}
	cfg.Directory = absDir

	basePath, err := normalizeBasePath(cfg.BasePath)
	if err != nil {
		return nil, fmt.Errorf("base_path 无效: %w", err)
	}
	cfg.BasePath = basePath

	homeTemplate, err := template.ParseFS(webAssets, "index.html")
	if err != nil {
		return nil, fmt.Errorf("读取内置页面模板失败: %w", err)
	}
	installTemplate, err := template.ParseFS(webAssets, "install.html")
	if err != nil {
		return nil, fmt.Errorf("读取安装页面模板失败: %w", err)
	}
	fileTemplate, err := template.ParseFS(webAssets, "files.html")
	if err != nil {
		return nil, fmt.Errorf("读取文件页面模板失败: %w", err)
	}

	statsPath := cfg.StatsPath
	if statsPath == "" {
		statsPath = defaultInstallStatsPath(cfg.Directory)
	}
	stats := newInstallStats(statsPath)

	return &AppServer{
		cfg:             cfg,
		catalog:         NewCatalog(cfg.Directory),
		preferredBase:   preferredBaseURL(cfg),
		homeTemplate:    homeTemplate,
		installTemplate: installTemplate,
		fileTemplate:    fileTemplate,
		stats:           stats,
	}, nil
}

func (s *AppServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRoot)
	mux.HandleFunc("/api/apps", s.handleApps)
	mux.HandleFunc("/api/upload", s.handleUpload)
	mux.HandleFunc("/api/install/", s.handleInstallCount)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/ipa/", s.handleIPA)
	mux.HandleFunc("/icon/", s.handleIcon)
	mux.HandleFunc("/qr/", s.handleQR)
	mux.HandleFunc("/install/", s.handleInstall)
	mux.HandleFunc("/files/", s.handleFiles)
	mux.HandleFunc("/assets/manifest.json", s.handleManifest)
	assets := http.StripPrefix("/assets/", http.FileServer(http.FS(webAssets)))
	mux.Handle("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == assetVersion {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		assets.ServeHTTP(w, r)
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")

		requestBasePath := s.cfg.BasePath
		if requestBasePath == "" && hasImplicitInstallPrefix(r.URL.Path) {
			requestBasePath = implicitInstallPrefix
		}

		if requestBasePath != "" {
			if r.URL.Path == requestBasePath {
				target := requestBasePath + "/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			if strings.HasPrefix(r.URL.Path, requestBasePath+"/") {
				rest := strings.TrimPrefix(r.URL.Path, requestBasePath)
				if s.cfg.HideFileDirectory && isFileDirectoryPath(rest) {
					http.NotFound(w, r)
					return
				}
				if rest == "/files" {
					target := requestBasePath + "/files/"
					if r.URL.RawQuery != "" {
						target += "?" + r.URL.RawQuery
					}
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
				clone := r.Clone(r.Context())
				clone.URL.Path = rest
				clone.URL.RawPath = ""
				if id, ok := routeID(rest, "/", ""); ok {
					clone.URL.Path = "/install/" + id
				}
				mux.ServeHTTP(w, withRequestBasePath(clone, requestBasePath))
				return
			}
		}

		if s.cfg.HideFileDirectory && isFileDirectoryPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		mux.ServeHTTP(w, withRequestBasePath(r, requestBasePath))
	})
}

func isFileDirectoryPath(requestPath string) bool {
	return requestPath == "/files" || strings.HasPrefix(requestPath, "/files/")
}

func hasImplicitInstallPrefix(requestPath string) bool {
	return requestPath == implicitInstallPrefix || strings.HasPrefix(requestPath, implicitInstallPrefix+"/")
}

func withRequestBasePath(r *http.Request, basePath string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestBasePathKey{}, basePath))
}

func (s *AppServer) basePathForRequest(r *http.Request) string {
	if r != nil {
		if basePath, ok := r.Context().Value(requestBasePathKey{}).(string); ok {
			return basePath
		}
	}
	return s.cfg.BasePath
}

func (s *AppServer) routePath(r *http.Request, value string) string {
	return s.basePathForRequest(r) + value
}

func (s *AppServer) assetURL(r *http.Request, name string) string {
	return s.routePath(r, "/assets/"+name+"?v="+assetVersion)
}

func versionedAssetPath(value string) string {
	separator := "?"
	if strings.Contains(value, "?") {
		separator = "&"
	}
	return value + separator + "v=" + assetVersion
}

func appAssetVersion(app *App) string {
	return strconv.FormatInt(app.ModTime.Unix(), 10) + "-" + version
}

func installPagePath(basePath, id string) string {
	if basePath == "" {
		return "/install/" + id
	}
	return basePath + "/" + id
}

type homePageData struct {
	Version           string
	BasePath          string
	ShowFileDirectory bool
	HomeURL           string
	FilesURL          string
	FaviconURL        string
	ManifestURL       string
	AppleTouchIconURL string
	ThemeScriptURL    string
	StylesheetURL     string
	AppScriptURL      string
}

func (s *AppServer) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	data := homePageData{
		Version:           version,
		BasePath:          s.basePathForRequest(r),
		ShowFileDirectory: !s.cfg.HideFileDirectory,
		HomeURL:           s.routePath(r, "/"),
		FilesURL:          s.routePath(r, "/files/"),
		FaviconURL:        s.assetURL(r, "favicon.svg"),
		ManifestURL:       s.assetURL(r, "manifest.json"),
		AppleTouchIconURL: s.assetURL(r, "apple-touch-icon.png"),
		ThemeScriptURL:    s.assetURL(r, "theme.js"),
		StylesheetURL:     s.assetURL(r, "styles.css"),
		AppScriptURL:      s.assetURL(r, "app.js"),
	}
	var page bytes.Buffer
	if err := s.homeTemplate.ExecuteTemplate(&page, "index.html", data); err != nil {
		http.Error(w, "生成首页失败", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page.Bytes())
}

type appDTO struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	BundleID     string `json:"bundleId"`
	Version      string `json:"version"`
	BuildVersion string `json:"buildVersion"`
	MinimumOS    string `json:"minimumOS"`
	FileName     string `json:"fileName"`
	RelativePath string `json:"relativePath"`
	Size         int64  `json:"size"`
	Modified     string `json:"modified"`
	HasIcon      bool   `json:"hasIcon"`
	IconURL      string `json:"iconUrl"`
	DownloadURL  string `json:"downloadUrl"`
	ManifestURL  string `json:"manifestUrl"`
	InstallURL   string `json:"installUrl"`
	InstallPage  string `json:"installPageUrl"`
	QRCodeURL    string `json:"qrCodeUrl"`
	InstallCount int    `json:"installCount"`
}

type appsResponse struct {
	Apps              []appDTO    `json:"apps"`
	Errors            []ScanIssue `json:"errors"`
	ServerURL         string      `json:"serverUrl"`
	Directory         string      `json:"directory"`
	Count             int         `json:"count"`
	TotalInstallCount int         `json:"totalInstallCount"`
	ScannedAt         string      `json:"scannedAt"`
	GeneratedBy       string      `json:"generatedBy"`
}

func (s *AppServer) handleApps(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	result, err := s.catalog.Scan()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	base := s.serverBaseURL(r)
	apps := make([]appDTO, 0, len(result.Apps))
	for _, app := range result.Apps {
		apps = append(apps, s.appDTO(r, app, base))
	}
	issues := result.Errors
	if issues == nil {
		issues = []ScanIssue{}
	}

	response := appsResponse{
		Apps:              apps,
		Errors:            issues,
		ServerURL:         base,
		Directory:         filepath.Base(s.cfg.Directory),
		Count:             len(apps),
		TotalInstallCount: s.stats.Total(),
		ScannedAt:         time.Now().Format(time.RFC3339),
		GeneratedBy:       "IPA Publisher",
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(response)
}

func (s *AppServer) appDTO(r *http.Request, app *App, base string) appDTO {
	basePath := s.basePathForRequest(r)
	manifestURL := otaManifestURL(base, basePath, app)
	return appDTO{
		ID:           app.ID,
		Name:         app.Name,
		BundleID:     app.BundleID,
		Version:      app.Version,
		BuildVersion: app.BuildVersion,
		MinimumOS:    app.MinimumOS,
		FileName:     app.FileName,
		RelativePath: app.RelativePath,
		Size:         app.Size,
		Modified:     app.ModTime.Format(time.RFC3339),
		HasIcon:      app.HasIcon,
		IconURL:      s.routePath(r, "/icon/"+app.ID+".png?v="+appAssetVersion(app)),
		DownloadURL:  s.routePath(r, "/ipa/"+app.ID+".ipa"),
		ManifestURL:  manifestURL,
		InstallURL:   itmsServicesURL(manifestURL),
		InstallPage:  base + installPagePath(basePath, app.ID),
		QRCodeURL:    s.routePath(r, "/qr/"+app.ID+".png?v="+appAssetVersion(app)),
		InstallCount: s.stats.Count(app.ID),
	}
}

type installCountResponse struct {
	ID                string `json:"id"`
	InstallCount      int    `json:"installCount"`
	TotalInstallCount int    `json:"totalInstallCount"`
}

func (s *AppServer) handleInstallCount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowedWithAllow(w, http.MethodPost)
		return
	}

	id, ok := routeID(r.URL.Path, "/api/install/", "")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.catalog.Find(id); !ok {
		http.NotFound(w, r)
		return
	}

	count, err := s.stats.Increment(id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "保存安装统计失败: "+err.Error())
		return
	}
	writeJSONResponse(w, http.StatusOK, installCountResponse{
		ID:                id,
		InstallCount:      count,
		TotalInstallCount: s.stats.Total(),
	})
}

func (s *AppServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (s *AppServer) handleIPA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	id, ok := routeID(r.URL.Path, "/ipa/", ".ipa")
	if !ok {
		http.NotFound(w, r)
		return
	}
	app, ok := s.catalog.Find(id)
	if !ok {
		http.NotFound(w, r)
		return
	}

	target, err := securePublishedPath(s.cfg.Directory, app.RelativePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	file, err := os.Open(target)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": app.FileName}))
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, app.FileName, app.ModTime, file)
}

func (s *AppServer) handleIcon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	id, ok := routeID(r.URL.Path, "/icon/", ".png")
	if !ok {
		http.NotFound(w, r)
		return
	}
	app, ok := s.catalog.Find(id)
	if !ok {
		http.NotFound(w, r)
		return
	}

	if r.URL.Query().Get("v") == appAssetVersion(app) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if app.HasIcon && len(app.IconPNG) > 0 {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(app.IconPNG)
		return
	}

	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(fallbackIconSVG(app.Name, app.BundleID))
}

func (s *AppServer) handleQR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	id, ok := routeID(r.URL.Path, "/qr/", ".png")
	if !ok {
		http.NotFound(w, r)
		return
	}
	app, ok := s.catalog.Find(id)
	if !ok {
		http.NotFound(w, r)
		return
	}

	installPageURL := s.serverBaseURL(r) + installPagePath(s.basePathForRequest(r), app.ID)
	png, err := qrcode.Encode(installPageURL, qrcode.Medium, 720)
	if err != nil {
		http.Error(w, "生成二维码失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `inline; filename="`+app.ID+`.png"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

type installPageData struct {
	ID                string
	Name              string
	Version           string
	BundleID          string
	BasePath          string
	ShowFileDirectory bool
	HomeURL           string
	FilesURL          string
	IconURL           string
	InstallURL        template.URL
	FaviconURL        string
	ManifestURL       string
	AppleTouchIconURL string
	ThemeScriptURL    string
	StylesheetURL     string
	InstallScriptURL  string
}

func (s *AppServer) handleInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	id, ok := routeID(r.URL.Path, "/install/", "")
	if !ok {
		http.NotFound(w, r)
		return
	}
	app, ok := s.catalog.Find(id)
	if !ok {
		http.NotFound(w, r)
		return
	}

	base := s.serverBaseURL(r)
	basePath := s.basePathForRequest(r)
	data := installPageData{
		ID:                app.ID,
		Name:              app.Name,
		Version:           app.Version,
		BundleID:          app.BundleID,
		BasePath:          basePath,
		ShowFileDirectory: !s.cfg.HideFileDirectory,
		HomeURL:           s.routePath(r, "/"),
		FilesURL:          s.routePath(r, "/files/"),
		IconURL:           s.routePath(r, "/icon/"+app.ID+".png?v="+appAssetVersion(app)),
		InstallURL:        template.URL(itmsServicesURL(otaManifestURL(base, basePath, app))),
		FaviconURL:        s.assetURL(r, "favicon.svg"),
		ManifestURL:       s.assetURL(r, "manifest.json"),
		AppleTouchIconURL: s.assetURL(r, "apple-touch-icon.png"),
		ThemeScriptURL:    s.assetURL(r, "theme.js"),
		StylesheetURL:     s.assetURL(r, "styles.css"),
		InstallScriptURL:  s.assetURL(r, "install.js"),
	}

	var page bytes.Buffer
	if err := s.installTemplate.ExecuteTemplate(&page, "install.html", data); err != nil {
		http.Error(w, "生成安装页面失败", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page.Bytes())
}

type breadcrumbData struct {
	Name    string
	URL     string
	Current bool
}

type fileEntryData struct {
	Name     string
	URL      string
	IsDir    bool
	SizeText string
	Meta     string
}

type filePageData struct {
	Title             string
	RelativePath      string
	BasePath          string
	HomeURL           string
	FilesURL          string
	Breadcrumbs       []breadcrumbData
	Entries           []fileEntryData
	ParentURL         string
	HasParent         bool
	Empty             bool
	FaviconURL        string
	ManifestURL       string
	AppleTouchIconURL string
	ThemeScriptURL    string
	StylesheetURL     string
	AppScriptURL      string
}

func (s *AppServer) handleFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	if s.cfg.HideFileDirectory {
		http.NotFound(w, r)
		return
	}

	rawPath := strings.TrimPrefix(r.URL.Path, "/files/")
	relative, ok := cleanPublishedRelative(rawPath)
	if !ok {
		http.NotFound(w, r)
		return
	}

	target, err := securePublishedPath(s.cfg.Directory, relative)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(target)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		servePublishedFile(w, r, target, info)
		return
	}

	if !strings.HasSuffix(r.URL.Path, "/") {
		redirectURL := s.publishedFileURL(r, relative, true)
		if r.URL.RawQuery != "" {
			redirectURL += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, redirectURL, http.StatusMovedPermanently)
		return
	}

	dirEntries, err := os.ReadDir(target)
	if err != nil {
		http.Error(w, "读取目录失败", http.StatusInternalServerError)
		return
	}

	entries := make([]fileEntryData, 0, len(dirEntries))
	for _, entry := range dirEntries {
		name := entry.Name()
		childRelative := name
		if relative != "" {
			childRelative = relative + "/" + name
		}
		childTarget, err := securePublishedPath(s.cfg.Directory, childRelative)
		if err != nil {
			continue
		}
		childInfo, err := os.Stat(childTarget)
		if err != nil {
			continue
		}
		isDir := childInfo.IsDir()
		if !isDir && !childInfo.Mode().IsRegular() {
			continue
		}

		sizeText := ""
		if !isDir {
			sizeText = formatFileSize(childInfo.Size())
		}
		kind := "文件"
		if isDir {
			kind = "文件夹"
		}
		meta := kind
		if sizeText != "" {
			meta += " · " + sizeText
		}
		meta += " · " + childInfo.ModTime().Format("2006-01-02 15:04")

		entries = append(entries, fileEntryData{
			Name:     name,
			URL:      s.publishedFileURL(r, childRelative, isDir),
			IsDir:    isDir,
			SizeText: sizeText,
			Meta:     meta,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	breadcrumbs := []breadcrumbData{{Name: "文件目录", URL: s.routePath(r, "/files/"), Current: relative == ""}}
	if relative != "" {
		parts := strings.Split(relative, "/")
		current := ""
		for index, part := range parts {
			if current == "" {
				current = part
			} else {
				current += "/" + part
			}
			breadcrumbs = append(breadcrumbs, breadcrumbData{
				Name:    part,
				URL:     s.publishedFileURL(r, current, true),
				Current: index == len(parts)-1,
			})
		}
	}

	parentURL := s.routePath(r, "/files/")
	hasParent := relative != ""
	if hasParent {
		parent := path.Dir(relative)
		if parent != "." {
			parentURL = s.publishedFileURL(r, parent, true)
		}
	}
	title := "文件目录"
	if relative != "" {
		title = path.Base(relative)
	}

	data := filePageData{
		Title:             title,
		RelativePath:      relative,
		BasePath:          s.basePathForRequest(r),
		HomeURL:           s.routePath(r, "/"),
		FilesURL:          s.routePath(r, "/files/"),
		Breadcrumbs:       breadcrumbs,
		Entries:           entries,
		ParentURL:         parentURL,
		HasParent:         hasParent,
		Empty:             len(entries) == 0,
		FaviconURL:        s.assetURL(r, "favicon.svg"),
		ManifestURL:       s.assetURL(r, "manifest.json"),
		AppleTouchIconURL: s.assetURL(r, "apple-touch-icon.png"),
		ThemeScriptURL:    s.assetURL(r, "theme.js"),
		StylesheetURL:     s.assetURL(r, "styles.css"),
		AppScriptURL:      s.assetURL(r, "app.js"),
	}

	var page bytes.Buffer
	if err := s.fileTemplate.ExecuteTemplate(&page, "files.html", data); err != nil {
		http.Error(w, "生成文件页面失败", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page.Bytes())
}

func (s *AppServer) handleManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}

	contents, err := fs.ReadFile(webAssets, "manifest.json")
	if err != nil {
		http.Error(w, "读取 Web App Manifest 失败", http.StatusInternalServerError)
		return
	}
	var manifest map[string]any
	if err := json.Unmarshal(contents, &manifest); err != nil {
		http.Error(w, "解析 Web App Manifest 失败", http.StatusInternalServerError)
		return
	}

	base := s.basePathForRequest(r)
	manifest["id"] = base + "/"
	manifest["start_url"] = base + "/"
	manifest["scope"] = base + "/"
	if icons, ok := manifest["icons"].([]any); ok {
		for _, item := range icons {
			icon, ok := item.(map[string]any)
			if !ok {
				continue
			}
			src, ok := icon["src"].(string)
			if ok && strings.HasPrefix(src, "/") {
				icon["src"] = versionedAssetPath(base + src)
			}
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(manifest)
}

func servePublishedFile(w http.ResponseWriter, r *http.Request, target string, info os.FileInfo) {
	file, err := os.Open(target)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	extension := strings.ToLower(filepath.Ext(target))
	contentType := mime.TypeByExtension(extension)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	disposition := "inline"
	if extension == ".ipa" {
		contentType = "application/octet-stream"
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", contentType)
	if value := mime.FormatMediaType(disposition, map[string]string{"filename": info.Name()}); value != "" {
		w.Header().Set("Content-Disposition", value)
	}
	w.Header().Set("Cache-Control", "no-cache")
	if isActivePublishedFile(extension) {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'self' data: blob:")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func isActivePublishedFile(extension string) bool {
	switch extension {
	case ".htm", ".html", ".svg", ".xml", ".xhtml":
		return true
	default:
		return false
	}
}

func cleanPublishedRelative(raw string) (string, bool) {
	if strings.ContainsRune(raw, '\x00') {
		return "", false
	}
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = strings.TrimPrefix(raw, "/")
	if raw == "" {
		return "", true
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean("/" + raw)
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." {
		return "", true
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, ":") {
		return "", false
	}
	return clean, true
}

func securePublishedPath(root, relative string) (string, error) {
	clean, ok := cleanPublishedRelative(relative)
	if !ok {
		return "", fmt.Errorf("非法路径")
	}

	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(rootAbs, filepath.FromSlash(clean))
	if !pathWithinRoot(rootAbs, target) {
		return "", fmt.Errorf("路径超出发布目录")
	}

	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", err
	}
	targetReal, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(rootReal, targetReal) {
		return "", fmt.Errorf("路径超出发布目录")
	}
	return targetReal, nil
}

func pathWithinRoot(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func (s *AppServer) publishedFileURL(r *http.Request, relative string, isDir bool) string {
	return s.routePath(r, publishedFilePath(relative, isDir))
}

func publishedFilePath(relative string, isDir bool) string {
	relative = strings.Trim(relative, "/")
	if relative == "" {
		return "/files/"
	}
	parts := strings.Split(relative, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	result := "/files/" + strings.Join(parts, "/")
	if isDir && !strings.HasSuffix(result, "/") {
		result += "/"
	}
	return result
}

func formatFileSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	divisor := int64(unit)
	exponent := 0
	for value := size / unit; value >= unit && exponent < 3; value /= unit {
		divisor *= unit
		exponent++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(divisor), "KMGTPE"[exponent])
}

func otaManifestURL(base, basePath string, app *App) string {
	fetchURL := base + basePath + "/ipa/" + app.ID + ".ipa"
	query := url.Values{}
	query.Set("bundleid", app.BundleID)
	query.Set("name", app.Name)
	query.Set("version", app.Version)
	query.Set("fetchurl", fetchURL)
	return genPlistAPIURL + "?" + query.Encode()
}

func itmsServicesURL(manifestURL string) string {
	return "itms-services://?action=download-manifest&url=" + url.QueryEscape(manifestURL)
}
func routeID(requestPath, prefix, suffix string) (string, bool) {
	if !strings.HasPrefix(requestPath, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(requestPath, prefix)
	if suffix != "" {
		if !strings.HasSuffix(id, suffix) {
			return "", false
		}
		id = strings.TrimSuffix(id, suffix)
	}
	if len(id) != 16 {
		return "", false
	}
	for _, char := range id {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return "", false
		}
	}
	return strings.ToLower(id), true
}

func setPageHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
}

func methodNotAllowed(w http.ResponseWriter) {
	methodNotAllowedWithAllow(w, "GET, HEAD")
}

func methodNotAllowedWithAllow(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
}

func writeJSONResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(map[string]string{"error": message})
}

func fallbackIconSVG(name, bundleID string) []byte {
	initial := "A"
	if name != "" {
		r, _ := utf8.DecodeRuneInString(name)
		if r != utf8.RuneError {
			initial = string(r)
		}
	}

	palettes := [][2]string{
		{"#0a84ff", "#5e5ce6"},
		{"#30d158", "#0a84ff"},
		{"#ff9f0a", "#ff375f"},
		{"#bf5af2", "#0a84ff"},
		{"#64d2ff", "#5e5ce6"},
		{"#ff453a", "#ff9f0a"},
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(name + bundleID))
	palette := palettes[int(h.Sum32())%len(palettes)]

	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512">
<defs>
  <linearGradient id="g" x1="0" y1="0" x2="1" y2="1">
    <stop offset="0" stop-color="%s"/>
    <stop offset="1" stop-color="%s"/>
  </linearGradient>
  <filter id="s" x="-20%%" y="-20%%" width="140%%" height="140%%">
    <feDropShadow dx="0" dy="18" stdDeviation="18" flood-color="#000" flood-opacity=".18"/>
  </filter>
</defs>
<rect width="512" height="512" rx="112" fill="url(#g)"/>
<circle cx="256" cy="256" r="164" fill="#fff" fill-opacity=".14"/>
<text x="256" y="319" text-anchor="middle" fill="#fff" font-family="-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif" font-size="216" font-weight="650">%s</text>
</svg>`, palette[0], palette[1], html.EscapeString(initial))
	return []byte(svg)
}

func preferredBaseURL(cfg Config) string {
	if cfg.PublicURL != "" {
		return cfg.PublicURL
	}
	if isLoopbackHost(cfg.Bind) {
		return fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	}
	if ip := net.ParseIP(strings.Trim(cfg.Bind, "[]")); ip != nil && !ip.IsUnspecified() {
		return fmt.Sprintf("http://%s:%d", formatHost(ip.String()), cfg.Port)
	}
	if ips := localIPv4s(); len(ips) > 0 {
		return fmt.Sprintf("http://%s:%d", ips[0], cfg.Port)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
}

func (s *AppServer) serverBaseURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return s.cfg.PublicURL
	}
	host := r.Host
	hostname := requestHostname(host)
	if host == "" || hostname == "" || isLoopbackHost(hostname) {
		return s.preferredBase
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := r.Header.Get("X-Forwarded-Proto"); forwarded == "https" || forwarded == "http" {
		scheme = forwarded
	}
	return scheme + "://" + host
}

func requestHostname(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(hostport, "[]")
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	hostname := requestHostname(host)
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func formatHost(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func localIPv4s() []string {
	type candidate struct {
		ip    string
		score int
		name  string
	}
	var candidates []candidate

	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		interfacePenalty := 0
		lowerName := strings.ToLower(iface.Name)
		for _, marker := range []string{"virtual", "vmware", "vbox", "vethernet", "docker", "wsl", "hyper-v", "loopback"} {
			if strings.Contains(lowerName, marker) {
				interfacePenalty = 20
				break
			}
		}
		for _, address := range addresses {
			ipNet, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ipString := ip.String()
			score := interfacePenalty + privateIPv4Score(ip)
			candidates = append(candidates, candidate{ip: ipString, score: score, name: iface.Name})
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score < candidates[j].score
		}
		return candidates[i].name < candidates[j].name
	})

	seen := make(map[string]bool, len(candidates))
	result := make([]string, 0, len(candidates))
	for _, item := range candidates {
		if seen[item.ip] {
			continue
		}
		seen[item.ip] = true
		result = append(result, item.ip)
	}
	return result
}

func privateIPv4Score(ip net.IP) int {
	if ip[0] == 192 && ip[1] == 168 {
		return 0
	}
	if ip[0] == 10 {
		return 1
	}
	if ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31 {
		return 2
	}
	return 10
}
