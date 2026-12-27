package winguest

// The guest network is closed: QEMU runs user networking with restrict=on, so
// the guest reaches nothing but its own SSH port forward. Its only way out is
// an HTTP proxy at 127.0.0.1:EgressPort inside the guest, which is a reverse
// SSH forward to this process; every connection is carried through Cage's
// proxy (the Cloud Fair line) with SOCKS5. Without a Cage proxy every
// connection is refused, so the guest never falls back to the host network.

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// EgressPort is the guest-side proxy port that setup.ps1 configures.
const EgressPort = 7890

// Upstream returns Cage's SOCKS5 proxy, socks5://user:pass@127.0.0.1:port.
type Upstream func() (string, error)

// runEgress keeps the reverse forward up while the guest runs.
func (m *Manager) runEgress(ctx context.Context) {
	for ctx.Err() == nil {
		client, err := m.dial()
		if err == nil {
			var ln net.Listener
			if ln, err = client.Listen("tcp", "127.0.0.1:"+strconv.Itoa(EgressPort)); err == nil {
				go func() { <-ctx.Done(); client.Close() }()
				for {
					conn, err := ln.Accept()
					if err != nil {
						break
					}
					go serveEgress(conn, m.Upstream)
				}
			}
			client.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
}

// serveEgress answers one HTTP proxy connection from the guest.
func serveEgress(conn net.Conn, upstream Upstream) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	target := req.Host
	if req.Method != http.MethodConnect {
		if req.URL == nil || req.URL.Scheme != "http" {
			_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
			return
		}
		target = req.URL.Host
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "80")
	}
	if upstream == nil {
		_, _ = io.WriteString(conn, "HTTP/1.1 503 Service Unavailable\r\nConnection: close\r\n\r\nCage proxy is not set\r\n")
		return
	}
	proxyURL, err := upstream()
	var out net.Conn
	if err == nil {
		out, err = dialSOCKS5(proxyURL, target)
	}
	if err != nil {
		msg := "Cloud Fair 线路不可用：" + err.Error()
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\n\r\n%s", len(msg), msg)
		return
	}
	defer out.Close()
	_ = conn.SetDeadline(time.Time{})
	if req.Method == http.MethodConnect {
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			return
		}
	} else {
		req.RequestURI = ""
		req.Header.Del("Proxy-Connection")
		req.Header.Del("Proxy-Authorization")
		req.Close = true
		if err := req.Write(out); err != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(out, br); closeWrite(out); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, out); closeWrite(conn); done <- struct{}{} }()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// dialSOCKS5 connects to target through a SOCKS5 proxy with username and
// password authentication (RFC 1928, RFC 1929). The hostname is sent to the
// proxy unresolved, so DNS also goes through the line.
func dialSOCKS5(proxyURL, target string) (net.Conn, error) {
	u, err := url.Parse(proxyURL)
	if err != nil || u.Scheme != "socks5" || u.Host == "" {
		return nil, errors.New("代理地址无效")
	}
	host, portText, err := net.SplitHostPort(target)
	if err != nil || len(host) > 255 {
		return nil, errors.New("目标地址无效")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("目标端口无效")
	}
	conn, err := net.DialTimeout("tcp", u.Host, 10*time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	fail := func(err error) (net.Conn, error) { conn.Close(); return nil, err }
	user := u.User.Username()
	pass, _ := u.User.Password()
	method := byte(0x00)
	if user != "" {
		method = 0x02
	}
	if _, err := conn.Write([]byte{5, 1, method}); err != nil {
		return fail(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return fail(err)
	}
	if reply[0] != 5 || reply[1] != method {
		return fail(errors.New("代理不接受认证方式"))
	}
	if method == 0x02 {
		if len(user) > 255 || len(pass) > 255 {
			return fail(errors.New("代理凭据过长"))
		}
		msg := append([]byte{1, byte(len(user))}, user...)
		msg = append(append(msg, byte(len(pass))), pass...)
		if _, err := conn.Write(msg); err != nil {
			return fail(err)
		}
		if _, err := io.ReadFull(conn, reply); err != nil {
			return fail(err)
		}
		if reply[1] != 0 {
			return fail(errors.New("代理认证失败"))
		}
	}
	msg := []byte{5, 1, 0}
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		msg = append(append(msg, 1), ip.To4()...)
	} else if ip != nil {
		msg = append(append(msg, 4), ip.To16()...)
	} else {
		msg = append(append(msg, 3, byte(len(host))), host...)
	}
	msg = binary.BigEndian.AppendUint16(msg, uint16(port))
	if _, err := conn.Write(msg); err != nil {
		return fail(err)
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return fail(err)
	}
	if head[1] != 0 {
		return fail(fmt.Errorf("代理拒绝连接（%d）", head[1]))
	}
	var skip int
	switch head[3] {
	case 1:
		skip = 4
	case 4:
		skip = 16
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			return fail(err)
		}
		skip = int(l[0])
	default:
		return fail(errors.New("代理回复无效"))
	}
	if _, err := io.ReadFull(conn, make([]byte, skip+2)); err != nil {
		return fail(err)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
