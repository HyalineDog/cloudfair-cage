package workbench

// Cloud Fair: every byte the guests send leaves through the Cloud Fair line
// bound to the signed-in website account. The line is fetched with the device
// token, imported as the "Cloud Fair 线路" proxy source and selected. When the
// account signs out, the device is removed or the account can no longer use
// the line, the source is deleted, which leaves Cage without a proxy: Cage
// keeps the guest network closed then (fail closed), it never falls back to
// the host network.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

const cloudFairSourceName = "Cloud Fair 线路"

// cloudFairLineEvery is how often the line is checked again: a new node
// rotation, a revoked device or a lapsed account takes effect within it.
var cloudFairLineEvery = 10 * time.Minute

// errCloudFairLineGone means the platform refused the line for this device.
var errCloudFairLineGone = errors.New("Cloud Fair 线路不可用")

func (s *Server) cloudFairLineHashFile() string {
	return filepath.Join(filepath.Dir(s.configPath), "cloudfair-line.sha256")
}

// fetchCloudFairLine returns the line content, or errCloudFairLineGone with
// the platform's reason when the device may not use it.
func fetchCloudFairLine(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cloudFairOrigin+"/api/cage/device/line", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := cloudFairHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, managedproxy.MaxImport+1))
	var out struct {
		Content string `json:"content"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case res.StatusCode == http.StatusOK && strings.TrimSpace(out.Content) != "":
		return out.Content, nil
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusPaymentRequired ||
		res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound:
		if out.Error == "" {
			out.Error = res.Status
		}
		return "", fmt.Errorf("%w：%s", errCloudFairLineGone, out.Error)
	default:
		return "", fmt.Errorf("读取 Cloud Fair 线路失败：%s", res.Status)
	}
}

func cloudFairSource(p *managedproxy.Store) *managedproxy.Source {
	for i := range p.Sources {
		if p.Sources[i].Name == cloudFairSourceName {
			return &p.Sources[i]
		}
	}
	return nil
}

// syncCloudFairLine runs inside a proxy job. A network error keeps the current
// line: the platform being unreachable means the line is down too, and Cage's
// own exit check closes the network then.
func (s *Server) syncCloudFairLine(ctx context.Context) error {
	c, signedIn := s.loadCloudFair()
	content := ""
	if signedIn {
		var err error
		if content, err = fetchCloudFairLine(ctx, c.Token); err != nil && !errors.Is(err, errCloudFairLineGone) {
			return err
		} else if err != nil {
			s.setCloudFairLineNote(err.Error())
			content = ""
		}
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	src := cloudFairSource(&p)
	if content == "" {
		_ = os.Remove(s.cloudFairLineHashFile())
		if src == nil {
			return nil
		}
		return s.changeProxy("delete", proxyInput{ID: src.ID}, nil)
	}
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	var old string
	if data, err := os.ReadFile(s.cloudFairLineHashFile()); err == nil {
		_ = json.Unmarshal(data, &old)
	}
	if src == nil || old != hash {
		if src != nil {
			if err := s.changeProxy("delete", proxyInput{ID: src.ID}, nil); err != nil {
				return err
			}
		}
		if err := s.changeProxy("import", proxyInput{Name: cloudFairSourceName, Content: content}, nil); err != nil {
			return err
		}
		if err := writePrivate(s.cloudFairLineHashFile(), hash); err != nil {
			return err
		}
		if p, err = managedproxy.Load(s.profile); err != nil {
			return err
		}
		if src = cloudFairSource(&p); src == nil {
			return errors.New("导入 Cloud Fair 线路后找不到它")
		}
	}
	if len(src.Nodes) == 0 {
		return errors.New("Cloud Fair 线路里没有可用节点")
	}
	// Keep the guests on the Cloud Fair node even if another one was picked.
	for _, n := range src.Nodes {
		if p.Selected == n.ID && len(p.Chain) == 0 && len(p.RouteHops) == 0 {
			s.setCloudFairLineNote("")
			return nil
		}
	}
	if err := s.changeProxy("select", proxyInput{NodeID: src.Nodes[0].ID}, nil); err != nil {
		return err
	}
	s.setCloudFairLineNote("")
	return nil
}

func (s *Server) setCloudFairLineNote(note string) {
	s.cloudFair.mu.Lock()
	s.cloudFair.lineNote = note
	s.cloudFair.mu.Unlock()
}

// cloudFairLineNeeded reports whether there is anything to sync: a signed-in
// account, or a Cloud Fair source left from one. A Cage that never signed in
// is never touched.
func (s *Server) cloudFairLineNeeded() bool {
	if _, signedIn := s.loadCloudFair(); signedIn {
		return true
	}
	p, err := managedproxy.Load(s.profile)
	return err == nil && cloudFairSource(&p) != nil
}

// queueCloudFairLine submits a line sync as a proxy job and keeps the
// periodic check running while it is needed; a busy job queue is retried by
// the next tick.
func (s *Server) queueCloudFairLine() {
	if !s.cloudFairLineNeeded() {
		return
	}
	_, _ = s.submitJobWithInitiatorTarget(desktopclient.JobInitiatorDesktop, "proxy", "", func() error {
		ctx, cancel := context.WithTimeout(s.operationContext(), 2*time.Minute)
		defer cancel()
		return s.syncCloudFairLine(ctx)
	})
	s.ensureCloudFairLineLoop()
}

func (s *Server) ensureCloudFairLineLoop() {
	st := &s.cloudFair
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lineLoop || !s.cloudFairLineNeeded() {
		return
	}
	st.lineLoop = true
	go func() {
		for {
			time.Sleep(cloudFairLineEvery)
			if !s.cloudFairLineNeeded() {
				st.mu.Lock()
				st.lineLoop = false
				st.mu.Unlock()
				return
			}
			s.queueCloudFairLine()
		}
	}()
}
