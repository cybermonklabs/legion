//go:build linux

package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
	"unsafe"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// gitWatchDrain bounds how long a watched git's standard error is read after git exits: a process
// git left behind holding it open would otherwise hold its caller.
const gitWatchDrain = 5 * time.Second

var watchedSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// runWatchedGit runs the git at path as this process's child, its standard error through a pipe
// this process copies to its own, and writes a receipt to the role's receipts input for each
// HTTP 429 GitHub answers it. It ends as git ends, by git's exit status or by git's signal, and
// forwards the signals that end a git. Where its standard error is not /dev/null or a file, or the
// watch cannot start, it runs git in its own place as an unwatched git runs.
func runWatchedGit(path string, args, env []string, stderr io.Writer) int {
	if !unread(os.Stderr) {
		return execWrapped("legion git", path, args, env, nil, stderr)
	}
	vars := clicmd.EnvironmentOf(env)
	sink, _ := ghContainerLog(vars)
	if sink == nil {
		return execWrapped("legion git", path, args, env, nil, stderr)
	}
	unwatched := func(err error) int {
		writeReceipt(sink, workspace.GitRefusalGap("unwatched", "watch git's standard error: "+err.Error(), vars["LEGION_ROLE"], vars["LEGION_ISSUE"]))
		_ = sink.Close()
		return execWrapped("legion git", path, args, env, nil, stderr)
	}
	read, write, err := os.Pipe()
	if err != nil {
		return unwatched(err)
	}
	cmd := exec.Command(path, args...)
	cmd.Env = withVariable(env, workspace.GitCredentialMarkVariable, "1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, write
	signals := make(chan os.Signal, len(watchedSignals))
	signal.Notify(signals, watchedSignals...)
	if err := cmd.Start(); err != nil {
		signal.Stop(signals)
		_ = read.Close()
		_ = write.Close()
		return unwatched(err)
	}
	_ = write.Close()
	go func() {
		for received := range signals {
			_ = cmd.Process.Signal(received)
		}
	}()
	reader := &workspace.GitRefusalReader{Argv: args, Role: vars["LEGION_ROLE"], Issue: vars["LEGION_ISSUE"],
		Write: func(line []byte) bool { return writeReceipt(sink, line) }}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		copyGitStderr(read, os.Stderr, reader)
	}()
	waitErr := cmd.Wait()
	signal.Stop(signals)
	close(signals)
	_ = read.SetReadDeadline(time.Now().Add(gitWatchDrain))
	<-copied
	_ = read.Close()
	reader.Finish()
	_ = sink.Close()
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	switch {
	case !ok:
		if waitErr != nil {
			return 1
		}
		return 0
	case status.Signaled():
		dieBy(status.Signal())
		return 128 + int(status.Signal())
	default:
		return status.ExitStatus()
	}
}

// copyGitStderr copies git's standard error to out, every byte but a credential helper's mark.
func copyGitStderr(from io.Reader, out io.Writer, reader *workspace.GitRefusalReader) {
	lines := bufio.NewReaderSize(from, 64<<10)
	for {
		line, err := lines.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			_, _ = out.Write(line)
			continue
		case len(line) > 0:
			text := line
			if text[len(text)-1] == '\n' {
				text = text[:len(text)-1]
			}
			if reader.Line(text) {
				_, _ = out.Write(line)
			}
		}
		if err != nil {
			return
		}
	}
}

// unread answers whether file, this process's standard error, is one no person or tool reads
// as git writes it: /dev/null or a regular file.
func unread(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}
	if info.Mode().IsRegular() {
		return true
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(info, null)
}

// writeReceipt writes line to the receipts input without waiting: a full input drops the line.
func writeReceipt(sink *os.File, line []byte) bool {
	conn, err := sink.SyscallConn()
	if err != nil {
		return false
	}
	var n int
	var writeErr error
	if err := conn.Control(func(fd uintptr) { n, writeErr = syscall.Write(int(fd), line) }); err != nil {
		return false
	}
	return writeErr == nil && n == len(line)
}

// dieBy ends this process by signal, as git ended: Go's runtime would turn some of these signals
// into an exit status of its own.
func dieBy(sig syscall.Signal) {
	signal.Reset(sig)
	var defaultAction [4]uint64
	_, _, _ = syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&defaultAction)), 0, 8, 0, 0)
	_ = syscall.Kill(syscall.Getpid(), sig)
	time.Sleep(time.Second)
}
