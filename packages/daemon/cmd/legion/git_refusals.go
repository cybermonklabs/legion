package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// gitWaitDelay bounds the wait for git's standard error after git exits, which a process git
// started and left behind can hold open.
const gitWaitDelay = 2 * time.Second

// runWatchedGit runs git as execWrapped does, except in a role's pod, where the worker shim's log
// takes receipts. There it stays git's parent and reads git's standard error on its way to the
// caller, to record each HTTP 429 that GitHub answered: git keeps those answers to itself. A
// standard error that is a terminal is left to git, which draws its progress there.
func runWatchedGit(path string, args, env []string, stderr io.Writer) int {
	call := &ghCallRecord{env: clicmd.ProcessEnvironment()}
	if sink := call.logSink(); sink == nil || term.IsTerminal(int(os.Stderr.Fd())) {
		if sink != nil {
			_ = sink.Close()
		}
		return execWrapped("legion git", path, args, env, nil, stderr)
	}
	defer call.sink.Close()
	watched := &gitStderr{out: os.Stderr}
	signals := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		if !signal.Ignored(sig) {
			signal.Notify(signals, sig)
		}
	}
	defer signal.Stop(signals)
	var child *exec.Cmd
	start := func(name string, argv ...string) error {
		child = exec.Command(name, argv...)
		child.Env, child.Stdin, child.Stdout, child.Stderr = env, os.Stdin, os.Stdout, watched
		child.WaitDelay = gitWaitDelay
		return child.Start()
	}
	err := start(path, args...)
	if errors.Is(err, syscall.ENOEXEC) {
		err = start("/bin/sh", append([]string{path}, args...)...)
	}
	if err != nil {
		line, status := wrapperStartFailure("legion git", path, err)
		_, _ = io.WriteString(stderr, line)
		return status
	}
	stop := forwardTo(child.Process, signals)
	_ = child.Wait()
	stop()
	call.writeGitRefusals(watched.refusals())
	call.reportQuotaGap()
	return procgroup.ExitStatus(child.ProcessState)
}

func (c *ghCallRecord) writeGitRefusals(stderr []byte) {
	owners := c.env["LEGION_GH_OWNERS_DIR"]
	installation := func(owner, repository string) string {
		if owners == "" {
			return ""
		}
		dir, err := ghroute.DirFor(owners, strings.ToLower(owner), ghconfig.RepositoryName(repository))
		if err != nil {
			return ""
		}
		_, installation := ghconfig.DirInstallation(dir)
		return installation
	}
	for _, line := range workspace.GitRefusalReceipts(stderr, time.Now(), installation) {
		if !c.tryQuotaLine(line) {
			c.quotaUnwritten.Add(1)
		}
	}
}

// gitLineKept is as much of a line as gitStderr reads for a refusal: git's are far shorter.
const gitLineKept = 4096

// gitStderr hands git's standard error on as it comes and keeps the lines that name a refusal. It
// never fails a write: a caller that stopped reading leaves git to finish, not to block.
type gitStderr struct {
	out     io.Writer
	line    []byte
	refused bytes.Buffer
}

func (s *gitStderr) Write(p []byte) (int, error) {
	_, _ = s.out.Write(p)
	written := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			s.take(p)
			break
		}
		s.take(p[:end])
		s.end()
		p = p[end+1:]
	}
	return written, nil
}

func (s *gitStderr) take(part []byte) {
	room := max(gitLineKept-len(s.line), 0)
	s.line = append(s.line, part[:min(len(part), room)]...)
}

func (s *gitStderr) end() {
	if len(githubrate.GitTransportRefusals(s.line)) != 0 {
		s.refused.Write(s.line)
		s.refused.WriteByte('\n')
	}
	s.line = s.line[:0]
}

// refusals returns the lines that named a refusal, the last one included where git ended it
// with no newline.
func (s *gitStderr) refusals() []byte {
	s.end()
	return s.refused.Bytes()
}
