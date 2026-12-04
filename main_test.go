package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func releaseServer(t *testing.T, archive []byte, sumLine string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/x-ui-linux-amd64.tar.gz", func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
	mux.HandleFunc("/x-ui-linux-amd64.tar.gz.sha256", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(sumLine)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/x-ui-linux-amd64.tar.gz"
}

func sumOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestInstallsAReleaseWhoseChecksumMatches(t *testing.T) {
	archive := tarball(t, map[string]string{"x-ui/x-ui": "binary", "x-ui/bin/xray-linux-amd64": "xray"})
	url := releaseServer(t, archive, sumOf(archive)+"  x-ui-linux-amd64.tar.gz\n")
	dest := t.TempDir()

	if err := downloadAndExtract(url, dest); err != nil {
		t.Fatalf("downloadAndExtract: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "x-ui", "bin", "xray-linux-amd64"))
	if err != nil || string(got) != "xray" {
		t.Fatalf("xray = %q, %v; want it extracted from the archive", got, err)
	}
}

func TestRefusesAReleaseWhoseChecksumDiffers(t *testing.T) {
	archive := tarball(t, map[string]string{"x-ui/x-ui": "binary"})
	url := releaseServer(t, archive, strings.Repeat("0", 64)+"  x-ui-linux-amd64.tar.gz\n")
	dest := t.TempDir()

	err := downloadAndExtract(url, dest)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("error = %v, want a checksum error", err)
	}
	if _, statErr := os.Stat(filepath.Join(dest, "x-ui")); statErr == nil {
		t.Fatal("a release that failed its checksum was still extracted")
	}
}

func TestRefusesAnArchiveThatWritesOutsideTheInstallFolder(t *testing.T) {
	archive := tarball(t, map[string]string{"../evil": "x"})
	url := releaseServer(t, archive, sumOf(archive))
	parent := t.TempDir()
	dest := filepath.Join(parent, "app")

	err := downloadAndExtract(url, dest)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("error = %v, want an unsafe path error", err)
	}
	if _, statErr := os.Stat(filepath.Join(parent, "evil")); statErr == nil {
		t.Fatal("the archive wrote outside the install folder")
	}
}

func TestAssetNameFollowsTheMachine(t *testing.T) {
	tests := []struct {
		goarch, want string
		ok           bool
	}{
		{"amd64", "x-ui-linux-amd64.tar.gz", true},
		{"arm64", "x-ui-linux-arm64.tar.gz", true},
		{"386", "x-ui-linux-386.tar.gz", true},
		{"riscv64", "", false},
	}
	for _, tt := range tests {
		got, err := assetName(tt.goarch)
		if (err == nil) != tt.ok || got != tt.want {
			t.Fatalf("assetName(%q) = %q, %v; want %q ok=%t", tt.goarch, got, err, tt.want, tt.ok)
		}
	}
}

func TestReleaseURLPinsAVersionOrFollowsLatest(t *testing.T) {
	if got := releaseURL("latest", "x.tar.gz"); got != "https://github.com/ParsaDa/Dalan/releases/latest/download/x.tar.gz" {
		t.Fatalf("latest url = %s", got)
	}
	if got := releaseURL("v0.7.7", "x.tar.gz"); got != "https://github.com/ParsaDa/Dalan/releases/download/v0.7.7/x.tar.gz" {
		t.Fatalf("pinned url = %s", got)
	}
}

func TestParseRoutesKeepsLongestPathFirstAndDropsReservedPorts(t *testing.T) {
	routes := parseRoutes("/a/=20868,/a/b/=20869,/x/=2053,/y/=80,bad", "2053")
	if len(routes) != 2 || routes[0].prefix != "/a/b/" || routes[1].prefix != "/a/" {
		t.Fatalf("routes = %+v, want /a/b/ then /a/ and nothing else", routes)
	}
}

func TestFirstStartLoginDefaultsToAdminAndASavedPasswordIsKept(t *testing.T) {
	tests := []struct {
		name, user, pass string
		fresh            bool
		wantUser         string
		wantPass         string
		wantApply        bool
	}{
		{name: "fresh data, nothing set", fresh: true, wantUser: "admin", wantPass: "admin", wantApply: true},
		{name: "old data, nothing set", fresh: false},
		{name: "both set on fresh data", user: "owner", pass: "s3 cret", fresh: true, wantUser: "owner", wantPass: "s3 cret", wantApply: true},
		{name: "both set on old data", user: "owner", pass: "s3 cret", wantUser: "owner", wantPass: "s3 cret", wantApply: true},
		{name: "only the user", user: "owner", fresh: true},
		{name: "only the password", pass: "s3cret", fresh: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			user, pass, apply := loginToSet(tt.user, tt.pass, tt.fresh)
			if apply != tt.wantApply || user != tt.wantUser || pass != tt.wantPass {
				t.Fatalf("loginToSet = %q, %q, %t; want %q, %q, %t", user, pass, apply, tt.wantUser, tt.wantPass, tt.wantApply)
			}
		})
	}
}

func TestPanelEnvironmentDropsThePlatformPort(t *testing.T) {
	got := panelEnv([]string{"PATH=/bin", "PORT=2053", "PORTAL=x", "DALAN_FRONT_PORT=9", "HOME=/root"}, "/data")
	want := []string{"PATH=/bin", "PORTAL=x", "DALAN_FRONT_PORT=9", "HOME=/root", "XUI_DB_FOLDER=/data", "XUI_LOG_FOLDER=" + filepath.Join("/data", "logs")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("panelEnv = %v, want %v", got, want)
	}
}
