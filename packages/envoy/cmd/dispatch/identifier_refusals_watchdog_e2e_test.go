//go:build e2e

package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// identifierSilenceBound is how long the live run may print nothing before its watchdog ends it.
// The mem line alone prints every 30 s (identifierMemTicker), so only a run whose ticker or whose
// output is stuck reaches it.
const identifierSilenceBound = 10 * time.Minute

// identifierWatchdogWriteBound is how long the watchdog waits for standard error and standard
// output to take its dump and its failure line before it ends the process anyway: a blocked
// standard output is one of the hangs it names.
const identifierWatchdogWriteBound = time.Minute

func init() { watchTestOutput = watchIdentifierRunOutput }

// identifierRunWatchdog is the watchdog TestMain put in place (watchIdentifierRunOutput), which
// TestIdentifierRefusalsLive starts; nil where the run has no evidence directory for its dump.
var identifierRunWatchdog *identifierWatchdog

// identifierWatchdog ends a run that prints nothing for its bound: it writes every goroutine's stack
// to a file in dir, then to stderr, then fails the run by name on stdout, and calls exit.
type identifierWatchdog struct {
	bound      time.Duration
	writeBound time.Duration
	dir        string
	stdout     io.Writer
	stderr     io.Writer
	mark       func() *identifierCaseMark
	exit       func(code int)
	start      time.Time
	// heard is when forward last got a byte to its output, as time since start.
	heard atomic.Int64
	stop  chan struct{}
}

func newIdentifierWatchdog(bound time.Duration, dir string, stdout, stderr io.Writer) *identifierWatchdog {
	return &identifierWatchdog{
		bound:      bound,
		writeBound: identifierWatchdogWriteBound,
		dir:        dir,
		stdout:     stdout,
		stderr:     stderr,
		mark:       idRefCaseMark.Load,
		exit:       os.Exit,
		start:      time.Now(),
		stop:       make(chan struct{}),
	}
}

// watchIdentifierRunOutput puts one pipe in place of os.Stdout and os.Stderr, and of the log
// package's output where that is os.Stderr, whose reader forwards each byte to the real standard
// output (identifierWatchdog.forward). go test hands the test binary one pipe as both its outputs,
// so one pipe keeps every write whole and in the order it was made, as the testing package's own
// -v=json does; a reader for each output would let a line of one cut into a line of the other once
// go test's pipe is full.
//
// So the watchdog hears every byte the process's Go code writes: the testing package takes
// os.Stdout as its writer when m.Run starts the tests, after this; every other writer reads
// os.Stdout or os.Stderr as it writes, or hands it to a child that then writes to the pipe itself;
// and the log package, which took os.Stderr when it was initialized, writes to the pipe from here.
// Only the runtime's own reports, such as a crash's, go to file descriptor 2 unheard, and a crash
// ends the process with whatever the reader had not yet forwarded.
//
// It does so only where the run has an evidence directory, which the wrapper gives every run of the
// live test, to keep the dump. The func it returns puts the real outputs back and waits until the
// reader has forwarded every byte. The watchdog runs until then, so a process that still holds the
// pipe cannot keep the run waiting past the bound.
func watchIdentifierRunOutput() (drain func()) {
	dir := strings.TrimSpace(os.Getenv(idRefEvidenceDirEnv))
	if dir == "" {
		return func() {}
	}
	stdout, stderr := os.Stdout, os.Stderr
	w := newIdentifierWatchdog(identifierSilenceBound, dir, stdout, stderr)
	r, pw, err := os.Pipe()
	if err != nil {
		panic("make the pipe the identifier refusals watchdog reads the tests' output from: " + err.Error())
	}
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		w.forward(stdout, r)
		_ = r.Close()
	}()
	os.Stdout, os.Stderr = pw, pw
	logged := log.Writer() == io.Writer(stderr)
	if logged {
		log.SetOutput(pw)
	}
	identifierRunWatchdog = w
	return func() {
		os.Stdout, os.Stderr = stdout, stderr
		if logged {
			log.SetOutput(stderr)
		}
		_ = pw.Close()
		<-forwarded
		close(w.stop)
	}
}

// identifierArmWatchdog starts the watchdog TestMain put in place, so that from here on a run that
// prints nothing for identifierSilenceBound fails t by name and ends.
func identifierArmWatchdog(t *testing.T) {
	if w := identifierRunWatchdog; w != nil {
		go w.watch(t.Name())
	}
}

// forward copies src to dst until src ends, noting each write that reached dst as heard.
func (w *identifierWatchdog) forward(dst io.Writer, src io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr == nil {
				w.heard.Store(int64(time.Since(w.start)))
			}
		}
		if err != nil {
			return
		}
	}
}

