//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type answeringServer struct{}

func (answeringServer) Serve(ctx context.Context, ln *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer conn.Close()
			_, _ = io.WriteString(conn, "served\n")
		}()
	}
}

type keeperRig struct {
	sock   string
	keeper *socketKeeper
	served chan error
	logs   *logtest.Buffer
}

func startKeeper(t *testing.T, ctx context.Context, interval time.Duration) *keeperRig {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "run", "helper.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := claimSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	logs := &logtest.Buffer{}
	r := &keeperRig{
		sock:   sock,
		keeper: keepSocket(sock, lock, slog.New(slog.NewTextHandler(logs, nil))),
		served: make(chan error, 1),
		logs:   logs,
	}
	r.keeper.interval = interval
	t.Cleanup(r.keeper.close)
	go func() { r.served <- r.keeper.serve(ctx, answeringServer{}, ln) }()
	return r
}

func (r *keeperRig) answers() bool {
	conn, err := net.DialTimeout("unix", r.sock, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	read, err := io.ReadAll(conn)
	return err == nil && strings.TrimSpace(string(read)) == "served"
}

func TestTheHelperListensAgainAtAPathSweptOutFromUnderIt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, 10*time.Millisecond)

	if !r.answers() {
		t.Fatal("the helper does not answer before the sweep, so this test can prove nothing")
	}
	if err := os.RemoveAll(filepath.Dir(r.sock)); err != nil {
		t.Fatal(err)
	}
	if r.answers() {
		t.Fatal("the helper answers at a path that was just removed, so this probe cannot tell a sweep from a working helper")
	}

	testwait.Eventually(t, "the helper to answer at its socket again", r.answers)
	logtest.AwaitLogged(t, r.logs, "the helper to say it listens at that path again", socketKeptAgain)

	if err := os.RemoveAll(filepath.Dir(r.sock)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the helper to answer after a second sweep, which it can only do if it follows its new socket", r.answers)

	if err := os.Remove(r.sock + lockSuffix); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the helper to make the lock beside its socket again", func() bool {
		held, err := heldByAnother(r.sock + lockSuffix)
		return err == nil && held
	})
	info, err := os.Lstat(r.sock)
	if err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0o600 {
		t.Fatalf("the socket it listens on again: %v %v; want a socket, mode 0600", info, err)
	}
	if held, err := heldByAnother(r.sock + lockSuffix); err != nil || !held {
		t.Fatalf("the lock beside that socket is held: %t %v; want it held, so a second helper is still refused", held, err)
	}

	stop()
	if err := testwait.Receive(t, "the kept serve to return once its context ended", r.served); err != nil {
		t.Fatalf("serve returned %v; want nil once its context ended", err)
	}
	if _, err := os.Lstat(r.sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket after a requested stop: %v; want it gone, as a helper that never lost its socket leaves none", err)
	}
}

func TestTheHelperLeavesALiveHelperAtItsPathAloneAndTakesNoSocketOfItsOnStopping(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, time.Hour)

	other := relistenAt(t, r.sock)
	defer other.Close()

	ln, _, err := r.keeper.retake()
	if err == nil {
		ln.Close()
		t.Fatal("the keeper took a path another live helper answers at; want it to leave that helper alone")
	}
	if !strings.Contains(err.Error(), r.sock) {
		t.Fatalf("the keeper's refusal is %v; want it to name %s", err, r.sock)
	}

	stop()
	if err := testwait.Receive(t, "the kept serve to return once its context ended", r.served); err != nil {
		t.Fatalf("serve returned %v; want nil once its context ended", err)
	}
	conn, err := net.DialTimeout("unix", r.sock, time.Second)
	if err != nil {
		t.Fatalf("the other helper's socket after this helper stopped: %v; want it untouched", err)
	}
	conn.Close()
}

func TestTheHelperTakesBackAPathHoldingASocketNobodyAnswersAt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, time.Hour)

	dead := relistenAt(t, r.sock)
	dead.SetUnlinkOnClose(false)
	dead.Close()

	ln, _, err := r.keeper.retake()
	if err != nil {
		t.Fatalf("the keeper left a socket nobody answers at in place: %v", err)
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	if addr := ln.Addr().String(); addr != r.sock {
		t.Fatalf("the keeper listens at %s; want %s, the path it kept", addr, r.sock)
	}
}

func relistenAt(t *testing.T, sock string) *net.UnixListener {
	t.Helper()
	if err := os.RemoveAll(filepath.Dir(sock)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func heldByAnother(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}
