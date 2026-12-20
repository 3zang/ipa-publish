package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDisplayName</key><string>测试应用</string>
	<key>CFBundleIdentifier</key><string>com.example.testapp</string>
	<key>CFBundleShortVersionString</key><string>1.2.3</string>
	<key>CFBundleVersion</key><string>45</string>
	<key>MinimumOSVersion</key><string>15.0</string>
	<key>CFBundleIconFiles</key><array><string>AppIcon60x60</string></array>
</dict>
</plist>
`

func TestIPAWorkflow(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "Test.ipa"))
	if err := os.WriteFile(filepath.Join(root, "config.ini"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Directory:   publishDir,
		Port:        8080,
		Bind:        "127.0.0.1",
		OpenBrowser: false,
		ConfigDir:   root,
	}
	appServer, err := NewAppServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := appServer.Handler()
	const host = "192.168.1.25:8080"

	response := request(handler, http.MethodGet, "http://"+host+"/api/apps", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/apps status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || len(payload.Apps) != 1 {
		t.Fatalf("apps count = %d, want 1", payload.Count)
	}
	app := payload.Apps[0]
	if app.Name != "测试应用" || app.BundleID != "com.example.testapp" || app.Version != "1.2.3" || app.BuildVersion != "45" {
		t.Fatalf("unexpected app metadata: %+v", app)
	}
	if app.MinimumOS != "15.0" || !app.HasIcon {
		t.Fatalf("unexpected app details: %+v", app)
	}
	if !strings.HasPrefix(app.IconURL, "/icon/"+app.ID+".png?v=") || !strings.HasSuffix(app.IconURL, "-"+version) {
		t.Fatalf("icon URL is not cache-busted by release version: %q", app.IconURL)
	}
	if !strings.HasPrefix(app.InstallURL, "itms-services://?action=download-manifest&url=") {
		t.Fatalf("unexpected install URL: %s", app.InstallURL)
	}
	manifestTarget, err := url.QueryUnescape(strings.TrimPrefix(app.InstallURL, "itms-services://?action=download-manifest&url="))
	if err != nil || manifestTarget != app.ManifestURL {
		t.Fatalf("manifest target = %q, want %q (err=%v)", manifestTarget, app.ManifestURL, err)
	}
	manifestURL, err := url.Parse(app.ManifestURL)
	if err != nil {
		t.Fatalf("parse manifest URL: %v", err)
	}
	if manifestURL.Scheme != "https" || manifestURL.Host != "api.palera.in" || manifestURL.Path != "/genPlist" {
		t.Fatalf("unexpected manifest endpoint: %s", app.ManifestURL)
	}
	manifestQuery := manifestURL.Query()
	if got := manifestQuery.Get("bundleid"); got != "com.example.testapp" {
		t.Errorf("bundleid = %q", got)
	}
	if got := manifestQuery.Get("name"); got != "测试应用" {
		t.Errorf("name = %q", got)
	}
	if got := manifestQuery.Get("version"); got != "1.2.3" {
		t.Errorf("version = %q", got)
	}
	if got, want := manifestQuery.Get("fetchurl"), "http://"+host+"/ipa/"+app.ID+".ipa"; got != want {
		t.Errorf("fetchurl = %q, want %q", got, want)
	}
	if payload.ServerURL != "http://"+host {
		t.Fatalf("server URL = %q", payload.ServerURL)
	}
	if got, want := app.InstallPage, "http://"+host+"/install/"+app.ID; got != want {
		t.Errorf("install page URL = %q, want %q", got, want)
	}

	rangeResponse := request(handler, http.MethodGet, "http://"+host+"/ipa/"+app.ID+".ipa", map[string]string{"Range": "bytes=0-99"})
	if rangeResponse.Code != http.StatusPartialContent {
		t.Fatalf("range status = %d, want 206", rangeResponse.Code)
	}
	if rangeResponse.Body.Len() != 100 {
		t.Fatalf("range body length = %d, want 100", rangeResponse.Body.Len())
	}
	if !strings.HasPrefix(rangeResponse.Header().Get("Content-Range"), "bytes 0-99/") {
		t.Fatalf("unexpected Content-Range: %s", rangeResponse.Header().Get("Content-Range"))
	}

	assertPNG(t, handler, "http://"+host+"/icon/"+app.ID+".png")
	assertPNG(t, handler, "http://"+host+"/qr/"+app.ID+".png")

	installResponse := request(handler, http.MethodGet, "http://"+host+"/install/"+app.ID, nil)
	if installResponse.Code != http.StatusOK {
		t.Fatalf("install page status = %d", installResponse.Code)
	}
	installPage := installResponse.Body.String()
	if !strings.Contains(installPage, "itms-services://?action=download-manifest") || !strings.Contains(installPage, "api.palera.in") || !strings.Contains(installPage, "genPlist") {
		t.Fatal("install page does not contain the genPlist OTA install link")
	}

	filesResponse := request(handler, http.MethodGet, "http://"+host+"/files/", nil)
	if filesResponse.Code != http.StatusOK || !strings.Contains(filesResponse.Body.String(), "Test.ipa") {
		t.Fatalf("file listing failed: status=%d", filesResponse.Code)
	}
	rootResponse := request(handler, http.MethodGet, "http://"+host+"/", nil)
	if rootResponse.Code != http.StatusOK || !strings.Contains(rootResponse.Body.String(), "IPA 发布器") {
		t.Fatalf("home page failed: status=%d", rootResponse.Code)
	}
	assetResponse := request(handler, http.MethodGet, "http://"+host+"/assets/styles.css", nil)
	if assetResponse.Code != http.StatusOK {
		t.Fatalf("embedded asset status = %d", assetResponse.Code)
	}

	assertPNG(t, handler, "http://"+host+"/assets/apple-touch-icon.png")
	assertPNG(t, handler, "http://"+host+"/assets/app-icon-192.png")
	assertPNG(t, handler, "http://"+host+"/assets/app-icon-512.png")

	manifestResponse := request(handler, http.MethodGet, "http://"+host+"/assets/manifest.json", nil)
	if manifestResponse.Code != http.StatusOK {
		t.Fatalf("manifest status = %d", manifestResponse.Code)
	}
	if contentType := manifestResponse.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("manifest content type = %q", contentType)
	}
	var manifest struct {
		Name      string `json:"name"`
		ShortName string `json:"short_name"`
		Icons     []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(manifestResponse.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Name != "IPA 发布器" || manifest.ShortName != "IPA 发布器" || len(manifest.Icons) != 2 {
		t.Fatalf("unexpected web app manifest: %+v", manifest)
	}
	styles := assetResponse.Body.String()
	if !strings.Contains(styles, `data-theme="dark"`) || !strings.Contains(styles, "prefers-color-scheme: dark") {
		t.Fatal("stylesheet is missing explicit and automatic dark theme support")
	}

	themeResponse := request(handler, http.MethodGet, "http://"+host+"/assets/theme.js", nil)
	if themeResponse.Code != http.StatusOK {
		t.Fatalf("theme asset status = %d", themeResponse.Code)
	}
	themeScript := themeResponse.Body.String()
	for _, expected := range []string{"ipa-publisher-theme", `["auto", "light", "dark"]`, "prefers-color-scheme: dark"} {
		if !strings.Contains(themeScript, expected) {
			t.Errorf("theme script does not contain %q", expected)
		}
	}

	pages := []struct {
		name         string
		body         string
		manifestHref string
	}{
		{name: "home", body: rootResponse.Body.String(), manifestHref: `rel="manifest" href="/assets/manifest.json`},
		{name: "install", body: installPage, manifestHref: `rel="manifest" href="/install/assets/manifest.json`},
		{name: "files", body: filesResponse.Body.String(), manifestHref: `rel="manifest" href="/assets/manifest.json`},
	}
	for _, page := range pages {
		if !strings.Contains(page.body, "/assets/theme.js") {
			t.Errorf("%s page does not load theme.js", page.name)
		}
		if !strings.Contains(page.body, "data-theme-toggle") {
			t.Errorf("%s page does not contain the theme toggle", page.name)
		}
		if !strings.Contains(page.body, `rel="apple-touch-icon"`) || !strings.Contains(page.body, `name="apple-mobile-web-app-title"`) {
			t.Errorf("%s page is missing iOS home screen metadata", page.name)
		}
		if !strings.Contains(page.body, page.manifestHref) {
			t.Errorf("%s page is missing the web app manifest", page.name)
		}
	}

	for _, traversalPath := range []string{
		"/files/../config.ini",
		"/files/%2e%2e/config.ini",
		"/files/%2e%2e%2fconfig.ini",
		"/files/..%5cconfig.ini",
		"/files/%2e%2e%5cconfig.ini",
	} {
		response := request(handler, http.MethodGet, "http://"+host+traversalPath, nil)
		if response.Code == http.StatusOK {
			t.Errorf("traversal path %q returned 200", traversalPath)
		}
		if strings.Contains(response.Body.String(), "top-secret") {
			t.Errorf("traversal path %q leaked config content", traversalPath)
		}
	}
}