// watch fails the run as name once no byte has reached either output for the bound, counted from
// the last one, or from the watchdog's start before the first, until stop is closed.
func (w *identifierWatchdog) watch(name string) {
	for {
		silence := time.Since(w.start) - time.Duration(w.heard.Load())
		if silence >= w.bound {
			w.fire(name, silence)
			return
		}
		wait := time.NewTimer(w.bound - silence)
		select {
		case <-w.stop:
			wait.Stop()
			return
		case <-wait.C:
		}
	}
}

// fire writes the dump to its file first, since the outputs may be the blocked pipe that silenced
// the run, and gives them writeBound before it calls exit.
func (w *identifierWatchdog) fire(name string, silence time.Duration) {
	var mark identifierCaseMark
	if m := w.mark(); m != nil {
		mark = *m
	}
	what := fmt.Sprintf("identifier refusals watchdog: no byte reached standard output or standard error for %s (bound %s); last case mark case=%s phase=%s",
		silence.Round(time.Millisecond), w.bound, mark.caseID, mark.phase)
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	path := filepath.Join(w.dir, fmt.Sprintf("goroutines-%d.txt", time.Now().Unix()))
	stored := "every goroutine's stack is in " + path
	err := os.MkdirAll(w.dir, 0o755)
	if err == nil {
		err = os.WriteFile(path, append([]byte(what+"\n"), stacks.Bytes()...), 0o644)
	}
	if err != nil {
		stored = fmt.Sprintf("every goroutine's stack is on standard error alone, since %v", err)
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = fmt.Fprintf(w.stderr, "%s; %s, and follows\n%s", what, stored, stacks.Bytes())
		_, _ = fmt.Fprintf(w.stdout, "--- FAIL: %s (%s; %s)\n", name, what, stored)
	}()
	wait := time.NewTimer(w.writeBound)
	select {
	case <-written:
	case <-wait.C:
	}
	wait.Stop()
	w.exit(1)
}

// identifierWatchdogParked is the goroutine the control parks on a channel and then looks for by
// name in the dump.
func identifierWatchdogParked(parked chan<- struct{}, release <-chan struct{}) {
	close(parked)
	<-release
}

// identifierBlockingWriter takes no write until release is closed, as a pipe nobody reads;
// entered is closed at its first write.
type identifierBlockingWriter struct {
	entered chan struct{}
	once    sync.Once
	release <-chan struct{}
}

func (b *identifierBlockingWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return len(p), nil
}

