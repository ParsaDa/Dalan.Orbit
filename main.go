package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Settings. Everything here can be changed with Orbit's environment variables,
// so this file rarely needs editing.

// publicDefault is the port Orbit sends traffic to; it must equal the "App Port" set in Orbit.
const publicDefault = "2053"

// Internal-only ports, never exposed to the internet.
const (
	panelPort = "20530" // the Dalan panel
	subPort   = "2096"  // the panel's subscription server
	subPrefix = "/sub/" // URL path forwarded to subscriptions
)

// INBOUNDS = comma-separated "path=port" pairs, one per Xray inbound,
// for example /zedone/=20868,/zedone2/=20869. In the panel an inbound must use
// the same port and the same WebSocket path.
const defaultInbounds = "/zedone/=20868"

type route struct {
	prefix string
	proxy  *httputil.ReverseProxy
}

func getenv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func proxyTo(port string) *httputil.ReverseProxy {
	target, _ := url.Parse("http://127.0.0.1:" + port)
	return httputil.NewSingleHostReverseProxy(target)
}

func parseRoutes(spec, public string) []route {
	reserved := map[string]bool{panelPort: true, subPort: true, public: true}
	var routes []route
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, "=", 2)
		if len(parts) != 2 {
			fmt.Println("ignoring bad INBOUNDS entry (use /path/=port):", item)
			continue
		}
		prefix := normalizePath(parts[0])
		port := strings.TrimSpace(parts[1])
		n, err := strconv.Atoi(port)
		if err != nil || n < 1024 || n > 65535 || reserved[port] {
			fmt.Println("ignoring INBOUNDS entry with unusable port:", item)
			continue
		}
		routes = append(routes, route{prefix: prefix, proxy: proxyTo(port)})
		fmt.Printf("route: %s -> 127.0.0.1:%s\n", prefix, port)
	}
	// Longest path first, so /zedone2/ is matched before /zedone/.
	sort.Slice(routes, func(i, j int) bool { return len(routes[i].prefix) > len(routes[j].prefix) })
	return routes
}

// assetName is the Dalan release archive that runs on this machine.
func assetName(goarch string) (string, error) {
	switch goarch {
	case "amd64", "arm64", "386":
		return "x-ui-linux-" + goarch + ".tar.gz", nil
	}
	return "", fmt.Errorf("no Dalan release for %s", goarch)
}

// releaseURL follows the latest release, or pins one with DALAN_VERSION (for example v0.7.7).
func releaseURL(version, asset string) string {
	if version == "latest" {
		return "https://github.com/ParsaDa/Dalan/releases/latest/download/" + asset
	}
	return "https://github.com/ParsaDa/Dalan/releases/download/" + version + "/" + asset
}

// loginToSet decides the panel login to store. Both variables set always win; with neither set the
// first start gets admin/admin and a later start keeps whatever password the owner chose in the panel.
func loginToSet(user, pass string, fresh bool) (string, string, bool) {
	switch {
	case user != "" && pass != "":
		return user, pass, true
	case user == "" && pass == "" && fresh:
		return "admin", "admin", true
	}
	return "", "", false
}

// panelEnv is the panel's environment: the platform's PORT belongs to the front door here, and left in
// it would make the panel open a second front door on the same port.
func panelEnv(parent []string, dataDir string) []string {
	env := make([]string, 0, len(parent)+2)
	for _, kv := range parent {
		if !strings.HasPrefix(kv, "PORT=") {
			env = append(env, kv)
		}
	}
	return append(env,
		"XUI_DB_FOLDER="+dataDir,
		"XUI_LOG_FOLDER="+filepath.Join(dataDir, "logs"),
	)
}

// runX runs one x-ui command and reports whether it succeeded.
func runX(binPath, installDir string, env []string, args ...string) error {
	c := exec.Command(binPath, args...)
	c.Dir = installDir
	c.Env = env
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}

func runPanelSetting(binPath, installDir string, env []string, args ...string) {
	if err := runX(binPath, installDir, env, append([]string{"setting"}, args...)...); err != nil {
		fmt.Println("warning: x-ui setting", strings.Join(args, " "), "failed:", err)
	}
}

