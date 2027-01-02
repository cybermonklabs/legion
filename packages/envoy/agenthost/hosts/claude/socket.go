package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

const leaveTimeout = time.Second

var errSocketInUse = errors.New("another claude-envoy server already serves this session")

type place struct {
	path     string
	listener net.Listener
	server   *http.Server
}

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory of its own, so the socket has no private home", path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to uid %d, not to this user (uid %d)", path, stat.Uid, os.Getuid())
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("%s is mode %o, which lets another user into this session's socket; chmod 700 it", path, mode)
	}
	return nil
}

func isInUse(path, wanted string) bool {
	client := &http.Client{
		Timeout: leaveTimeout,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		}},
	}
	method, route, body := http.MethodGet, mod.RouteHealth, []byte(nil)
	if wanted != "" {
		method, route = http.MethodPost, mod.RouteLeave
		body, _ = json.Marshal(mod.LeaveBody{SessionID: wanted})
	}
	request, err := http.NewRequest(method, mod.URLBase+route, bytes.NewReader(body))
	if err != nil {
		return false
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return !reachedNothing(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return true
}

func reachedNothing(err error) bool {
	for _, code := range []syscall.Errno{syscall.ECONNREFUSED, syscall.ENOENT, syscall.EHOSTUNREACH, syscall.ENETUNREACH} {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

func bind(path, wanted string, handler func(path string) http.Handler) (*place, error) {
	if err := privateDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		if isInUse(path, wanted) {
			return nil, fmt.Errorf("%w at %s", errSocketInUse, path)
		}
		_ = os.Remove(path)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	server := &http.Server{Handler: handler(path), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return &place{path: path, listener: listener, server: server}, nil
}

func (p *place) end(grace time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := p.server.Shutdown(ctx); err != nil {
		_ = p.server.Close()
	}
}
