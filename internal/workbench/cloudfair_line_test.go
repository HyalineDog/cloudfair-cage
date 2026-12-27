package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchCloudFairLine(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cage/device/line" || r.Header.Get("Authorization") != "Bearer ccd_test" {
			http.Error(w, `{"error":"bad"}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"content":"vless://x@example.com:443#cf"}`))
		} else {
			_, _ = w.Write([]byte(`{"error":"开通月费后即可使用 Cloud Fair 线路"}`))
		}
	}))
	defer srv.Close()
	old := cloudFairOrigin
	cloudFairOrigin = srv.URL
	defer func() { cloudFairOrigin = old }()

	content, err := fetchCloudFairLine(context.Background(), "ccd_test")
	if err != nil || content != "vless://x@example.com:443#cf" {
		t.Fatalf("content=%q err=%v", content, err)
	}
	for _, code := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden} {
		status = code
		if _, err := fetchCloudFairLine(context.Background(), "ccd_test"); !errors.Is(err, errCloudFairLineGone) {
			t.Fatalf("status %d: err=%v, want errCloudFairLineGone", code, err)
		}
	}
	status = http.StatusBadGateway
	if _, err := fetchCloudFairLine(context.Background(), "ccd_test"); err == nil || errors.Is(err, errCloudFairLineGone) {
		t.Fatalf("502 must keep the current line, err=%v", err)
	}
}