// A watchdog whose run falls silent writes every goroutine's stack, a goroutine parked on a channel
// among them, to a file in its directory, then to standard error, then fails the run by name on
// standard output and ends it, no sooner than its bound after the last byte.
func TestIdentifierWatchdogNamesASilentRun(t *testing.T) {
	t.Parallel()
	parked, release := make(chan struct{}), make(chan struct{})
	go identifierWatchdogParked(parked, release)
	t.Cleanup(func() { close(release) })
	<-parked

	const bound = 300 * time.Millisecond
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	w := newIdentifierWatchdog(bound, dir, &stdout, &stderr)
	mark := identifierCaseMark{caseID: "TestIdentifierRefusalsLive/refusal-build/r02-delete-example/lone-cr", phase: "partition-settle"}
	w.mark = func() *identifierCaseMark { return &mark }
	exited := make(chan int, 1)
	w.exit = func(code int) { exited <- code }
	src, feed := io.Pipe()
	t.Cleanup(func() { _ = feed.Close() })
	go w.forward(io.Discard, src)

	lastByte := time.Now()
	if _, err := io.WriteString(feed, "=== RUN   TestSilentRun\n"); err != nil {
		t.Fatal(err)
	}
	go w.watch("TestSilentRun")
	select {
	case code := <-exited:
		if code != 1 {
			t.Fatalf("the watchdog ended the run with status %d, want 1", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the watchdog did not end a run silent for 30 s, past its bound of %s", bound)
	}
	if silent := time.Since(lastByte); silent < bound {
		t.Fatalf("the watchdog ended the run %s after its last byte, before its bound of %s", silent, bound)
	}

	dumps, err := filepath.Glob(filepath.Join(dir, "goroutines-*.txt"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("dumps in the watchdog's directory: %q (%v), want one goroutines-<unix>.txt", dumps, err)
	}
	dump, err := os.ReadFile(dumps[0])
	if err != nil {
		t.Fatal(err)
	}
	head, stacks, _ := strings.Cut(string(dump), "\n")
	for _, want := range []string{
		"identifier refusals watchdog: no byte reached standard output or standard error for ",
		"(bound 300ms)",
		"last case mark case=" + mark.caseID + " phase=" + mark.phase,
	} {
		if !strings.Contains(head, want) {
			t.Errorf("the dump's first line %q does not hold %q", head, want)
		}
	}
	// A test binary names this package's functions by its import path, not as main.
	const parkedFrame = "cmd/dispatch.identifierWatchdogParked("
	if !strings.Contains(stacks, parkedFrame) {
		t.Errorf("the dump holds no stack of the goroutine parked in %s:\n%s", parkedFrame, stacks)
	}
	if want := head + "; every goroutine's stack is in " + dumps[0] + ", and follows\n"; !strings.HasPrefix(stderr.String(), want) || !strings.Contains(stderr.String(), parkedFrame) {
		t.Errorf("standard error starts %q, want the dump's first line naming its file, %q, then every goroutine's stack, %s among them",
			stderr.String()[:min(stderr.Len(), len(want))], want, parkedFrame)
	}
	if want := "--- FAIL: TestSilentRun (" + head + "; every goroutine's stack is in " + dumps[0] + ")\n"; stdout.String() != want {
		t.Errorf("standard output = %q, want the one failure line %q", stdout.String(), want)
	}
}

// A watchdog whose run prints well within its bound, over three bounds, does not fire, and its
// reader forwards every byte as it was written.
func TestIdentifierWatchdogHearsARunThatKeepsPrinting(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	dir := t.TempDir()
	w := newIdentifierWatchdog(bound, dir, io.Discard, io.Discard)
	exited := make(chan int, 1)
	w.exit = func(code int) { exited <- code }
	src, feed := io.Pipe()
	var forwarded bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		w.forward(&forwarded, src)
	}()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		w.watch("TestBusyRun")
	}()

	var sent strings.Builder
	began := time.Now()
	for i, end := 0, began.Add(3*bound); time.Now().Before(end); i++ {
		line := fmt.Sprintf("mem: at=tick case=TestBusyRun n=%d\n", i)
		sent.WriteString(line)
		if _, err := io.WriteString(feed, line); err != nil {
			t.Fatal(err)
		}
		next := began.Add(time.Duration(i+1) * bound / 20)
		testwait.Until(t, fmt.Sprintf("line %d's moment, %s after the run began", i+1, next.Sub(began)), func() (time.Time, bool) {
			now := time.Now()
			return now, !now.Before(next)
		})
	}
	close(w.stop)
	<-watched
	_ = feed.Close()
	<-copied

	select {
	case code := <-exited:
		t.Fatalf("the watchdog ended with status %d a run that printed every %s, within its bound of %s", code, bound/20, bound)
	default:
	}
	if dumps, err := filepath.Glob(filepath.Join(dir, "goroutines-*.txt")); err != nil || len(dumps) != 0 {
		t.Fatalf("dumps in the watchdog's directory: %q (%v), want none", dumps, err)
	}
	if forwarded.String() != sent.String() {
		t.Fatalf("the reader forwarded %d bytes that are not the %d bytes written", forwarded.Len(), sent.Len())
	}
}

// A watchdog whose outputs take no write, as when nobody reads the pipe behind standard output, so
// its reader stalls too, still writes its dump file, showing the stalled reader, and ends the run
// once writeBound has passed.
func TestIdentifierWatchdogEndsARunWhoseOutputBlocks(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	blocked := &identifierBlockingWriter{entered: make(chan struct{}), release: release}

	const bound, writeBound = 300 * time.Millisecond, 200 * time.Millisecond
	dir := t.TempDir()
	w := newIdentifierWatchdog(bound, dir, blocked, blocked)
	w.writeBound = writeBound
	exited := make(chan int, 1)
	w.exit = func(code int) { exited <- code }
	src, feed := io.Pipe()
	t.Cleanup(func() { _ = feed.Close() })
	go w.forward(blocked, src)
	if _, err := io.WriteString(feed, "=== RUN   TestBlockedRun\n"); err != nil {
		t.Fatal(err)
	}
	<-blocked.entered

	go w.watch("TestBlockedRun")
	select {
	case code := <-exited:
		if code != 1 {
			t.Fatalf("the watchdog ended the run with status %d, want 1", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the watchdog did not end a run whose outputs block within 30 s, past its bound of %s and its write bound of %s", bound, writeBound)
	}

	dumps, err := filepath.Glob(filepath.Join(dir, "goroutines-*.txt"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("dumps in the watchdog's directory: %q (%v), want one goroutines-<unix>.txt", dumps, err)
	}
	dump, err := os.ReadFile(dumps[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range []string{"cmd/dispatch.(*identifierBlockingWriter).Write(", "cmd/dispatch.(*identifierWatchdog).forward("} {
		if !strings.Contains(string(dump), frame) {
			t.Errorf("the dump holds no frame %s of the reader stalled on its output:\n%s", frame, dump)
		}
	}
}
