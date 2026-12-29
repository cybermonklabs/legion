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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type callGate struct {
	held    chan struct{}
	reached chan struct{}
	taken   sync.Once
	opened  sync.Once
}

func newCallGate() *callGate {
	return &callGate{held: make(chan struct{}), reached: make(chan struct{})}
}

func (g *callGate) take() {
	g.taken.Do(func() { close(g.reached) })
	<-g.held
}

func (g *callGate) open() {
	g.opened.Do(func() { close(g.held) })
}

type answeringServer struct {
	gate     *callGate
	entered  atomic.Int64
	awaiting atomic.Bool
	calls    sync.WaitGroup
}

func (s *answeringServer) Serve(ctx context.Context, ln helper.UnixListener) error {
	s.entered.Add(1)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			s.awaiting.Store(true)
			s.calls.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.calls.Add(1)
		go s.answer(conn)
	}
}

func (s *answeringServer) answer(conn *net.UnixConn) {
	defer s.calls.Done()
	defer conn.Close()
	if s.gate != nil {
		s.gate.take()
	}
	_, _ = io.WriteString(conn, "served\n")
}

type keeperRig struct {
	sock   string
	keeper *socketKeeper
	served chan error
	logs   *logtest.Buffer
}

func startKeeper(t *testing.T, ctx context.Context, interval time.Duration) *keeperRig {
	t.Helper()
	return startKeeperWith(t, ctx, interval, func(*slog.Logger) unixServer { return &answeringServer{} })
}

func startKeeperWith(t *testing.T, ctx context.Context, interval time.Duration, build func(*slog.Logger) unixServer) *keeperRig {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "run", "helper.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := claimSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logtest.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	keeper := keepSocket(sock, lock, log)
	keeper.interval = interval
	t.Cleanup(keeper.close)
	ln, err := keeper.listen()
	if err != nil {
		t.Fatal(err)
	}
	srv := build(log)
	r := &keeperRig{sock: sock, keeper: keeper, served: make(chan error, 1), logs: logs}
	go func() { r.served <- keeper.serve(ctx, srv, ln) }()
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

func (r *keeperRig) sweep(t *testing.T) {
	t.Helper()
	r.swept(t, func() { os.Remove(r.sock) })
}

func (r *keeperRig) sweptDirectory(t *testing.T) {
	t.Helper()
	r.swept(t, func() { sweepDir(t, filepath.Dir(r.sock)) })
}

func (r *keeperRig) swept(t *testing.T, take func()) {
	t.Helper()
	was, err := statID(r.sock)
	if err != nil {
		t.Fatal(err)
	}
	take()
	testwait.Eventually(t, "the helper to bind its socket again after a sweep", func() bool {
		at, err := statID(r.sock)
		return err == nil && at != was && at == r.keeper.readOurs()
	})
}

func sweepDir(t *testing.T, dir string) {
	t.Helper()
	testwait.Eventually(t, "the directory the helper's socket sits in to be taken away", func() bool {
		return os.RemoveAll(dir) == nil
	})
}

func TestTheHelperListensAgainAtAPathSweptOutFromUnderIt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, 10*time.Millisecond)

	if !r.answers() {
		t.Fatal("the helper does not answer before the sweep, so this test can prove nothing")
	}
	sweepDir(t, filepath.Dir(r.sock))
	if r.answers() {
		t.Fatal("the helper answers at a path that was just removed, so this probe cannot tell a sweep from a working helper")
	}

	testwait.Eventually(t, "the helper to answer at its socket again", r.answers)
	logtest.AwaitLogged(t, r.logs, "the helper to say it listens at that path again", socketKeptAgain)

	sweepDir(t, filepath.Dir(r.sock))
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
	r := startKeeper(t, ctx, 10*time.Millisecond)

	was, err := statID(r.sock)
	if err != nil {
		t.Fatal(err)
	}
	relistenAt(t, r.sock)
	at, err := statID(r.sock)
	if err != nil || at == was {
		t.Fatalf("the path names %v (%v) once the other helper has taken it; want a socket of its own, as this test can otherwise prove nothing", at, err)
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

func TestTheHelperSaysItCannotTakeThePathAnotherLiveHelperAnswersAt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, 10*time.Millisecond)

	if !r.answers() {
		t.Fatal("the helper does not answer before another takes its path, so this test can prove nothing")
	}
	relistenAt(t, r.sock)
	logtest.AwaitLogged(t, r.logs, "the keeper to say it cannot take a path another live helper answers at", r.sock, "already answers")

	conn, err := net.DialTimeout("unix", r.sock, time.Second)
	if err != nil {
		t.Fatalf("the other helper stopped answering while the keeper read its path: %v", err)
	}
	conn.Close()
}

func TestTheHelperAsksLessOftenEachTimeALiveHelperRefusesItThePath(t *testing.T) {
	const interval = 10 * time.Millisecond
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, interval)

	if !r.answers() {
		t.Fatal("the helper does not answer before another takes its path, so this test can prove nothing")
	}
	dials := answeringStranger(t, r.sock)

	first := testwait.Receive(t, "the keeper's first call on the other helper's socket", dials)
	last := first
	const asks = 4
	for range asks {
		last = testwait.Receive(t, "the keeper's next call on the other helper's socket", dials)
	}
	least := (2 + 4 + 8 + 16) * interval / 2
	if spent := last.Sub(first); spent < least {
		t.Fatalf("the keeper called the other helper %d more times in %s; want at least %s, the keeper waiting longer after each refusal rather than every %s",
			asks, spent, least, interval)
	}
}

