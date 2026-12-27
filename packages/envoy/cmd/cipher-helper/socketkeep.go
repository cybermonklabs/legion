//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

const (
	lockSuffix          = ".lock"
	socketCheckInterval = 2 * time.Second
)

type unixServer interface {
	Serve(ctx context.Context, ln *net.UnixListener) error
}

type fileID struct {
	device, inode uint64
}

type socketKeeper struct {
	sock     string
	log      *slog.Logger
	interval time.Duration
	made     chan *net.UnixListener

	mu      sync.Mutex
	lock    *os.File
	refusal string
}

func keepSocket(sock string, lock *os.File, log *slog.Logger) *socketKeeper {
	return &socketKeeper{
		sock:     sock,
		log:      log,
		interval: socketCheckInterval,
		made:     make(chan *net.UnixListener, 1),
		lock:     lock,
	}
}

func (k *socketKeeper) close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.lock != nil {
		k.lock.Close()
		k.lock = nil
	}
}

func (k *socketKeeper) serve(ctx context.Context, srv unixServer, ln *net.UnixListener) error {
	go k.keep(ctx, ln)
	for {
		err := srv.Serve(ctx, ln)
		if ctx.Err() != nil {
			return nil
		}
		select {
		case next := <-k.made:
			ln = next
		default:
			return err
		}
	}
}

func (k *socketKeeper) keep(ctx context.Context, ln *net.UnixListener) {
	ours, err := statID(k.sock)
	if err != nil {
		k.log.Warn("the helper cannot read the socket it listens on, so it cannot tell when that path stops naming it",
			"socket", k.sock, "error", redact.File(err))
		return
	}
	ticker := time.NewTicker(k.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		at, err := statID(k.sock)
		switch {
		case err == nil && at == ours:
			k.refused(nil)
			continue
		case err != nil && !errors.Is(err, os.ErrNotExist):
			k.refused(redact.File(err))
			continue
		}
		next, made, err := k.retake()
		if err != nil {
			k.refused(err)
			continue
		}
		k.refused(nil)
		select {
		case k.made <- next:
		case <-ctx.Done():
			next.Close()
			return
		}
		ln.SetUnlinkOnClose(false)
		_ = ln.Close()
		k.log.Warn("the socket this helper listens on was taken out of its directory while the helper ran; it listens at that path again, keeping its machine login and every session registered with it",
			"socket", k.sock)
		ln, ours = next, made
	}
}

func (k *socketKeeper) refused(err error) {
	line := ""
	if err != nil {
		line = err.Error()
	}
	k.mu.Lock()
	repeat := line == k.refusal
	k.refusal = line
	k.mu.Unlock()
	if line == "" || repeat {
		return
	}
	k.log.Error("the helper cannot listen at its socket again, so no session reaches it until it can",
		"socket", k.sock, "error", line)
}

func (k *socketKeeper) retake() (*net.UnixListener, fileID, error) {
	if err := os.MkdirAll(filepath.Dir(k.sock), 0o700); err != nil {
		return nil, fileID{}, redact.File(err)
	}
	if err := k.keepLock(); err != nil {
		return nil, fileID{}, err
	}
	if err := clearStaleSocket(k.sock); err != nil {
		return nil, fileID{}, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: k.sock, Net: "unix"})
	if err != nil {
		return nil, fileID{}, redact.File(err)
	}
	if err := os.Chmod(k.sock, 0o600); err != nil {
		ln.Close()
		return nil, fileID{}, redact.File(err)
	}
	made, err := statID(k.sock)
	if err != nil {
		ln.Close()
		return nil, fileID{}, redact.File(err)
	}
	return ln, made, nil
}

func (k *socketKeeper) keepLock() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	path := k.sock + lockSuffix
	if k.lock != nil {
		if info, err := k.lock.Stat(); err == nil {
			if at, err := statID(path); err == nil && at == idOf(info) {
				return nil
			}
		}
	}
	next, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return redact.File(err)
	}
	if err := syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		next.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("another agent-secrets-helper holds %s%s", k.sock, lockSuffix)
		}
		return fmt.Errorf("claiming %s%s: %w", k.sock, lockSuffix, err)
	}
	if k.lock != nil {
		k.lock.Close()
	}
	k.lock = next
	return nil
}

func statID(path string) (fileID, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileID{}, err
	}
	return idOf(info), nil
}

func idOf(info os.FileInfo) fileID {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}
	}
	return fileID{device: uint64(st.Dev), inode: uint64(st.Ino)}
}
