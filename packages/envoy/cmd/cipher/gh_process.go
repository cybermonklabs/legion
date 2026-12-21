// packages/envoy/cmd/cipher/gh_process.go
//
// How agent-secrets gh (gh.go) runs the real gh: exec'd in its place at a terminal, otherwise as a
// child it hands each forwarded signal to, ends with on Linux, and runs once more after a refused
// airlock connection, answering gh's own status.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/sjawhar/envoy/internal/procgroup"
)

// ghPathOf is realGh as exec runs it: a name with no "/" is looked up on PATH, as exec.Command does.
func ghPathOf(realGh string) (string, error) {
	if strings.Contains(realGh, "/") {
		return realGh, nil
	}
	return exec.LookPath(realGh)
}

// execGh runs the real gh in this process with words and env, as syscall.Exec does, and answers an
// exit code only where it could not (ghCannotRun).
func execGh(realGh string, words, env []string, stderr io.Writer) int {
	path, err := ghPathOf(realGh)
	if err == nil {
		err = syscall.Exec(path, append([]string{realGh}, words...), env)
	}
	return ghCannotRun(stderr, err)
}

// ghCannotRun says the real gh could not be started, and is the exit code for it: 127 where it is
// not there, else 126, as a shell answers.
func ghCannotRun(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "agent-secrets gh: run the real gh: %v\n", err)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		return exitNotFound
	}
	return exitCannotRun
}

// atTerminal reports whether w is a file that is a terminal.
func atTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// runGh runs the real gh with words and env. Where stdout or stderr is a terminal it execs gh, which
// leaves no parent process. Otherwise it stays gh's parent (runGhChild), so that a read cipher
// refused before gh wrote anything can run once more.
func runGh(realGh string, words, env []string, stdout, stderr io.Writer) int {
	if atTerminal(stdout) || atTerminal(stderr) {
		return execGh(realGh, words, env, stderr)
	}
	path, err := ghPathOf(realGh)
	if err != nil {
		return ghCannotRun(stderr, err)
	}
	return runGhChild(path, realGh, words, env, ghReadOnly(words), stdout, stderr)
}

// runGhChild runs gh as a child for its whole life, handing it each signal of ghForwardedSignals
// this process gets, and answers gh's status (ghStatus). Where retry is set and gh failed, wrote
// nothing to stdout, and its stderr shows cipher refused or reset its connection (proxyconnect),
// it runs gh once more, after ghRetryPause, under the same invocation. A signal in that pause ends
// the call with the status a shell gives for it (signalExitCode).
func runGhChild(path, realGh string, words, env []string, retry bool, stdout, stderr io.Writer) int {
	signals := make(chan os.Signal, len(ghForwardedSignals))
	signal.Notify(signals, ghForwardedSignals...)
	defer signal.Stop(signals)
	// A write to a stdout or stderr its reader has closed answers an error rather than ending
	// this process; gh's own next write there ends gh, whose status this process answers.
	pipes := make(chan os.Signal, 1)
	signal.Notify(pipes, syscall.SIGPIPE)
	defer signal.Stop(pipes)
	for {
		out, errs := &ghStdout{w: stdout}, &ghStderr{w: stderr}
		state, interrupted, err := runGhOnce(path, realGh, words, env, signals, out, errs)
		if err != nil {
			return ghCannotRun(stderr, err)
		}
		if interrupted || !retry || state.Success() || out.wrote || !errs.refused() {
			return ghStatus(state)
		}
		retry = false
		fmt.Fprintln(stderr, "agent-secrets gh: cipher's airlock refused gh's connection before gh wrote anything, so this read runs once more")
		select {
		case sig := <-signals:
			return signalExitCode(sig)
		case <-time.After(ghRetryPause):
		}
	}
}

