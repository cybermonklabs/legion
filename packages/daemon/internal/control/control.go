// Package control serves identity-checked local daemon controls.
package control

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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const SocketName = "legiond.sock"

const downgradeTimeout = 2 * time.Minute

const (
	prepareDowngradePath = "/v1/prepare-downgrade"
	cancelDowngradePath  = "/v1/cancel-downgrade"
	stopForDowngradePath = "/v1/stop-for-downgrade"
)

var ErrNotAnswering = errors.New("control endpoint does not answer")

type Identity struct {
	Project      string `json:"project"`
	PID          int    `json:"pid"`
	ProcessStart string `json:"processStart"`
	StateDir     string `json:"stateDir"`
	Revision     string `json:"revision"`
}

type MismatchError struct{ Want, Got Identity }

func (e *MismatchError) Error() string {
	return fmt.Sprintf("control identity mismatch: want %+v, got %+v", e.Want, e.Got)
}

type Server struct {
	server    *http.Server
	listener  *net.UnixListener
	done      chan struct{}
	downgrade atomic.Pointer[reportDowngrade]
}

type reportDowngrade struct {
	prepare func(context.Context) error
	cancel  func(context.Context) error
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		uid, peerErr = socketPeerUID(int(fd))
	}); err != nil {
		return 0, err
	}
	return uid, peerErr
}

func acceptPeer(conn *net.UnixConn, want uint32) error {
	uid, err := peerUID(conn)
	if err != nil {
		return err
	}
	if uid != want {
		return fmt.Errorf("peer uid %d does not match %d", uid, want)
	}
	return nil
}

type checkedListener struct {
	*net.UnixListener
	uid uint32
}

func (l checkedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := acceptPeer(conn, l.uid); err == nil {
			return conn, nil
		}
		_ = conn.Close()
	}
}

func Listen(stateDir string, id Identity, stop func()) (*Server, error) {
	return listenWithUID(stateDir, id, stop, uint32(os.Geteuid()))
}

func listenWithUID(stateDir string, id Identity, stop func(), uid uint32) (*Server, error) {
	path := filepath.Join(stateDir, SocketName)
	limit := 107
	if runtime.GOOS == "darwin" {
		limit = 103
	}
	if len(path) > limit {
		return nil, fmt.Errorf("control socket path %s exceeds %d bytes", path, limit)
	}
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control path %s is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect control socket %s: %w", path, err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on control socket %s: %w", path, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	s := &Server{listener: listener, done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/identity", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(id) })
	sameIdentity := func(w http.ResponseWriter, r *http.Request) bool {
		var want Identity
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&want); err != nil {
			http.Error(w, "invalid identity", http.StatusBadRequest)
			return false
		}
		if want != id {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(id)
			return false
		}
		return true
	}
	stopDaemon := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusAccepted)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go stop()
	}
	mux.HandleFunc("POST /v1/stop", func(w http.ResponseWriter, r *http.Request) {
		if sameIdentity(w, r) {
			stopDaemon(w)
		}
	})
	var downgradeMu sync.Mutex
	var stoppingForDowngrade bool
	downgradeControl := func(w http.ResponseWriter, r *http.Request) {
		if !sameIdentity(w, r) {
			return
		}
		if !downgradeMu.TryLock() {
			http.Error(w, "another report downgrade operation is running", http.StatusServiceUnavailable)
			return
		}
		defer downgradeMu.Unlock()
		if stoppingForDowngrade {
			http.Error(w, "the daemon is already stopping for downgrade", http.StatusServiceUnavailable)
			return
		}
		operations := s.downgrade.Load()
		if operations == nil {
			http.Error(w, "the report downgrade control is not ready", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), downgradeTimeout)
		defer cancel()
		run := operations.prepare
		if r.URL.Path == cancelDowngradePath {
			run = operations.cancel
		}
		if err := run(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == stopForDowngradePath {
			stoppingForDowngrade = true
			stopDaemon(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	for _, path := range []string{prepareDowngradePath, cancelDowngradePath, stopForDowngradePath} {
		mux.HandleFunc("POST "+path, downgradeControl)
	}
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		defer close(s.done)
		_ = s.server.Serve(checkedListener{UnixListener: listener, uid: uid})
	}()
	return s, nil
}

// SetReportDowngrade exposes the running workflow's downgrade controls on the local socket.
func (s *Server) SetReportDowngrade(prepare, cancel func(context.Context) error) {
	if prepare == nil || cancel == nil {
		s.downgrade.Store(nil)
		return
	}
	s.downgrade.Store(&reportDowngrade{prepare: prepare, cancel: cancel})
}

func (s *Server) Close() error {
	err := s.listener.Close()
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	serverErr := s.server.Close()
	if errors.Is(serverErr, net.ErrClosed) {
		serverErr = nil
	}
	<-s.done
	return errors.Join(err, serverErr)
}

func client(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}, Timeout: 5 * time.Second}
}

func Ask(ctx context.Context, socket string) (Identity, error) {
	var id Identity
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/v1/identity", nil)
	if err != nil {
		return id, err
	}
	resp, err := client(socket).Do(req)
	if err != nil {
		return id, fmt.Errorf("%w: %v", ErrNotAnswering, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return id, fmt.Errorf("%w: HTTP %d", ErrNotAnswering, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&id); err != nil {
		return id, fmt.Errorf("%w: %v", ErrNotAnswering, err)
	}
	return id, nil
}

func Stop(ctx context.Context, socket string, want Identity) error {
	return post(ctx, socket, want, "/v1/stop", http.StatusAccepted, 5*time.Second)
}

// PrepareDowngrade waits for the registered daemon to finish verifying report retirement.
func PrepareDowngrade(ctx context.Context, socket string, want Identity) error {
	return post(ctx, socket, want, prepareDowngradePath, http.StatusNoContent, downgradeTimeout+5*time.Second)
}

// CancelDowngrade reopens report binding admission on the registered daemon.
func CancelDowngrade(ctx context.Context, socket string, want Identity) error {
	return post(ctx, socket, want, cancelDowngradePath, http.StatusNoContent, downgradeTimeout+5*time.Second)
}

// StopForDowngrade starts shutdown while the verified admission closure is still held.
func StopForDowngrade(ctx context.Context, socket string, want Identity) error {
	return post(ctx, socket, want, stopForDowngradePath, http.StatusAccepted, downgradeTimeout+5*time.Second)
}

func post(ctx context.Context, socket string, want Identity, path string, success int, timeout time.Duration) error {
	got, err := Ask(ctx, socket)
	if err != nil {
		return err
	}
	if got != want {
		return &MismatchError{Want: want, Got: got}
	}
	body, err := json.Marshal(want)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	h := client(socket)
	h.Timeout = timeout
	resp, err := h.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotAnswering, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusConflict {
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			return fmt.Errorf("%w: %v", ErrNotAnswering, err)
		}
		return &MismatchError{Want: want, Got: got}
	}
	if resp.StatusCode != success {
		if path != "/v1/stop" {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return fmt.Errorf("report downgrade refused (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return fmt.Errorf("%w: HTTP %d", ErrNotAnswering, resp.StatusCode)
	}
	return nil
}
