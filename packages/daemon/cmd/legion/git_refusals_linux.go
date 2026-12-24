package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const gitTraceSocket = "trace2"

// gitTraceDrain is how long git-refusals reads after its git exits, for the events git's last
// processes sent before they ended.
const gitTraceDrain = 200 * time.Millisecond

// watchGitRefusals starts, in a role's pod, the git-refusals beside the git this command runs,
// and returns git's environment with GIT_TRACE2_EVENT naming its socket. git then still runs in
// this process's place, with the caller's own descriptors. Elsewhere, and where the caller traces
// git itself, it returns env unchanged.
func watchGitRefusals(env []string) []string {
	if _, set := envLookup(env, "GIT_TRACE2_EVENT"); set {
		return env
	}
	call := &ghCallRecord{env: clicmd.EnvironmentOf(env)}
	sink := call.logSink()
	if sink == nil {
		return env
	}
	defer sink.Close()
	self, err := os.Executable()
	if err != nil {
		return env
	}
	for _, under := range []string{"", "/tmp"} {
		dir, err := os.MkdirTemp(under, "legion-git-")
		if err != nil {
			continue
		}
		socket := filepath.Join(dir, gitTraceSocket)
		if startGitRefusals(self, dir, socket, env, sink) {
			return withVariable(env, "GIT_TRACE2_EVENT", "af_unix:dgram:"+socket)
		}
		_ = os.Remove(socket)
		_ = os.Remove(dir)
	}
	return env
}

func startGitRefusals(self, dir, socket string, env []string, sink *os.File) bool {
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return false
	}
	events, err := conn.File()
	_ = conn.Close()
	if err != nil {
		return false
	}
	defer events.Close()
	pidfd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return false
	}
	git := os.NewFile(uintptr(pidfd), "git")
	defer git.Close()
	helper := exec.Command(self, "git-refusals", dir)
	helper.Env, helper.ExtraFiles = env, []*os.File{events, sink, git}
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if helper.Start() != nil {
		return false
	}
	_ = helper.Process.Release()
	return true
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
	socket := filepath.Join(args[0], gitTraceSocket)
	file := os.NewFile(3, "trace2")
	packets, err := net.FilePacketConn(file)
	_ = file.Close()
	if err != nil {
		fmt.Fprintf(stderr, "legion git-refusals: descriptor 3 is not the trace2 socket legion git starts it with: %v\n", err)
		return 2
	}
	conn, ok := packets.(*net.UnixConn)
	if !ok || conn.LocalAddr().String() != socket {
		_ = packets.Close()
		fmt.Fprintf(stderr, "legion git-refusals: descriptor 3 is not the socket %s\n", socket)
		return 2
	}
	call := &ghCallRecord{env: clicmd.ProcessEnvironment()}
	sink := os.NewFile(4, "log")
	call.sinkOnce.Do(func() { call.sink = sink })
	defer sink.Close()
	defer func() {
		_ = conn.Close()
		_ = os.Remove(socket)
		_ = os.Remove(args[0])
	}()
	git := os.NewFile(5, "git")
	defer git.Close()
	go func() {
		ended := []unix.PollFd{{Fd: int32(git.Fd()), Events: unix.POLLIN}}
		for {
			if _, err := unix.Poll(ended, -1); err != unix.EINTR {
				break
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(gitTraceDrain))
	}()
	events := &gitTraceEvents{call: call, owners: call.env["LEGION_GH_OWNERS_DIR"], remotes: map[string]string{}}
	buffer := make([]byte, 1<<16)
	for {
		n, err := conn.Read(buffer)
		if err != nil {
			break
		}
		events.read(buffer[:n], time.Now())
	}
	call.reportQuotaGap()
	return 0
}

// gitTraceEvents follows one git's trace2 events, and those of every git it starts, for the
// HTTP 429s that GitHub answered them. Git reports a 429 only in an error event of the remote
// helper that met it, and names the helper's URL only in the helper's start event.
type gitTraceEvents struct {
	call    *ghCallRecord
	owners  string
	remotes map[string]string
}

type gitTraceEvent struct {
	Event string   `json:"event"`
	Sid   string   `json:"sid"`
	Argv  []string `json:"argv"`
	Msg   string   `json:"msg"`
}

func (g *gitTraceEvents) read(data []byte, at time.Time) {
	var event gitTraceEvent
	if json.Unmarshal(data, &event) != nil {
		return
	}
	switch event.Event {
	case "start":
		if len(event.Argv) >= 3 && strings.HasPrefix(filepath.Base(event.Argv[0]), "git-remote-http") {
			g.remotes[event.Sid] = event.Argv[2]
		}
	case "error":
		refusal, ok := githubrate.GitTransportRefusalIn([]byte(event.Msg), g.remotes[event.Sid])
		if !ok {
			return
		}
		if !g.call.tryQuotaLine(workspace.GitRefusalReceipt(refusal, at, g.installation(refusal))) {
			g.call.quotaUnwritten.Add(1)
		}
	}
}

func (g *gitTraceEvents) installation(refusal githubrate.GitTransportRefusal) string {
	if g.owners == "" || refusal.Owner == "" {
		return ""
	}
	dir, err := ghroute.DirFor(g.owners, strings.ToLower(refusal.Owner), ghconfig.RepositoryName(refusal.Repository))
	if err != nil {
		return ""
	}
	_, installation := ghconfig.DirInstallation(dir)
	return installation
}
