package winguest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"
)

// QMP is a minimal client for QEMU's control socket.
type QMP struct {
	conn    net.Conn
	scanner *bufio.Scanner
}

// DialQMP connects to QEMU's control port and leaves capability negotiation done.
func DialQMP(ctx context.Context, port int) (*QMP, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	q := &QMP{conn: conn, scanner: bufio.NewScanner(conn)}
	q.scanner.Buffer(make([]byte, 4096), 1<<20)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if !q.scanner.Scan() {
		conn.Close()
		return nil, errors.New("QMP 没有回应")
	}
	var greeting map[string]json.RawMessage
	if json.Unmarshal(q.scanner.Bytes(), &greeting) != nil || greeting["QMP"] == nil {
		conn.Close()
		return nil, errors.New("QMP 回应无效")
	}
	if _, err := q.Execute("qmp_capabilities", nil); err != nil {
		conn.Close()
		return nil, err
	}
	return q, nil
}

func (q *QMP) Close() error { return q.conn.Close() }

// Execute runs one command and returns its result, skipping events.
func (q *QMP) Execute(command string, arguments any) (json.RawMessage, error) {
	req := map[string]any{"execute": command}
	if arguments != nil {
		req["arguments"] = arguments
	}
	data, _ := json.Marshal(req)
	_ = q.conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := q.conn.Write(append(data, '\n')); err != nil {
		return nil, err
	}
	for range 64 {
		if !q.scanner.Scan() {
			if err := q.scanner.Err(); err != nil {
				return nil, err
			}
			return nil, errors.New("QMP 连接已关闭")
		}
		var reply struct {
			Return json.RawMessage `json:"return"`
			Error  *struct {
				Class string `json:"class"`
				Desc  string `json:"desc"`
			} `json:"error"`
			Event string `json:"event"`
		}
		if err := json.Unmarshal(q.scanner.Bytes(), &reply); err != nil {
			return nil, err
		}
		if reply.Event != "" {
			continue
		}
		if reply.Error != nil {
			return nil, fmt.Errorf("QMP %s：%s", command, reply.Error.Desc)
		}
		return reply.Return, nil
	}
	return nil, errors.New("QMP 回应过多事件")
}

// PressKey taps one key, such as "ret".
func (q *QMP) PressKey(key string) error {
	_, err := q.Execute("send-key", map[string]any{"keys": []map[string]string{{"type": "qcode", "data": key}}})
	return err
}

// Powerdown asks the guest to shut down, like pressing the power button.
func (q *QMP) Powerdown() error {
	_, err := q.Execute("system_powerdown", nil)
	return err
}

// Screendump writes the screen to a PPM file on the host.
func (q *QMP) Screendump(path string) error {
	_, err := q.Execute("screendump", map[string]any{"filename": path})
	return err
}

// BootPromptWindow is how long Enter is tapped after the VM starts. It must
// end before Windows Setup's window appears: there Enter presses the focused
// Cancel button, and Setup stops at "Are you sure you want to quit?".
const BootPromptWindow = 20 * time.Second

// PressThroughBootPrompt keeps tapping Enter for a while after the VM starts:
// UEFI booting from Microsoft's ISO waits for "Press any key to boot from CD
// or DVD", and without a key the firmware skips the installer.
func PressThroughBootPrompt(ctx context.Context, port int, d time.Duration) error {
	deadline := time.Now().Add(d)
	var q *QMP
	var err error
	for time.Now().Before(deadline) {
		if q == nil {
			if q, err = DialQMP(ctx, port); err != nil {
				q = nil
			}
		}
		if q != nil {
			if err = q.PressKey("ret"); err != nil {
				q.Close()
				q = nil
			}
		}
		select {
		case <-ctx.Done():
			if q != nil {
				q.Close()
			}
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if q != nil {
		q.Close()
	}
	return err
}
