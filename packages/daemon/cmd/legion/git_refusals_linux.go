package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// watchGitRefusals starts, in a role's pod, the git-refusals beside the git this command runs,
// and returns git's environment with GIT_TRACE2_EVENT naming its socket. git then still runs in
// this process's place, with the caller's own descriptors. Elsewhere, and where the caller traces
// git itself, it returns env unchanged. Where it cannot start one, it logs a gap.
func watchGitRefusals(env []string) []string {
	if _, set := envLookup(env, workspace.GitTraceVariable); set {
		return env
	}
	call := &ghCallRecord{env: clicmd.EnvironmentOf(env)}
	sink := call.logSink()
	if sink == nil {
		return env
	}
	defer sink.Close()
	target, err := startGitRefusals(env, sink)
	if err != nil {
		call.writeLine(workspace.GitWatchGap(err.Error()))
		return env
	}
	return withVariable(env, workspace.GitTraceVariable, target)
}

func startGitRefusals(env []string, sink *os.File) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	listener, dir, target, err := workspace.ListenGitTrace("", "/tmp")
	if err != nil {
		return "", err
	}
	events, err := listener.File()
	_ = listener.Close()
	if err != nil {
		workspace.RemoveGitTrace(dir)
		return "", err
	}
	defer events.Close()
	pidfd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		workspace.RemoveGitTrace(dir)
		return "", fmt.Errorf("pidfd_open: %w", err)
	}
	git := os.NewFile(uintptr(pidfd), "git")
	defer git.Close()
	helper := exec.Command(self, "git-refusals", dir)
	helper.Env, helper.ExtraFiles = env, []*os.File{events, sink, git}
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := helper.Start(); err != nil {
		workspace.RemoveGitTrace(dir)
		return "", err
	}
	_ = helper.Process.Release()
	return target, nil
}

// runGitRefusals reads the trace2 events of the git that started it, on descriptor 3, until that
// git, whose pidfd is descriptor 5, has exited, and writes a receipt to the worker shim's log on
// descriptor 4 for each HTTP 429 GitHub answered it.
func runGitRefusals(_ context.Context, args []string, _, stderr io.Writer) int {
	if len(args) == 1 && helpRequested(args[0]) {
		fmt.Fprintln(stderr, gitRefusalsUsage)
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, gitRefusalsUsage)
		return 2
	}
	file := os.NewFile(3, "trace2")
	accepting, err := net.FileListener(file)
	_ = file.Close()
	if err != nil {
		fmt.Fprintf(stderr, "legion git-refusals: descriptor 3 is not the trace2 socket legion git starts it with: %v\n", err)
		return 2
	}
	listener, ok := accepting.(*net.UnixListener)
	if !ok || listener.Addr().String() != workspace.GitTraceSocket(args[0]) {
		_ = accepting.Close()
		fmt.Fprintf(stderr, "legion git-refusals: descriptor 3 is not the socket %s\n", workspace.GitTraceSocket(args[0]))
		return 2
	}
	call := &ghCallRecord{env: clicmd.ProcessEnvironment()}
	sink := os.NewFile(4, "log")
	call.sinkOnce.Do(func() { call.sink = sink })
	defer sink.Close()
	defer workspace.RemoveGitTrace(args[0])
	git := os.NewFile(5, "git")
	defer git.Close()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		exited := []unix.PollFd{{Fd: int32(git.Fd()), Events: unix.POLLIN}}
		for {
			if _, err := unix.Poll(exited, -1); err != unix.EINTR {
				return
			}
		}
	}()
	owners := call.env["LEGION_GH_OWNERS_DIR"]
	watch := &workspace.GitRefusalWatch{
		Role: ghLineValue(call.env["LEGION_ROLE"]), Issue: ghLineValue(call.env["LEGION_ISSUE"]),
		Installation: func(owner, repository string) string {
			if owners == "" {
				return ""
			}
			dir, err := ghroute.DirFor(owners, strings.ToLower(owner), ghconfig.RepositoryName(repository))
			if err != nil {
				return ""
			}
			_, installation := ghconfig.DirInstallation(dir)
			return installation
		},
		Write: func(line []byte) {
			if !call.tryQuotaLine(line) {
				call.quotaUnwritten.Add(1)
			}
		},
	}
	watch.Serve(listener, ended)
	call.reportQuotaGap()
	return 0
}
