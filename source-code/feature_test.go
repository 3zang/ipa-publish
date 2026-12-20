package main

import (
	"bytes"
	"encoding/json"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigUploadAndFileDirectoryOptions(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.ini")

	cfg, err := loadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UploadPass != "" {
		t.Fatalf("default upload_pass = %q, want empty", cfg.UploadPass)
	}
	if cfg.HideFileDirectory {
		t.Fatal("file directory should be visible by default")
	}
	defaultContents, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	defaultText := string(defaultContents)
	if !strings.Contains(defaultText, "upload_pass =") || !strings.Contains(defaultText, "show_file_directory = true") {
		t.Fatalf("default config is missing the new options:\n%s", defaultText)
	}

	custom := `[server]
directory = publish
port = 9123
upload_pass = "secret value"
show_file_directory = false
`
	if err := os.WriteFile(configPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UploadPass != "secret value" {
		t.Fatalf("upload_pass = %q, want %q", cfg.UploadPass, "secret value")
	}
	if !cfg.HideFileDirectory {
		t.Fatal("show_file_directory = false did not hide the file directory")
	}
	if got, want := filepath.Clean(cfg.Directory), filepath.Join(root, "publish"); got != want {
		t.Fatalf("directory = %q, want %q", got, want)
	}

	if err := os.WriteFile(configPath, []byte("[server]\nshow_file_directory = maybe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(configPath); err == nil {
		t.Fatal("invalid show_file_directory value should fail")
	}
}

func TestUploadAPIWorkflow(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	sourceDir := filepath.Join(root, "source")
	statsPath := filepath.Join(root, "stats.json")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceIPA := filepath.Join(sourceDir, "Uploaded.ipa")
	createTestIPA(t, sourceIPA)
	ipaBytes, err := os.ReadFile(sourceIPA)
	if err != nil {
		t.Fatal(err)
	}

	disabledServer, err := NewAppServer(Config{
		Directory: publishDir,
		Port:      8080,
		Bind:      "127.0.0.1",
		StatsPath: statsPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	response := uploadRequest(t, disabledServer.Handler(), "http://192.168.1.25:8080/api/upload?upload_pass=secret", "file", "Disabled.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusForbidden {
		t.Fatalf("disabled upload status = %d, want 403; body=%s", response.Code, response.Body.String())
	}

	server, err := NewAppServer(Config{
		Directory:  publishDir,
		Port:       8080,
		Bind:       "127.0.0.1",
		UploadPass: "secret",
		StatsPath:  statsPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	const host = "http://192.168.1.25:8080"

	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=wrong", "file", "Wrong.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key status = %d, want 401; body=%s", response.Code, response.Body.String())
	}
	response = uploadRequest(t, handler, host+"/api/upload", "file", "Missing.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d, want 401; body=%s", response.Code, response.Body.String())
	}

	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "Query.ipa", ipaBytes, nil, map[string]string{"note": "ignored"})
	if response.Code != http.StatusOK {
		t.Fatalf("query-key upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}
	var uploaded uploadResponse
	if err := json.Unmarshal(response.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if !uploaded.OK || uploaded.File != "Query.ipa" || uploaded.ID == "" || uploaded.Name != "测试应用" || uploaded.Version != "1.2.3" {
		t.Fatalf("unexpected upload response: %+v", uploaded)
	}
	if got, want := uploaded.InstallPageURL, host+"/install/"+uploaded.ID; got != want {
		t.Fatalf("install page URL = %q, want %q", got, want)
	}
	uploadedBytes, err := os.ReadFile(filepath.Join(publishDir, "Query.ipa"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(uploadedBytes, ipaBytes) {
		t.Fatal("uploaded IPA contents do not match the request")
	}

	response = uploadRequest(t, handler, host+"/api/upload", "file", "Header.ipa", ipaBytes, map[string]string{"X-Upload-Pass": "secret"}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("header-key upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}
	response = uploadRequest(t, handler, host+"/api/upload", "file", "Bearer.ipa", ipaBytes, map[string]string{"Authorization": "Bearer secret"}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("bearer-key upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}

	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "Query.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("overwrite upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}

	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "NotAnIPA.txt", ipaBytes, nil, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("non-IPA upload status = %d, want 400; body=%s", response.Code, response.Body.String())
	}
	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "Broken.ipa", []byte("not a zip"), nil, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("broken IPA upload status = %d, want 400; body=%s", response.Code, response.Body.String())
	}
	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "Empty.ipa", nil, nil, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("empty IPA upload status = %d, want 400; body=%s", response.Code, response.Body.String())
	}
	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "CON.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("reserved-name upload status = %d, want 400; body=%s", response.Code, response.Body.String())
	}

	response = uploadRequest(t, handler, host+"/api/upload?upload_pass=secret", "file", "../../Escape.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("sanitized filename upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Escape.ipa")); !os.IsNotExist(err) {
		t.Fatalf("upload escaped the publish directory: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(publishDir, "Escape.ipa")); err != nil {
		t.Fatalf("sanitized upload was not saved in the publish directory: %v", err)
	}

	appsHTTPResponse := request(handler, http.MethodGet, host+"/api/apps", nil)
	if appsHTTPResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/apps status = %d, body=%s", appsHTTPResponse.Code, appsHTTPResponse.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(appsHTTPResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 4 || payload.TotalInstallCount != 0 {
		t.Fatalf("apps payload = count %d, total installs %d; want 4 and 0", payload.Count, payload.TotalInstallCount)
	}
	for _, app := range payload.Apps {
		if app.InstallCount != 0 {
			t.Fatalf("newly uploaded app %q install count = %d, want 0", app.FileName, app.InstallCount)
		}
	}

	response = request(handler, http.MethodGet, host+"/api/upload?upload_pass=secret", nil)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /api/upload status = %d, Allow = %q", response.Code, response.Header().Get("Allow"))
	}
	assertNoUploadTempFiles(t, publishDir)
}

func TestUploadAPIWithBasePath(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceIPA := filepath.Join(root, "BasePath.ipa")
	createTestIPA(t, sourceIPA)
	ipaBytes, err := os.ReadFile(sourceIPA)
	if err != nil {
		t.Fatal(err)
	}

	server, err := NewAppServer(Config{
		Directory:  publishDir,
		Port:       8080,
		Bind:       "127.0.0.1",
		BasePath:   "/install",
		UploadPass: "secret",
		StatsPath:  filepath.Join(root, "stats.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	const host = "http://192.168.1.25:8080"

	response := uploadRequest(t, handler, host+"/install/api/upload?upload_pass=secret", "file", "BasePath.ipa", ipaBytes, nil, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("base-path upload status = %d, want 200; body=%s", response.Code, response.Body.String())
	}
	var uploaded uploadResponse
	if err := json.Unmarshal(response.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if got, want := uploaded.InstallPageURL, host+"/install/"+uploaded.ID; got != want {
		t.Fatalf("base-path install page URL = %q, want %q", got, want)
	}
	installPage := request(handler, http.MethodGet, uploaded.InstallPageURL, nil)
	if installPage.Code != http.StatusOK {
		t.Fatalf("base-path install page status = %d, body=%s", installPage.Code, installPage.Body.String())
	}
	decodedPage := html.UnescapeString(installPage.Body.String())
	const installLinkMarker = `href="itms-services://?action=download-manifest&url=`
	start := strings.Index(decodedPage, installLinkMarker)
	if start < 0 {
		t.Fatalf("base-path install page is missing the OTA install link:\n%s", installPage.Body.String())
	}
	start += len(`href="`)
	end := strings.Index(decodedPage[start:], `"`)
	if end < 0 {
		t.Fatal("base-path install link is not terminated")
	}
	installURL, err := url.Parse(decodedPage[start : start+end])
	if err != nil {
		t.Fatalf("parse install URL: %v", err)
	}
	manifestURL, err := url.Parse(installURL.Query().Get("url"))
	if err != nil {
		t.Fatalf("parse manifest URL: %v", err)
	}
	if got, want := manifestURL.Query().Get("fetchurl"), host+"/install/ipa/"+uploaded.ID+".ipa"; got != want {
		t.Fatalf("base-path fetchurl = %q, want %q", got, want)
	}
}

func TestInstallStatisticsPersistence(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	statsPath := filepath.Join(root, "stats", "install-stats.json")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "First.ipa"))
	createTestIPA(t, filepath.Join(publishDir, "Second.ipa"))

	cfg := Config{
		Directory: publishDir,
		Port:      8080,
		Bind:      "127.0.0.1",
		StatsPath: statsPath,
	}
	server, err := NewAppServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	const host = "http://192.168.1.25:8080"

	payload := fetchApps(t, handler, host+"/api/apps")
	if payload.Count != 2 || payload.TotalInstallCount != 0 {
		t.Fatalf("initial apps payload = count %d, total %d", payload.Count, payload.TotalInstallCount)
	}
	first := findAppByFileName(t, payload.Apps, "First.ipa")
	second := findAppByFileName(t, payload.Apps, "Second.ipa")

	firstCount := incrementInstall(t, handler, host, first.ID)
	if firstCount.InstallCount != 1 || firstCount.TotalInstallCount != 1 {
		t.Fatalf("first increment response = %+v", firstCount)
	}
	firstCount = incrementInstall(t, handler, host, first.ID)
	if firstCount.InstallCount != 2 || firstCount.TotalInstallCount != 2 {
		t.Fatalf("second increment response = %+v", firstCount)
	}
	secondCount := incrementInstall(t, handler, host, second.ID)
	if secondCount.InstallCount != 1 || secondCount.TotalInstallCount != 3 {
		t.Fatalf("second app increment response = %+v", secondCount)
	}

	payload = fetchApps(t, handler, host+"/api/apps")
	if payload.TotalInstallCount != 3 {
		t.Fatalf("total install count = %d, want 3", payload.TotalInstallCount)
	}
	if got := findAppByFileName(t, payload.Apps, "First.ipa").InstallCount; got != 2 {
		t.Fatalf("first app install count = %d, want 2", got)
	}
	if got := findAppByFileName(t, payload.Apps, "Second.ipa").InstallCount; got != 1 {
		t.Fatalf("second app install count = %d, want 1", got)
	}
	if _, err := os.Stat(statsPath); err != nil {
		t.Fatalf("stats file was not persisted: %v", err)
	}

	reloaded, err := NewAppServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	payload = fetchApps(t, reloaded.Handler(), host+"/api/apps")
	if payload.TotalInstallCount != 3 {
		t.Fatalf("reloaded total install count = %d, want 3", payload.TotalInstallCount)
	}
	if got := findAppByFileName(t, payload.Apps, "First.ipa").InstallCount; got != 2 {
		t.Fatalf("reloaded first app install count = %d, want 2", got)
	}

	invalidID := "0000000000000000"
	if invalidID == first.ID || invalidID == second.ID {
		invalidID = "ffffffffffffffff"
	}
	response := request(handler, http.MethodPost, host+"/api/install/"+invalidID, nil)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown app install status = %d, want 404", response.Code)
	}
	response = request(handler, http.MethodGet, host+"/api/install/"+first.ID, nil)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET install count status = %d, Allow = %q", response.Code, response.Header().Get("Allow"))
	}

	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	failingStats := newInstallStats(filepath.Join(blocker, "stats.json"))
	if count, err := failingStats.Increment(first.ID); err == nil || count != 0 {
		t.Fatalf("failing increment = count %d, err %v; want 0 and an error", count, err)
	}
	if got := failingStats.Count(first.ID); got != 0 {
		t.Fatalf("failed increment was not rolled back: count = %d", got)
	}
}

func TestHideFileDirectoryOption(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "Test.ipa"))

	server, err := NewAppServer(Config{
		Directory:         publishDir,
		Port:              8080,
		Bind:              "127.0.0.1",
		BasePath:          "/install",
		HideFileDirectory: true,
		StatsPath:         filepath.Join(root, "stats.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	const host = "http://192.168.1.25:8080"

	home := request(handler, http.MethodGet, host+"/", nil)
	if home.Code != http.StatusOK {
		t.Fatalf("home status = %d", home.Code)
	}
	homeBody := home.Body.String()
	if !strings.Contains(homeBody, `data-show-files="false"`) {
		t.Fatal("home page does not expose data-show-files=false")
	}
	if strings.Contains(homeBody, "文件目录") {
		t.Fatal("home page still contains a file-directory link when disabled")
	}

	for _, target := range []string{"/files/", "/files/Test.ipa", "/install/files/", "/install/files/Test.ipa"} {
		response := request(handler, http.MethodGet, host+target, nil)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", target, response.Code)
		}
	}

	payload := fetchApps(t, handler, host+"/api/apps")
	if payload.Count != 1 {
		t.Fatalf("apps count = %d, want 1", payload.Count)
	}
	app := payload.Apps[0]
	installPage := request(handler, http.MethodGet, host+"/install/"+app.ID, nil)
	if installPage.Code != http.StatusOK {
		t.Fatalf("install page status = %d", installPage.Code)
	}
	if strings.Contains(installPage.Body.String(), "文件目录") {
		t.Fatal("install page still contains a file-directory link when disabled")
	}
}

func TestFileDirectoryRemainsVisibleByDefault(t *testing.T) {
	root := t.TempDir()
	publishDir := filepath.Join(root, "publish")
	if err := os.MkdirAll(publishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestIPA(t, filepath.Join(publishDir, "Test.ipa"))

	server, err := NewAppServer(Config{
		Directory: publishDir,
		Port:      8080,
		Bind:      "127.0.0.1",
		StatsPath: filepath.Join(root, "stats.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	const host = "http://192.168.1.25:8080"

	home := request(handler, http.MethodGet, host+"/", nil)
	if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "文件目录") {
		t.Fatalf("home page should contain the file directory link; status=%d", home.Code)
	}
	files := request(handler, http.MethodGet, host+"/files/", nil)
	if files.Code != http.StatusOK || !strings.Contains(files.Body.String(), "Test.ipa") {
		t.Fatalf("file directory status = %d", files.Code)
	}
}

func uploadRequest(t *testing.T, handler http.Handler, target, fieldName, fileName string, content []byte, headers map[string]string, extraFields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range extraFields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, target, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func fetchApps(t *testing.T, handler http.Handler, target string) appsResponse {
	t.Helper()
	response := request(handler, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, body=%s", target, response.Code, response.Body.String())
	}
	var payload appsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func findAppByFileName(t *testing.T, apps []appDTO, fileName string) appDTO {
	t.Helper()
	for _, app := range apps {
		if app.FileName == fileName {
			return app
		}
	}
	t.Fatalf("app %q not found in %+v", fileName, apps)
	return appDTO{}
}

func incrementInstall(t *testing.T, handler http.Handler, host, id string) installCountResponse {
	t.Helper()
	response := request(handler, http.MethodPost, host+"/api/install/"+id, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("POST install count status = %d, body=%s", response.Code, response.Body.String())
	}
	var payload installCountResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func assertNoUploadTempFiles(t *testing.T, directory string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".ipa-upload-") {
			t.Fatalf("temporary upload file was not cleaned up: %s", entry.Name())
		}
	}
}