func TestBasePathWorkflow(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "Test.ipa"))

	appServer, err := NewAppServer(Config{
		Directory: publishDir,
		Port:      8080,
		Bind:      "127.0.0.1",
		BasePath:  "/install",
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := appServer.Handler()
	const host = "desk.oaife.com"

	redirectResponse := request(handler, http.MethodGet, "http://"+host+"/install", nil)
	if redirectResponse.Code != http.StatusFound {
		t.Fatalf("GET /install status = %d, want 302", redirectResponse.Code)
	}
	if location := redirectResponse.Header().Get("Location"); location != "/install/" {
		t.Fatalf("GET /install Location = %q, want /install/", location)
	}

	homeResponse := request(handler, http.MethodGet, "http://"+host+"/install/", nil)
	if homeResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/ status = %d, body = %s", homeResponse.Code, homeResponse.Body.String())
	}
	homePage := homeResponse.Body.String()
	for _, expected := range []string{
		`data-base-path="/install"`,
		`href="/install/assets/styles.css`,
		`href="/install/files/"`,
		`src="/install/assets/app.js`,
	} {
		if !strings.Contains(homePage, expected) {
			t.Errorf("home page does not contain %q", expected)
		}
	}

	apiResponse := request(handler, http.MethodGet, "http://"+host+"/install/api/apps", nil)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/api/apps status = %d, body = %s", apiResponse.Code, apiResponse.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || len(payload.Apps) != 1 {
		t.Fatalf("apps count = %d, want 1", payload.Count)
	}
	app := payload.Apps[0]
	if got, want := payload.ServerURL, "http://"+host; got != want {
		t.Errorf("server URL = %q, want %q", got, want)
	}
	if got, want := app.InstallPage, "http://"+host+"/install/"+app.ID; got != want {
		t.Errorf("install page URL = %q, want %q", got, want)
	}
	if strings.Contains(app.InstallPage, "/install/install/") {
		t.Errorf("install page URL contains duplicate base path: %s", app.InstallPage)
	}
	manifestTarget, err := url.QueryUnescape(strings.TrimPrefix(app.InstallURL, "itms-services://?action=download-manifest&url="))
	if err != nil {
		t.Fatal(err)
	}
	manifestURL, err := url.Parse(manifestTarget)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := manifestURL.Query().Get("fetchurl"), "http://"+host+"/install/ipa/"+app.ID+".ipa"; got != want {
		t.Errorf("OTA fetch URL = %q, want %q", got, want)
	}

	rangeResponse := request(handler, http.MethodGet, "http://"+host+"/install/ipa/"+app.ID+".ipa", map[string]string{"Range": "bytes=0-99"})
	if rangeResponse.Code != http.StatusPartialContent || rangeResponse.Body.Len() != 100 {
		t.Fatalf("base-path IPA range status = %d, body length = %d", rangeResponse.Code, rangeResponse.Body.Len())
	}

	installResponse := request(handler, http.MethodGet, "http://"+host+"/install/"+app.ID, nil)
	if installResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/%s status = %d", app.ID, installResponse.Code)
	}
	installPage := installResponse.Body.String()
	for _, expected := range []string{
		"itms-services://?action=download-manifest",
		`data-base-path="/install"`,
		`href="/install/assets/styles.css`,
	} {
		if !strings.Contains(installPage, expected) {
			t.Errorf("install page does not contain %q", expected)
		}
	}

	assetResponse := request(handler, http.MethodGet, "http://"+host+"/install/assets/styles.css", nil)
	if assetResponse.Code != http.StatusOK || !strings.Contains(assetResponse.Body.String(), "prefers-color-scheme: dark") {
		t.Fatalf("GET /install/assets/styles.css status = %d", assetResponse.Code)
	}
	assertPNG(t, handler, "http://"+host+"/install/icon/"+app.ID+".png")
	assertPNG(t, handler, "http://"+host+"/install/qr/"+app.ID+".png")

	manifestResponse := request(handler, http.MethodGet, "http://"+host+"/install/assets/manifest.json", nil)
	if manifestResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/assets/manifest.json status = %d", manifestResponse.Code)
	}
	var manifest struct {
		ID       string `json:"id"`
		StartURL string `json:"start_url"`
		Scope    string `json:"scope"`
		Icons    []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(manifestResponse.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "/install/" || manifest.StartURL != "/install/" || manifest.Scope != "/install/" {
		t.Fatalf("unexpected base-path manifest: %+v", manifest)
	}
	if len(manifest.Icons) == 0 {
		t.Fatal("base-path manifest has no icons")
	}
	for _, icon := range manifest.Icons {
		if !strings.HasPrefix(icon.Src, "/install/assets/") {
			t.Errorf("manifest icon path = %q, want /install/assets/ prefix", icon.Src)
		}
	}

	filesRedirect := request(handler, http.MethodGet, "http://"+host+"/install/files", nil)
	if filesRedirect.Code != http.StatusFound || filesRedirect.Header().Get("Location") != "/install/files/" {
		t.Fatalf("GET /install/files redirect = %d, Location = %q", filesRedirect.Code, filesRedirect.Header().Get("Location"))
	}

	filesResponse := request(handler, http.MethodGet, "http://"+host+"/install/files/", nil)
	if filesResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/files/ status = %d", filesResponse.Code)
	}
	filesPage := filesResponse.Body.String()
	if !strings.Contains(filesPage, "/install/files/Test.ipa") {
		t.Fatalf("file page does not contain the base-path file URL")
	}
	if strings.Contains(filesPage, `href="/files/`) {
		t.Fatalf("file page contains a root-relative file URL")
	}
}
func TestImplicitInstallPrefixWorkflow(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "Test.ipa"))

	appServer, err := NewAppServer(Config{
		Directory: publishDir,
		Port:      8080,
		Bind:      "127.0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := appServer.Handler()
	const host = "desk.oaife.com"

	redirectResponse := request(handler, http.MethodGet, "http://"+host+"/install", nil)
	if redirectResponse.Code != http.StatusFound || redirectResponse.Header().Get("Location") != "/install/" {
		t.Fatalf("GET /install redirect = %d, Location = %q", redirectResponse.Code, redirectResponse.Header().Get("Location"))
	}

	homeResponse := request(handler, http.MethodGet, "http://"+host+"/install/", nil)
	if homeResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/ status = %d, body = %s", homeResponse.Code, homeResponse.Body.String())
	}
	homePage := homeResponse.Body.String()
	for _, expected := range []string{
		`data-base-path="/install"`,
		`href="/install/assets/styles.css`,
		`href="/install/files/"`,
		`src="/install/assets/app.js`,
	} {
		if !strings.Contains(homePage, expected) {
			t.Errorf("implicit-prefix home page does not contain %q", expected)
		}
	}

	apiResponse := request(handler, http.MethodGet, "http://"+host+"/install/api/apps", nil)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/api/apps status = %d, body = %s", apiResponse.Code, apiResponse.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || len(payload.Apps) != 1 {
		t.Fatalf("apps count = %d, want 1", payload.Count)
	}
	app := payload.Apps[0]
	if got, want := app.InstallPage, "http://"+host+"/install/"+app.ID; got != want {
		t.Errorf("install page URL = %q, want %q", got, want)
	}
	if got, want := app.DownloadURL, "/install/ipa/"+app.ID+".ipa"; got != want {
		t.Errorf("download URL = %q, want %q", got, want)
	}
	if !strings.HasPrefix(app.QRCodeURL, "/install/qr/"+app.ID+".png") {
		t.Errorf("QR code URL = %q, want /install/qr prefix", app.QRCodeURL)
	}
	manifestURL, err := url.Parse(app.ManifestURL)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := manifestURL.Query().Get("fetchurl"), "http://"+host+"/install/ipa/"+app.ID+".ipa"; got != want {
		t.Errorf("OTA fetch URL = %q, want %q", got, want)
	}

	rangeResponse := request(handler, http.MethodGet, "http://"+host+"/install/ipa/"+app.ID+".ipa", map[string]string{"Range": "bytes=0-99"})
	if rangeResponse.Code != http.StatusPartialContent || rangeResponse.Body.Len() != 100 {
		t.Fatalf("implicit-prefix IPA range status = %d, body length = %d", rangeResponse.Code, rangeResponse.Body.Len())
	}

	installResponse := request(handler, http.MethodGet, "http://"+host+"/install/"+app.ID, nil)
	if installResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/%s status = %d", app.ID, installResponse.Code)
	}
	installPage := installResponse.Body.String()
	for _, expected := range []string{
		"itms-services://?action=download-manifest",
		`data-base-path="/install"`,
		`href="/install/assets/styles.css`,
		`rel="manifest" href="/install/assets/manifest.json`,
	} {
		if !strings.Contains(installPage, expected) {
			t.Errorf("implicit-prefix install page does not contain %q", expected)
		}
	}

	assetResponse := request(handler, http.MethodGet, "http://"+host+"/install/assets/styles.css", nil)
	if assetResponse.Code != http.StatusOK || !strings.Contains(assetResponse.Body.String(), "prefers-color-scheme: dark") {
		t.Fatalf("GET /install/assets/styles.css status = %d", assetResponse.Code)
	}
	assertPNG(t, handler, "http://"+host+"/install/icon/"+app.ID+".png")
	assertPNG(t, handler, "http://"+host+"/install/qr/"+app.ID+".png")

	manifestResponse := request(handler, http.MethodGet, "http://"+host+"/install/assets/manifest.json", nil)
	if manifestResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/assets/manifest.json status = %d", manifestResponse.Code)
	}
	var manifest struct {
		ID       string `json:"id"`
		StartURL string `json:"start_url"`
		Scope    string `json:"scope"`
		Icons    []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(manifestResponse.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "/install/" || manifest.StartURL != "/install/" || manifest.Scope != "/install/" {
		t.Fatalf("unexpected implicit-prefix manifest: %+v", manifest)
	}
	if len(manifest.Icons) == 0 {
		t.Fatal("implicit-prefix manifest has no icons")
	}
	for _, icon := range manifest.Icons {
		if !strings.HasPrefix(icon.Src, "/install/assets/") {
			t.Errorf("manifest icon path = %q, want /install/assets/ prefix", icon.Src)
		}
	}

	filesRedirect := request(handler, http.MethodGet, "http://"+host+"/install/files", nil)
	if filesRedirect.Code != http.StatusFound || filesRedirect.Header().Get("Location") != "/install/files/" {
		t.Fatalf("GET /install/files redirect = %d, Location = %q", filesRedirect.Code, filesRedirect.Header().Get("Location"))
	}
	filesResponse := request(handler, http.MethodGet, "http://"+host+"/install/files/", nil)
	if filesResponse.Code != http.StatusOK {
		t.Fatalf("GET /install/files/ status = %d", filesResponse.Code)
	}
	filesPage := filesResponse.Body.String()
	if !strings.Contains(filesPage, "/install/files/Test.ipa") {
		t.Fatal("implicit-prefix file page does not contain the prefixed file URL")
	}
	if strings.Contains(filesPage, `href="/files/`) {
		t.Fatal("implicit-prefix file page contains a root-relative file URL")
	}

	rootResponse := request(handler, http.MethodGet, "http://"+host+"/", nil)
	if rootResponse.Code != http.StatusOK {
		t.Fatalf("root page status = %d", rootResponse.Code)
	}
	rootAPIResponse := request(handler, http.MethodGet, "http://"+host+"/api/apps", nil)
	if rootAPIResponse.Code != http.StatusOK {
		t.Fatalf("root API status = %d", rootAPIResponse.Code)
	}
}
func TestEmptyPublishDirectory(t *testing.T) {
	root := t.TempDir()
	appServer, err := NewAppServer(Config{Directory: root, Port: 8080, Bind: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	response := request(appServer.Handler(), http.MethodGet, "http://192.168.1.25:8080/api/apps", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Apps == nil || len(payload.Apps) != 0 || payload.Errors == nil {
		t.Fatalf("empty directory response must contain empty arrays: %+v", payload)
	}
}

func createTestIPA(t *testing.T, target string) {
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

	iconFile, err := writer.Create("Payload/Test.app/AppIcon60x60@2x.png")
	if err != nil {
		t.Fatal(err)
	}
	icon := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			icon.Set(x, y, color.RGBA{R: 10, G: 132, B: 255, A: 255})
		}
	}
	if err := png.Encode(iconFile, icon); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertPNG(t *testing.T, handler http.Handler, target string) {
	t.Helper()
	response := request(handler, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("%s status = %d", target, response.Code)
	}
	if response.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("%s content type = %q", target, response.Header().Get("Content-Type"))
	}
	if _, format, err := image.Decode(bytes.NewReader(response.Body.Bytes())); err != nil || format != "png" {
		t.Fatalf("%s is not a valid PNG: format=%q err=%v", target, format, err)
	}
}

func request(handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}
