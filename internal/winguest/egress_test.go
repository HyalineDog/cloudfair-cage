package winguest

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSOCKS5 accepts user cage / pass secret and records the targets.
func fakeSOCKS5(t *testing.T, targets chan<- string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				b := make([]byte, 3)
				io.ReadFull(c, b)
				c.Write([]byte{5, 2})
				h := make([]byte, 2)
				io.ReadFull(c, h)
				user := make([]byte, h[1])
				io.ReadFull(c, user)
				l := make([]byte, 1)
				io.ReadFull(c, l)
				pass := make([]byte, l[0])
				io.ReadFull(c, pass)
				if string(user) != "cage" || string(pass) != "secret" {
					c.Write([]byte{1, 1})
					return
				}
				c.Write([]byte{1, 0})
				req := make([]byte, 4)
				io.ReadFull(c, req)
				var host string
				switch req[3] {
				case 3:
					io.ReadFull(c, l)
					name := make([]byte, l[0])
					io.ReadFull(c, name)
					host = string(name)
				case 1:
					ip := make([]byte, 4)
					io.ReadFull(c, ip)
					host = net.IP(ip).String()
				}
				pb := make([]byte, 2)
				io.ReadFull(c, pb)
				target := net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(pb)))
				targets <- target
				out, err := net.Dial("tcp", target)
				if err != nil {
					c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer out.Close()
				c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
				go io.Copy(out, c)
				io.Copy(c, out)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func egressPair(upstream Upstream) net.Conn {
	a, b := net.Pipe()
	go serveEgress(b, upstream)
	return a
}

func TestEgressThroughSOCKS5(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello "+r.URL.Path) }))
	defer web.Close()
	targets := make(chan string, 4)
	proxy := fakeSOCKS5(t, targets)
	up := func() (string, error) { return "socks5://cage:secret@" + proxy, nil }
	host := strings.TrimPrefix(web.URL, "http://")

	// Plain HTTP with an absolute URL.
	c := egressPair(up)
	fmt.Fprintf(c, "GET %s/plain HTTP/1.1\r\nHost: %s\r\nProxy-Connection: keep-alive\r\n\r\n", web.URL, host)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	c.Close()
	if string(body) != "hello /plain" || <-targets != host {
		t.Fatalf("plain: %q", body)
	}

	// CONNECT tunnel.
	c = egressPair(up)
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)
	br := bufio.NewReader(c)
	res, err = http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("connect: %v %v", res, err)
	}
	fmt.Fprintf(c, "GET /tunnel HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host)
	res, err = http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	c.Close()
	if string(body) != "hello /tunnel" || <-targets != host {
		t.Fatalf("tunnel: %q", body)
	}

	// No line: refused, never dialed directly.
	c = egressPair(func() (string, error) { return "", errors.New("请先登录") })
	fmt.Fprintf(c, "GET %s/x HTTP/1.1\r\nHost: %s\r\n\r\n", web.URL, host)
	res, err = http.ReadResponse(bufio.NewReader(c), nil)
	c.Close()
	if err != nil || res.StatusCode != http.StatusBadGateway {
		t.Fatalf("no line: %v %v", res, err)
	}

	// Wrong proxy password.
	c = egressPair(func() (string, error) { return "socks5://cage:nope@" + proxy, nil })
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)
	res, err = http.ReadResponse(bufio.NewReader(c), nil)
	c.Close()
	if err != nil || res.StatusCode != http.StatusBadGateway {
		t.Fatalf("bad auth: %v %v", res, err)
	}
}

func TestShareHandlerServesChosenFolder(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{Dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(shareHandler(m))
	defer srv.Close()
	if res, _ := http.Get(srv.URL + "/a.txt"); res.StatusCode != http.StatusNotFound {
		t.Fatalf("no share: %d", res.StatusCode)
	}
	if err := m.SetShare(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(srv.URL + "/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if string(body) != "hi" {
		t.Fatalf("got %q", body)
	}
	req, _ := http.NewRequest("PUT", srv.URL+"/b.txt", strings.NewReader("new"))
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode >= 300 {
		t.Fatalf("put: %v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(b) != "new" {
		t.Fatalf("written %q", b)
	}
	if err := m.SetShare(context.Background(), filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing folder accepted")
	}
}