func main() {
	appDir := getenv("APP_DIR", "/app")
	installDir := filepath.Join(appDir, "x-ui")
	binPath := filepath.Join(installDir, "x-ui")
	dataDir := filepath.Join(appDir, "data")
	public := getenv("PUBLIC_PORT", publicDefault)
	panelPath := "/"
	if v := getenv("PANEL_PATH", "/"); v != "/" {
		panelPath = normalizePath(v)
	}

	// 1. Download the official Dalan release once (skipped if it is already there).
	downloaded := false
	if _, err := os.Stat(binPath); os.IsNotExist(err) {
		asset, err := assetName(runtime.GOARCH)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		src := releaseURL(getenv("DALAN_VERSION", "latest"), asset)
		fmt.Println("Downloading Dalan release:", src)
		if err := downloadAndExtract(src, appDir); err != nil {
			fmt.Println("download error:", err)
			os.Exit(1)
		}
		downloaded = true
	}

	// 2. Make the binaries executable.
	os.Chmod(binPath, 0o755)
	filepath.Walk(filepath.Join(installDir, "bin"), func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})

	// 3. Folders for the database and logs; the database file is how a first start is told from a restart.
	_, dbErr := os.Stat(filepath.Join(dataDir, "x-ui.db"))
	freshData := os.IsNotExist(dbErr)
	os.MkdirAll(filepath.Join(dataDir, "logs"), 0o755)
	env := panelEnv(os.Environ(), dataDir)

	// 4. Store the internal port, the secret panel path and, when asked, the login in the panel's own settings.
	runPanelSetting(binPath, installDir, env, "-port", panelPort)
	runPanelSetting(binPath, installDir, env, "-webBasePath", panelPath)
	if user, pass, ok := loginToSet(getenv("DALAN_ADMIN_USER", ""), os.Getenv("DALAN_ADMIN_PASSWORD"), freshData); ok {
		runPanelSetting(binPath, installDir, env, "-username", user, "-password", pass)
	} else if (os.Getenv("DALAN_ADMIN_USER") != "") != (os.Getenv("DALAN_ADMIN_PASSWORD") != "") {
		fmt.Println("DALAN_ADMIN_USER and DALAN_ADMIN_PASSWORD must be set together; keeping the current login")
	}

	// 5. This server has no shell, so a fresh download gets its tunnel engines installed here.
	if downloaded {
		if err := runX(binPath, installDir, env, "install-engines"); err != nil {
			fmt.Println("warning: x-ui install-engines failed:", err)
		}
	}

	// 6. Start the real panel on the internal port.
	cmd := exec.Command(binPath)
	cmd.Dir = installDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		fmt.Println("failed to start x-ui:", err)
		os.Exit(1)
	}

	// 7. Start the front door on the public port.
	routes := parseRoutes(getenv("INBOUNDS", defaultInbounds), public)
	go startProxy(public, routes, panelPath)

	if err := cmd.Wait(); err != nil {
		fmt.Println("x-ui stopped:", err)
		os.Exit(1)
	}
}

func startProxy(public string, routes []route, panelPath string) {
	panel, sub := proxyTo(panelPort), proxyTo(subPort)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		for _, rt := range routes {
			if strings.HasPrefix(p, rt.prefix) {
				rt.proxy.ServeHTTP(w, r)
				return
			}
		}
		if strings.HasPrefix(p, subPrefix) {
			sub.ServeHTTP(w, r)
			return
		}
		if panelPath == "/" || strings.HasPrefix(p, panelPath) {
			panel.ServeHTTP(w, r)
			return
		}
		// Orbit's health check requests "/" and needs a 200 answer.
		if p == "/" || p == "/healthz" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "ok")
			return
		}
		http.NotFound(w, r)
	})

	srv := &http.Server{Addr: ":" + public, Handler: mux, ReadHeaderTimeout: 30 * time.Second}
	fmt.Println("Front door listening on :" + public + " (panel path " + panelPath + ")")
	if err := srv.ListenAndServe(); err != nil {
		fmt.Println("proxy error:", err)
		os.Exit(1)
	}
}

func fetch(src string) ([]byte, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(src)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: bad status: %s", src, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// downloadAndExtract installs a release only after its published SHA-256 matches the archive.
func downloadAndExtract(src, dest string) error {
	archive, err := fetch(src)
	if err != nil {
		return err
	}
	sums, err := fetch(src + ".sha256")
	if err != nil {
		return fmt.Errorf("checksum file: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(strings.Fields(string(sums) + " ")[0]))
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("checksum mismatch for %s", src)
	}
	return extract(archive, dest)
}

func extract(archive []byte, dest string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	defer gz.Close()

	root := filepath.Clean(dest) + string(os.PathSeparator)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, hdr.Name)
		if !strings.HasPrefix(target+string(os.PathSeparator), root) { // block ../ tricks
			return fmt.Errorf("unsafe path in archive: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(target), 0o755)
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			f.Close()
		}
	}
}
