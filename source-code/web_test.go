package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func TestComputeAssetVersionChangesWithContent(t *testing.T) {
	first := fstest.MapFS{
		"app.js": &fstest.MapFile{Data: []byte("first")},
	}
	second := fstest.MapFS{
		"app.js": &fstest.MapFile{Data: []byte("second")},
	}

	versionA := computeAssetVersion(first)
	if versionA == "" || len(versionA) != 12 {
		t.Fatalf("asset version = %q, want 12 hex characters", versionA)
	}
	if again := computeAssetVersion(first); again != versionA {
		t.Fatalf("asset version is not deterministic: %q != %q", again, versionA)
	}
	if versionB := computeAssetVersion(second); versionB == versionA {
		t.Fatalf("asset version did not change after content update: %q", versionB)
	}
}

func TestAssetURLsBustProxyCaches(t *testing.T) {
	appServer, err := NewAppServer(Config{
		Directory: t.TempDir(),
		Port:      8080,
		Bind:      "127.0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := appServer.Handler()
	const host = "ipa.example.com"

	home := request(handler, http.MethodGet, "http://"+host+"/", nil)
	if home.Code != http.StatusOK {
		t.Fatalf("home status = %d", home.Code)
	}
	homePage := home.Body.String()
	for _, asset := range []string{
		"favicon.svg",
		"manifest.json",
		"apple-touch-icon.png",
		"theme.js",
		"styles.css",
		"app.js",
	} {
		expected := "/assets/" + asset + "?v=" + assetVersion
		if !strings.Contains(homePage, expected) {
			t.Errorf("home page does not reference versioned asset %q", expected)
		}
	}
	if expected := "v" + version; !strings.Contains(homePage, expected) {
		t.Errorf("home page does not display site version %q", expected)
	}

	versioned := request(handler, http.MethodGet, "http://"+host+"/assets/styles.css?v="+assetVersion, nil)
	if versioned.Code != http.StatusOK {
		t.Fatalf("versioned asset status = %d", versioned.Code)
	}
	if got := versioned.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Fatalf("versioned asset Cache-Control = %q, want immutable", got)
	}

	unversioned := request(handler, http.MethodGet, "http://"+host+"/assets/styles.css", nil)
	if unversioned.Code != http.StatusOK {
		t.Fatalf("unversioned asset status = %d", unversioned.Code)
	}
	if got := unversioned.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("unversioned asset Cache-Control = %q, want no-cache", got)
	}

	manifestResponse := request(handler, http.MethodGet, "http://"+host+"/assets/manifest.json?v="+assetVersion, nil)
	if manifestResponse.Code != http.StatusOK {
		t.Fatalf("manifest status = %d", manifestResponse.Code)
	}
	var manifest struct {
		Icons []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(manifestResponse.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Icons) == 0 {
		t.Fatal("manifest has no icons")
	}
	for _, icon := range manifest.Icons {
		if !strings.Contains(icon.Src, "?v="+assetVersion) {
			t.Errorf("manifest icon %q is not versioned", icon.Src)
		}
	}
}