// runGhOnce owns the output pipes so Wait reaps gh without waiting for its output. After gh exits,
// the pipe reads have an idle deadline for a child that kept the pipes open. Writes to the caller
// have no deadline, so a slow reader still gets the output. A signal after gh exits interrupts
// the drain. On Linux gh gets the parent-death signal (procgroup.EndWithParent), so it holds no
// placeholder after the step is killed outright. The kernel sends the signal when the thread
// that started gh ends, not when the process ends. This function stays on one OS thread from
// before gh starts until it is reaped, as runChild does: Go ends a locked thread only when its
// goroutine returns locked.
func runGhOnce(path, realGh string, words, env []string, signals <-chan os.Signal, out, errs io.Writer) (*os.ProcessState, bool, error) {
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, false, fmt.Errorf("open gh stdout pipe: %w", err)
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		_ = outRead.Close()
		_ = outWrite.Close()
		return nil, false, fmt.Errorf("open gh stderr pipe: %w", err)
	}
	cmd := exec.Command(path, words...)
	cmd.Args[0] = realGh
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, outWrite, errWrite
	procgroup.EndWithParent(cmd)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = cmd.Start()
	_ = outWrite.Close()
	_ = errWrite.Close()
	if err != nil {
		_ = outRead.Close()
		_ = errRead.Close()
		return nil, false, err
	}

	stdout, stderr := ghOutputReader{pipe: outRead}, ghOutputReader{pipe: errRead}
	var copied sync.WaitGroup
	copied.Go(func() { stdout.copyTo(out) })
	copied.Go(func() { stderr.copyTo(errs) })
	interrupted := false
	done := make(chan struct{})
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for {
			select {
			case sig := <-signals:
				if errors.Is(cmd.Process.Signal(sig), os.ErrProcessDone) {
					interrupted = true
					stdout.setDrainDeadline(true)
					stderr.setDrainDeadline(true)
				}
			case <-done:
				return
			}
		}
	}()
	_ = cmd.Wait()
	stdout.setDrainDeadline(false)
	stderr.setDrainDeadline(false)
	copied.Wait()
	close(done)
	<-forwarded
	return cmd.ProcessState, interrupted, nil
}

type ghOutputReader struct {
	pipe        *os.File
	mu          sync.Mutex
	draining    bool
	interrupted bool
}

func (r *ghOutputReader) setDrainDeadline(interrupt bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.interrupted {
		return
	}
	r.draining, r.interrupted = true, interrupt
	deadline := time.Now()
	if !interrupt {
		deadline = deadline.Add(childWaitDelay)
	}
	_ = r.pipe.SetReadDeadline(deadline)
}

func (r *ghOutputReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	// A copy can spend longer than the idle limit writing to its caller. Renew the deadline
	// for its next read, but do not let the reader undo a signal that interrupted the drain.
	if r.draining && !r.interrupted {
		_ = r.pipe.SetReadDeadline(time.Now().Add(childWaitDelay))
	}
	r.mu.Unlock()
	return r.pipe.Read(p)
}

func (r *ghOutputReader) copyTo(w io.Writer) {
	// Close the read end even if the destination stopped accepting output. A gh still writing
	// to this pipe then gets SIGPIPE instead of waiting for a copy that ended.
	defer r.pipe.Close()
	_, _ = io.Copy(w, r)
}

// ghStatus is the status the real gh ended with, as a shell reports it: its exit code, or 128+n
// where signal n ended it. agent-secrets gh exits with it, whatever it is: the error page says so,
// and cipher-refgen's checkExitCodes reads ghStatus's returns as gh's, not as codes of this CLI.
func ghStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// ghStdout is gh's stdout, written through to w, noting whether gh wrote anything.
type ghStdout struct {
	w     io.Writer
	wrote bool
}

func (o *ghStdout) Write(p []byte) (int, error) {
	o.wrote = o.wrote || len(p) > 0
	return o.w.Write(p)
}

// ghStderr is gh's stderr, written through to w, keeping its last ghStderrKept bytes to read a
// refused connection in.
type ghStderr struct {
	w    io.Writer
	tail []byte
}

func (e *ghStderr) Write(p []byte) (int, error) {
	e.tail = append(e.tail, p...)
	if over := len(e.tail) - ghStderrKept; over > 0 {
		e.tail = e.tail[over:]
	}
	return e.w.Write(p)
}

// refused reports whether gh's stderr says the proxy refused or reset its connection: Go's
// `proxyconnect` error, with the connection refused or reset.
func (e *ghStderr) refused() bool {
	return bytes.Contains(e.tail, []byte("proxyconnect")) &&
		(bytes.Contains(e.tail, []byte("connection refused")) || bytes.Contains(e.tail, []byte("connection reset")))
}
