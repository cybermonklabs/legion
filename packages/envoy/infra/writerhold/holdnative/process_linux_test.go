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

// This child is a real TCP listener used only to exercise ownership and wait
// semantics. It implements no NATS, broker or authorization protocol.
func TestOwnedListenerChild(t *testing.T) {
	mode := os.Getenv("HOLDNATIVE_LISTENER_CHILD")
	if mode == "" {
		return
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
