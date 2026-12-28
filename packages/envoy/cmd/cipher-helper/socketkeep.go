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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	lockSuffix          = ".lock"
	socketCheckInterval = 2 * time.Second
	socketRefusedBound  = 30 * time.Second
	socketKeptAgain     = "the socket this helper listens on was taken out of its directory while the helper ran; it listens at that path again, keeping its machine login and every session registered with it"
)

type unixServer interface {
	Serve(ctx context.Context, ln helper.UnixListener) error
}

type fileID struct {
	device, inode uint64
}

type liveHelperAt string

func (e liveHelperAt) Error() string {
	return "another agent-secrets-helper already answers at " + string(e) + "; stop it first"
}

type switchingListener struct {
	mu     sync.Mutex
	ln     *net.UnixListener
	closed bool
}

func (s *switchingListener) AcceptUnix() (*net.UnixConn, error) {
	for {
		s.mu.Lock()
		ln, closed := s.ln, s.closed
		s.mu.Unlock()
		if closed {
			return nil, net.ErrClosed
		}
		conn, err := ln.AcceptUnix()
		if err == nil {
			return conn, nil
		}
		s.mu.Lock()
		switched := !s.closed && s.ln != ln
		s.mu.Unlock()
		if !switched {
			return nil, err
		}
	}
}

func (s *switchingListener) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.ln.Close()
}

func (s *switchingListener) switchTo(next *net.UnixListener) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	retired := s.ln
	s.ln = next
	_ = retired.Close()
	return true
}

type socketKeeper struct {
	sock     string
	log      *slog.Logger
	interval time.Duration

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

func (k *socketKeeper) listen() (*net.UnixListener, error) {
	ln, made, err := k.bind()
	if err != nil {
		return nil, err
	}
	k.setOurs(made)
	return ln, nil
}

func (k *socketKeeper) serve(ctx context.Context, srv unixServer, ln *net.UnixListener) error {
	listening := &switchingListener{ln: ln}
	keeping, stopKeeping := context.WithCancel(ctx)
	defer stopKeeping()
	kept := make(chan struct{})
	go func() { defer close(kept); k.keep(keeping, listening) }()
	returned := make(chan struct{})
	defer close(returned)
	go func() {
		select {
		case <-ctx.Done():
			_ = listening.Close()
		case <-returned:
		}
	}()
	served := srv.Serve(ctx, listening)
	stopKeeping()
	<-kept
	_ = listening.Close()
	k.removeID(k.readOurs())
	return served
}

func (k *socketKeeper) keep(ctx context.Context, listening *switchingListener) {
	wait := k.interval
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		var answered liveHelperAt
		if errors.As(k.look(listening), &answered) {
			wait = min(2*wait, max(k.interval, socketRefusedBound))
		} else {
			wait = k.interval
		}
		timer.Reset(wait)
	}
}

func (k *socketKeeper) look(listening *switchingListener) error {
	if err := k.keepLock(); err != nil {
		k.refused(err)
		return err
	}
	at, err := statID(k.sock)
	switch {
	case err == nil && at == k.readOurs():
		k.refused(nil)
		return nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		err = redact.File(err)
		k.refused(err)
		return err
	}
	next, made, err := k.retake()
	if err != nil {
		k.refused(err)
		return err
	}
	k.refused(nil)
	k.setOurs(made)
	if !listening.switchTo(next) {
		_ = next.Close()
		return nil
	}
	k.log.Warn(socketKeptAgain, "socket", k.sock)
	return nil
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

func (k *socketKeeper) removeID(at fileID) {
	if at == (fileID{}) {
		return
	}
	if now, err := statID(k.sock); err == nil && now == at {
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
	return k.bind()
}

func (k *socketKeeper) bind() (*net.UnixListener, fileID, error) {
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: k.sock, Net: "unix"})
	if err != nil {
		return nil, fileID{}, redact.File(err)
	}
	ln.SetUnlinkOnClose(false)
	made, err := statID(k.sock)
	if err == nil {
		err = os.Chmod(k.sock, 0o600)
	}
	if err != nil {
		ln.Close()
		k.removeID(made)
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
