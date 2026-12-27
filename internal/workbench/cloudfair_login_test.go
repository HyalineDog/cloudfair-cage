package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCloudFairLoginPairsAndSavesToken(t *testing.T) {
	var approved atomic.Bool
	var opened atomic.Value
	platform := httptest.NewServer(nil)
	defer platform.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cage/pair/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Requested-With") != "claude-platform" {
			http.Error(w, "csrf", 403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-secret", "user_code": "ABCD-EFGH",
			"verify_url": platform.URL + "/#cage-pair=ABCD-EFGH", "interval": 2, "expires_in": 600})
	})
	mux.HandleFunc("POST /api/cage/pair/poll", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if in["device_code"] != "dev-secret" {
			http.Error(w, "bad", 400)
			return
		}
		if !approved.Load() {
			w.WriteHeader(http.StatusPreconditionRequired)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": "ccd_" + strings.Repeat("a", 43), "base_url": platform.URL + "/cage-api", "account": "zhan", "device_id": "dev_1"})
	})
	platform.Config.Handler = mux
	oldOrigin, oldOpen := cloudFairOrigin, openBrowser
	cloudFairOrigin, openBrowser = platform.URL, func(u string) error { opened.Store(u); return nil }
	defer func() { cloudFairOrigin, openBrowser = oldOrigin, oldOpen }()

	dir := t.TempDir()
	s := &Server{configPath: filepath.Join(dir, "config.json")}
	rec := httptest.NewRecorder()
	s.cloudFairLogin(rec, httptest.NewRequest("POST", "/api/cloudfair/login", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ABCD-EFGH") {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	if opened.Load() != platform.URL+"/#cage-pair=ABCD-EFGH" {
		t.Fatalf("browser opened %v", opened.Load())
	}
	approved.Store(true)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, ok := s.loadCloudFair(); ok {
			if c.Account != "zhan" {
				t.Fatalf("account %q", c.Account)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("token not saved")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Windows protects the file with an ACL (WritePrivate), not mode bits.
	if info, err := os.Stat(s.cloudFairPath()); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		t.Fatalf("credential file must be private: %v %v", info.Mode(), err)
	}
	settings, _ := cloudFairSettings(cloudFairCredential{Token: "ccd_x", BaseURL: platform.URL + "/cage-api"})
	if !strings.Contains(string(settings), `"ANTHROPIC_AUTH_TOKEN": "ccd_x"`) || !strings.Contains(string(settings), "DISABLE_NONESSENTIAL_TRAFFIC") {
		t.Fatalf("settings %s", settings)
	}
	rec = httptest.NewRecorder()
	s.cloudFairLogout(rec, httptest.NewRequest("POST", "/api/cloudfair/logout", nil))
	if _, ok := s.loadCloudFair(); ok || rec.Code != 200 {
		t.Fatal("logout must remove the credential")
	}
}

func TestCloudFairRejectsForeignAddresses(t *testing.T) {
	if validCloudFairBase("https://evil.example/cage-api") || !validCloudFairBase(cloudFairOrigin+"/cage-api") {
		t.Fatal("only the platform's own API address is accepted")
	}
	dir := t.TempDir()
	s := &Server{configPath: filepath.Join(dir, "config.json")}
	writePrivate(s.cloudFairPath(), cloudFairCredential{Token: "ccd_" + strings.Repeat("a", 43), BaseURL: "https://evil.example/cage-api"})
	if _, ok := s.loadCloudFair(); ok {
		t.Fatal("a saved credential pointing elsewhere is ignored")
	}
}
