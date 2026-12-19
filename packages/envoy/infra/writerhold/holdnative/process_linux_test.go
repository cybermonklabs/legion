package holdnative

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testRun(t *testing.T) *Run {
	t.Helper()
	run, err := NewRun(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := run.Stop(ctx, 100*time.Millisecond); err != nil {
			t.Errorf("stop owned children: %v", err)
		}
	})
	return run
}

// listenedMarker is the file a "listen-once" child leaves in its directory once it listens.
const listenedMarker = "listened"

// This child is a real TCP listener used only to exercise ownership and wait
// semantics. It implements no NATS, broker or authorization protocol.
func TestOwnedListenerChild(t *testing.T) {
	mode := os.Getenv("HOLDNATIVE_LISTENER_CHILD")
	if mode == "" {
		return
	}
	if mode == "listen-once" {
		// Only the first generation in its directory listens: each later one finds the marker
		// the first left there, says so and exits before it listens, as a server that refuses
		// its configuration does.
		marker, err := os.OpenFile(listenedMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "refusing to listen a second time")
			os.Exit(7)
		}
		_ = marker.Close()
	}
	term := make(chan os.Signal, 1)
	if mode == "ignore-term" {
		signal.Ignore(syscall.SIGTERM)
	} else {
		signal.Notify(term, syscall.SIGTERM)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(24)
	}
	fmt.Println(listener.Addr().(*net.TCPAddr).Port)
	<-term
	_ = listener.Close()
	os.Exit(23)
}

func listenerProcess(t *testing.T, run *Run, mode string) *Process {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := run.NewProcess(Command{Name: "listener", Path: executable, Dir: run.Dir(),
		Args: []string{"-test.run=^TestOwnedListenerChild$"}, Env: []string{"HOLDNATIVE_LISTENER_CHILD=" + mode}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func childPort(t *testing.T, ctx context.Context, id Identity) int {
	t.Helper()
	for {
		text, err := os.ReadFile(id.LogPath)
		if err == nil {
			if port, err := strconv.Atoi(strings.TrimSpace(string(text))); err == nil && port > 0 {
				return port
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child did not report its bound port: %v", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestOwnedProcessReapsAndRetainsGenerations(t *testing.T) {
	run := testRun(t)
	p := listenerProcess(t, run, "term-exit")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port := childPort(t, ctx, first)
	if err := p.WaitListening(ctx, port); err != nil {
		t.Fatal(err)
	}
	facts, err := p.Inspect(ctx)
	if err != nil || facts.Identity != first || facts.Digest == "" || len(facts.Environment) != 1 {
		t.Fatalf("live process facts: %+v, %v", facts.Identity, err)
	}
	// A successful connection alone is not readiness of this child: the parent
	// owns this other live listener, and the child's ownership check must fail.
	foreign, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreign.Close() }()
	short, stop := context.WithTimeout(ctx, 75*time.Millisecond)
	err = p.WaitListening(short, foreign.Addr().(*net.TCPAddr).Port)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a foreign listening port was not rejected at the bound: %v", err)
	}
	exit, err := p.Stop(ctx, time.Second)
	if err != nil || !exit.Seen || exit.Code != 23 || exit.Signal != 0 {
		t.Fatalf("observed old exit: %+v, %v", exit, err)
	}
	if _, err := p.Inspect(ctx); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("reaped process still reads live: %v", err)
	}
	second, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WaitListening(ctx, childPort(t, ctx, second)); err != nil {
		t.Fatal(err)
	}
	history := p.History()
	if second.Generation != first.Generation+1 || second.LogPath == first.LogPath ||
		(second.PID == first.PID && second.StartTicks == first.StartTicks) ||
		len(history) != 2 || !history[0].Reaped || history[0].Exit != exit || history[1].Reaped {
		t.Fatalf("generation history: %+v", history)
	}
	if _, err := os.Stat(first.LogPath); err != nil {
		t.Fatalf("old log was not retained: %v", err)
	}
}

func TestOwnedProcessRecordsAForcedExit(t *testing.T) {
	run := testRun(t)
	p := listenerProcess(t, run, "ignore-term")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WaitListening(ctx, childPort(t, ctx, id)); err != nil {
		t.Fatal(err)
	}
	exit, err := p.Stop(ctx, 25*time.Millisecond)
	if err != nil || !exit.Forced() || exit.Graceful() || exit.Signal != 9 || !p.History()[0].Reaped {
		t.Fatalf("forced wait status: %+v, %v", exit, err)
	}
}

// exitsBeforeListening starts p's next generation, which exits before it listens, and requires
// WaitListening to answer ErrNotRunning naming that generation and its actual wait status, and
// the generation's retained log to hold the child's own refusal.
func exitsBeforeListening(t *testing.T, ctx context.Context, p *Process, port int) Identity {
	t.Helper()
	id, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = p.WaitListening(ctx, port)
	if !errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), id.String()) ||
		!strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("a child that exited before it listened: %v", err)
	}
	text, err := os.ReadFile(id.LogPath)
	if err != nil || !strings.Contains(string(text), "refusing to listen a second time") {
		t.Fatalf("the failed generation's retained log: %q, %v", text, err)
	}
	return id
}

// A child that exits on its first start is not only "not running": WaitListening names the
// generation and the wait status its waiter reaped, and History and the log keep both. It fails
// when the wait answers ErrNotRunning alone, or the /proc reading of a child not yet reaped.
func TestAFirstStartThatExitsIsNamedWithItsWaitStatus(t *testing.T) {
	run := testRun(t)
	// An earlier listener's marker makes this child's first generation refuse to listen.
	if err := os.WriteFile(filepath.Join(run.Dir(), listenedMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := listenerProcess(t, run, "listen-once")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := exitsBeforeListening(t, ctx, p, 1)
	history := p.History()
	if len(history) != 1 || history[0].Identity != id || !history[0].Reaped ||
		!history[0].Exit.Seen || history[0].Exit.Code != 7 || history[0].Exit.Signal != 0 {
		t.Fatalf("generation history: %+v", history)
	}
}

// A restarted generation that exits before it listens is named the same way, in the order
// Host.Restart keeps: the old child stopped and reaped, its replacement started and awaited.
// History keeps the old generation's exit beside the new one's, each with its own log.
func TestARestartedGenerationThatExitsIsNamedWithItsWaitStatus(t *testing.T) {
	run := testRun(t)
	p := listenerProcess(t, run, "listen-once")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port := childPort(t, ctx, first)
	if err := p.WaitListening(ctx, port); err != nil {
		t.Fatal(err)
	}
	exit, err := p.Stop(ctx, time.Second)
	if err != nil || exit.Code != 23 {
		t.Fatalf("observed old exit: %+v, %v", exit, err)
	}
	second := exitsBeforeListening(t, ctx, p, port)
	history := p.History()
	if len(history) != 2 || second.Generation != first.Generation+1 || second.LogPath == first.LogPath ||
		history[0].Exit != exit || !history[1].Reaped || history[1].Exit.Code != 7 || history[1].Exit.Signal != 0 {
		t.Fatalf("generation history: %+v", history)
	}
}

func TestStoreInodeStaysPinnedAcrossDirectoryReplacement(t *testing.T) {
	run := testRun(t)
	path := filepath.Join(run.Dir(), "store")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	old, err := run.pinDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	current, err := run.pinDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(old, current) {
		t.Fatal("a recreated store reused the pinned physical identity")
	}
	if _, err := run.directory(t.TempDir()); err == nil {
		t.Fatal("accepted storage outside the owned run")
	}
}
