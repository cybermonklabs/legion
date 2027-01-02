package dispatchlauncher

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/launcherwire"
)

type startLauncher struct {
	Socket
	mu       sync.Mutex
	requests []string
}

func startListen(t *testing.T, answer func(string) string) *startLauncher {
	t.Helper()
	dir, err := os.MkdirTemp("", "launcher-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(dir, "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &startLauncher{Socket: Socket{Path: path}}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Error(err)
				}
				return
			}
			func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
					launcher.mu.Lock()
					launcher.requests = append(launcher.requests, line)
					launcher.mu.Unlock()
					if reply := answer(line); reply != "" {
						if _, err := io.WriteString(conn, reply); err != nil {
							t.Error(err)
						}
						if !strings.HasSuffix(reply, "\n") {
							return
						}
					} else {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-stopped
	})
	return launcher
}

func startAgent(t *testing.T, savedDir, session string) *startLauncher {
	t.Helper()
	return startListen(t, func(line string) string {
		var request launcherwire.AgentRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			return ""
		}
		return startJSON(t, launcherwire.AgentIdentity{
			ID: request.ID, Issue: "ACME-1", Role: "implementer", Session: session, Saved: savedDir,
		}) + "\n"
	})
}

func (l *startLauncher) startRequests() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.requests...)
}

func (l *startLauncher) startAssertAgent(t *testing.T, count int) {
	t.Helper()
	requests := l.startRequests()
	if len(requests) != count {
		t.Errorf("launcher received %d requests, want %d: %q", len(requests), count, requests)
	}
	ids := make(map[string]bool)
	for _, line := range requests {
		var request launcherwire.AgentRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil || request.ID == "" {
			t.Errorf("launcher got %q, want a version 1 agent request with an id: %v", line, err)
		}
		if ids[request.ID] {
			t.Errorf("launcher request id %q reused", request.ID)
		}
		ids[request.ID] = true
	}
}

func startJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

func startError(t *testing.T, err error, code string, class int) *Error {
	t.Helper()
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != code || problem.ExitCode() != class || problem.Detail == "" {
		t.Errorf("error = %#v, want %s with exit class %d and detail", err, code, class)
		return &Error{}
	}
	return problem
}
