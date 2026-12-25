package leakguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type aPush struct {
	t   *testing.T
	req PushRequest
}

func (p aPush) through(guard *Guard) error {
	return guard.Push(bound(p.t), p.req)
}

func aPushOf(t *testing.T, files map[string]string) aPush {
	t.Helper()
	dir := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(dir, fixturegit.InitWorkTree("", "main")...)
	noAutoMaintenance(fixture, "git", dir)
	head := commitFiles(t, fixture, dir, files, "a commit of the test's files")
	return aPush{t: t, req: PushRequest{
		Dir:     dir,
		Remote:  "origin",
		URL:     destinationAt(t, fixture, dir),
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
	}}
}

func gitFirst(t *testing.T, script string) *Guard {
	t.Helper()
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public,
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func holdUntilEnd(t *testing.T) string {
	t.Helper()
	held := filepath.Join(t.TempDir(), "held")
	if err := os.WriteFile(held, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(held) })
	return "while [ -e " + shQuote(held) + " ] && kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null; do sleep 0.1; done"
}

func awaitFile(path string) string {
	return "while [ ! -e " + shQuote(path) + " ]; do kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null || exit 1; sleep 0.1; done"
}

type waits struct {
	listing error
	saw     bool
}

func (w *waits) record(argv []string, err error) {
	if slices.Contains(argv, "--raw") {
		w.listing, w.saw = err, true
	}
}

func TestTheReadEndsAtOnceAfterAnErrorOfWait(t *testing.T) {
	t.Parallel()
	const exitDelay = 7 * time.Second
	failed := exec.Command("sh", "-c", "exit 3").Run()
	var exitErr *exec.ExitError
	if !errors.As(failed, &exitErr) {
		t.Fatalf("the failing command answered %v, want an *exec.ExitError", failed)
	}
	for _, tc := range []struct {
		name    string
		waitErr error
		want    time.Duration
	}{
		{name: "git exited 0", waitErr: nil, want: exitDelay},
		{name: "exec's wait for the standard error ran out", waitErr: exec.ErrWaitDelay, want: 0},
		{name: "git failed", waitErr: exitErr, want: 0},
	} {
		if got := readEndDelay(tc.waitErr, exitDelay); got != tc.want {
			t.Errorf("%s: the read ends %s after Wait, want %s", tc.name, got, tc.want)
		}
	}
}

func TestAReadEndsAtThePipesEndOnceTheChildExits(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	var read []byte
	status, err := guard.readOutput(ctx, child{argv: []string{"sh", "-c", "printf 'a line\\n'"}}, func(r io.Reader) error {
		var err error
		read, err = io.ReadAll(r)
		return err
	})
	if err != nil || status != 0 || string(read) != "a line\n" {
		t.Fatalf("the read answered status %d, %v, and %q, want 0, no error and the child's line", status, err, read)
	}
}

func TestAReadAfterTheChildExitedTakesWhatThePipeHeldAndNoMore(t *testing.T) {
	t.Parallel()
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer in.Close()
	if _, err := in.Write(bytes.Repeat([]byte("A"), 1000)); err != nil {
		t.Fatal(err)
	}
	reader := &pipeReader{ctx: context.Background(), file: out}
	reader.exited.Store(true)
	first := make([]byte, 100)
	n, err := reader.Read(first)
	if err != nil {
		t.Fatalf("the first read: %v", err)
	}
	if _, err := in.Write(bytes.Repeat([]byte("B"), 1000)); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("the rest of the read: %v", err)
	}
	got := string(append(first[:n], rest...))
	if got != strings.Repeat("A", 1000) {
		t.Fatalf("read %d bytes (%d of them B), want the 1000 of A alone", len(got), strings.Count(got, "B"))
	}
}

func TestAReadEndsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer in.Close()
	ctx, cancel := context.WithCancel(context.Background())
	reader, stop := newPipeReader(ctx, out)
	defer stop()
	read := make(chan error, 1)
	go func() {
		_, err := reader.Read(make([]byte, 16))
		read <- err
	}()
	cancel()
	if err := testwait.Receive(t, "the read to end when its context ended (the pipe's read deadline)", read); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the read answered %v, want os.ErrDeadlineExceeded", err)
	}
}

func TestReadOutputEndsAtOnceAfterAFailedChildThoughAProcessHoldsItsOutput(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	argv := []string{"sh", "-c", "(" + holdUntilEnd(t) + ") 2>/dev/null &\nprintf 'a line\\n'\nexit 3"}
	var read []byte
	var status int
	var err error
	answered(t, "the read whose output a process that outlived the child holds", func() {
		status, err = guard.readOutput(context.Background(), child{argv: argv}, func(r io.Reader) error {
			var err error
			read, err = io.ReadAll(r)
			return err
		})
	})
	if err != nil || status != 3 || string(read) != "a line\n" {
		t.Fatalf("the read answered status %d, %v, and %q, want 3, no error and the child's line", status, err, read)
	}
}

func TestReadOutputEndsWhenItsContextEndsAfterTheChildExited(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	argv := []string{"sh", "-c", "(" + holdUntilEnd(t) + ") 2>/dev/null &\necho $$"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reap := max(min(time.Minute, testwait.Remaining(t)-5*time.Second), 2*time.Second)
	var err error
	answered(t, "the read whose child has exited and whose context then ended", func() {
		_, err = guard.readOutput(ctx, child{argv: argv}, func(r io.Reader) error {
			line, err := bufio.NewReader(r).ReadString('\n')
			if err != nil {
				return fmt.Errorf("the child's process id: %w", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				return fmt.Errorf("the child's process id %q: %w", line, err)
			}
			if !testwait.Holds(reap, testwait.Poll, func() bool { return syscall.Kill(pid, 0) != nil }) {
				return fmt.Errorf("the child, process %d, was not reaped within %s", pid, reap)
			}
			cancel()
			_, err = io.ReadAll(r)
			return err
		})
	})
	var stop *stoppedError
	if !errors.As(err, &stop) {
		t.Fatalf("readOutput answered %v, want the stop of its context's end", err)
	}
}

func TestAReadThatFindsFewerBytesThanItCountedFails(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the write end closed: %t", closed), func(t *testing.T) {
			out, in, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			defer in.Close()
			if _, err := in.Write(bytes.Repeat([]byte("A"), 1000)); err != nil {
				t.Fatal(err)
			}
			if closed {
				_ = in.Close()
			}
			reader := &pipeReader{ctx: context.Background(), file: out}
			reader.exited.Store(true)
			if _, err := reader.Read(make([]byte, 100)); err != nil {
				t.Fatalf("the first read: %v", err)
			}
			if n, err := io.ReadFull(out, make([]byte, 500)); err != nil {
				t.Fatalf("the test's own read of %d bytes: %v", n, err)
			}
			if _, err := io.ReadAll(reader); !errors.Is(err, errShortPipe) {
				t.Fatalf("the read of the rest answered %v, want errShortPipe", err)
			}
		})
	}
}

func destinationAt(t *testing.T, fixture fixturegit.Runner, repo string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "destination.git")
	fixture.Run(repo, fixturegit.InitBare(bare, "main")...)
	noAutoMaintenance(fixture, "git", bare)
	return bare
}
