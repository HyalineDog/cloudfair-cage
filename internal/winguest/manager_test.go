package winguest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestManagerStatusAndKey(t *testing.T) {
	m := &Manager{Dir: t.TempDir()}
	if m.Status().Phase != PhaseAbsent {
		t.Fatal("a new guest is absent")
	}
	if err := m.save(record{Installed: true, User: "cage", MemoryMiB: 4096, CPUs: 2}); err != nil {
		t.Fatal(err)
	}
	if m.Status().Phase != PhaseStopped {
		t.Fatal("an installed guest that is not running is stopped")
	}
	a, err := m.key()
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(m.path("ssh_key")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", info.Mode())
	}
	m2 := &Manager{Dir: m.Dir}
	b, err := m2.key()
	if err != nil || string(a.PublicKey().Marshal()) != string(b.PublicKey().Marshal()) {
		t.Fatal("the key is created once and reused")
	}
}

func TestDownloadRejectsIncompleteISO(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("not an iso")) }))
	defer srv.Close()
	m := &Manager{Dir: t.TempDir(), Tools: Tools{ISOURL: srv.URL}, HTTP: srv.Client()}
	if _, err := m.download(context.Background()); err == nil || !strings.Contains(err.Error(), "不完整") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(m.path("windows11.iso")); err == nil {
		t.Fatal("an incomplete download must not be kept as the ISO")
	}
}
