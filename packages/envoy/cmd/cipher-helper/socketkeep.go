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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

const (
	lockSuffix          = ".lock"
	socketCheckInterval = 2 * time.Second
	socketKeptAgain     = "the socket this helper listens on was taken out of its directory while the helper ran; it listens at that path again, keeping its machine login and every session registered with it"
)

type unixServer interface {
	Serve(ctx context.Context, ln *net.UnixListener) error
}

type fileID struct {
	device, inode uint64
}

type servedListener struct {
	ln      *net.UnixListener
	retired atomic.Bool
}

type socketKeeper struct {
	sock     string
	log      *slog.Logger
	interval time.Duration
	serving  atomic.Pointer[servedListener]

	mu      sync.Mutex
	lock    *os.File
	ours    fileID
	refusal string
}

func keepSocket(sock string, lock *os.File, log *slog.Logger) *socketKeeper {
	return &socketKeeper{sock: sock, log: log, interval: socketCheckInterval, lock: lock}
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
	ours, err := statID(k.sock)
	if err != nil {
		return redact.File(err)
	}
	k.setOurs(ours)
	ln.SetUnlinkOnClose(false)

	serving, stopServing := context.WithCancel(ctx)
	failed := make(chan error, 1)
	start := func(l *net.UnixListener) {
		held := &servedListener{ln: l}
		k.serving.Store(held)
		go func() {
			err := srv.Serve(serving, l)
			if err == nil || held.retired.Load() || serving.Err() != nil {
				return
			}
			select {
			case failed <- err:
			default:
			}
		}()
	}
	start(ln)
	kept := make(chan struct{})
	go func() { defer close(kept); k.keep(serving, start) }()

	var served error
	select {
	case <-ctx.Done():
	case served = <-failed:
	}
	stopServing()
	<-kept
	k.removeOurs()
	return served
}

func (k *socketKeeper) keep(ctx context.Context, start func(*net.UnixListener)) {
	ticker := time.NewTicker(k.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := k.keepLock(); err != nil {
			k.refused(err)
			continue
		}
		at, err := statID(k.sock)
		switch {
		case err == nil && at == k.readOurs():
			k.refused(nil)
			continue
		case err != nil && !errors.Is(err, os.ErrNotExist):
			k.refused(redact.File(err))
			continue
		}
		k.retire()
		next, made, err := k.retake()
		if err != nil {
			k.refused(err)
			continue
		}
		k.refused(nil)
		next.SetUnlinkOnClose(false)
		k.setOurs(made)
		start(next)
		k.log.Warn(socketKeptAgain, "socket", k.sock)
	}
}

func (k *socketKeeper) retire() {
	if held := k.serving.Load(); held != nil {
		held.retired.Store(true)
		_ = held.ln.Close()
	}
}

func (k *socketKeeper) setOurs(at fileID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ours = at
}

func (k *socketKeeper) readOurs() fileID {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.ours
}

func (k *socketKeeper) removeOurs() {
	if at, err := statID(k.sock); err == nil && at == k.readOurs() {
		_ = os.Remove(k.sock)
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
	if err := clearStaleSocket(k.sock); err != nil {
		return nil, fileID{}, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: k.sock, Net: "unix"})
	if err != nil {
		return nil, fileID{}, redact.File(err)
	}
	if err := os.Chmod(k.sock, 0o600); err != nil {
		ln.SetUnlinkOnClose(false)
		ln.Close()
		return nil, fileID{}, redact.File(err)
	}
	made, err := statID(k.sock)
	if err != nil {
		ln.SetUnlinkOnClose(false)
		ln.Close()
		return nil, fileID{}, redact.File(err)
	}
	return ln, made, nil
}

func (k *socketKeeper) keepLock() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.lock == nil {
		return errors.New("this helper no longer holds the lock beside its socket")
	}
	path := k.sock + lockSuffix
	held, err := k.lock.Stat()
	if err != nil {
		return redact.File(err)
	}
	if at, err := statID(path); err == nil && at == idOf(held) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return redact.File(err)
	}
	next, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return redact.File(err)
	}
	if err := syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		taken, statErr := next.Stat()
		next.Close()
		if statErr == nil && idOf(taken) == idOf(held) {
			return nil
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("another agent-secrets-helper holds %s%s", k.sock, lockSuffix)
		}
		return fmt.Errorf("claiming %s%s: %w", k.sock, lockSuffix, err)
	}
	k.lock.Close()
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