func TestTheHelperTakesBackAPathHoldingASocketNobodyAnswersAt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r := startKeeper(t, ctx, 10*time.Millisecond)

	if !r.answers() {
		t.Fatal("the helper does not answer before a dead socket takes its path, so this test can prove nothing")
	}
	dead := relistenAt(t, r.sock)
	dead.Close()
	if r.answers() {
		t.Fatal("the path answers while it holds a socket nobody listens on, so this probe cannot tell a retake from a dead socket")
	}

	testwait.Eventually(t, "the helper to take back a path holding a socket nobody answers at", r.answers)
	info, err := os.Lstat(r.sock)
	if err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0o600 {
		t.Fatalf("the socket it took back: %v %v; want a socket, mode 0600", info, err)
	}
}

func TestTheHelperTakesItsPathBackWithoutServingASecondTime(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	gate := newCallGate()
	srv := &answeringServer{gate: gate}
	r := startKeeperWith(t, ctx, time.Millisecond, func(*slog.Logger) unixServer { return srv })

	held, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	testwait.Receive(t, "the helper to take the call this test holds open", gate.reached)
	running := runtime.NumGoroutine()

	const retakes = 20
	for range retakes {
		r.sweep(t)
	}

	if entered := srv.entered.Load(); entered != 1 {
		t.Fatalf("%d retakes put the helper's server through %d Serve runs; want 1: the runs of one server share the count of the calls it owes answers, and a second run panics that count",
			retakes, entered)
	}
	testwait.Eventually(t, "the goroutines of the listeners the retakes replaced to end", func() bool {
		return runtime.NumGoroutine() <= running+3
	})

	gate.open()
	_ = held.SetReadDeadline(time.Now().Add(testwait.UntilGiveUp(t)))
	read, err := io.ReadAll(held)
	if err != nil || strings.TrimSpace(string(read)) != "served" {
		t.Fatalf("the call held open across %d retakes read %q (%v); want \"served\", the answer the helper owed it", retakes, read, err)
	}
}

func TestAStopWaitsForTheCallTheHelperStillOwesAnAnswer(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	gate := newCallGate()
	srv := &answeringServer{gate: gate}
	r := startKeeperWith(t, ctx, time.Hour, func(*slog.Logger) unixServer { return srv })

	held, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	testwait.Receive(t, "the helper to take the call this test holds open", gate.reached)

	stop()
	testwait.Eventually(t, "the helper to reach the wait for the call it still owes an answer", func() bool {
		select {
		case served := <-r.served:
			t.Fatalf("the kept serve returned %v while the helper still owed a call its answer; a helper that exits then cuts the call off", served)
		default:
		}
		return srv.awaiting.Load()
	})

	gate.open()
	if err := testwait.Receive(t, "the kept serve to return once the call it owed was answered", r.served); err != nil {
		t.Fatalf("serve returned %v; want nil once its context ended", err)
	}
	_ = held.SetReadDeadline(time.Now().Add(testwait.UntilGiveUp(t)))
	read, err := io.ReadAll(held)
	if err != nil || strings.TrimSpace(string(read)) != "served" {
		t.Fatalf("the call held across the stop read %q (%v); want \"served\", the answer the helper owed it", read, err)
	}
}

func TestTheHelperAnswersThroughRetakesThatEndCallsInFlight(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	srv := &helper.Server{PeerOf: helper.PeerOf, ExchangeBound: time.Minute}
	r := startKeeperWith(t, ctx, time.Millisecond, func(log *slog.Logger) unixServer {
		srv.Log = log
		return srv
	})

	held, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	const retakes = 60
	for range retakes {
		r.sweptDirectory(t)
		next, err := net.Dial("unix", r.sock)
		if err != nil {
			t.Fatalf("the socket the helper bound again does not take a call: %v", err)
		}
		var races sync.WaitGroup
		races.Add(2)
		go func() { defer races.Done(); held.Close() }()
		go func() { defer races.Done(); next.Close() }()
		races.Wait()
		if held, err = net.Dial("unix", r.sock); err != nil {
			t.Fatalf("the socket the helper bound again does not take a call: %v", err)
		}
	}
	held.Close()

	answer, err := helper.Call(r.sock, helper.Request{Op: "version"}, testwait.UntilGiveUp(t))
	if err != nil || !answer.OK {
		t.Fatalf("the helper answers %+v (%v) after %d retakes; want it answering at the path it kept", answer, err, retakes)
	}
	if logged := r.logs.Lines("the helper is stopping"); logged != "" {
		t.Fatalf("the helper said it was stopping while it kept serving:\n%s", logged)
	}

	stop()
	if err := testwait.Receive(t, "the kept serve to return once its context ended", r.served); err != nil {
		t.Fatalf("serve returned %v; want nil once its context ended", err)
	}
}

func relistenAt(t *testing.T, sock string) *net.UnixListener {
	t.Helper()
	aside := filepath.Join(filepath.Dir(sock), "s.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: aside, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.Rename(aside, sock); err != nil {
		t.Fatal(err)
	}
	return ln
}

func answeringStranger(t *testing.T, sock string) chan time.Time {
	t.Helper()
	ln := relistenAt(t, sock)
	dials := make(chan time.Time, 1024)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case dials <- time.Now():
			default:
			}
			conn.Close()
		}
	}()
	return dials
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
