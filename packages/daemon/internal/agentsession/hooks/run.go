package hooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// Output is how one run of a hook ended.
type Output struct {
	// Exit is the hook's exit code, and -1 when it did not exit on its own: a signal ended it, it
	// never started, or a Go hook returned an error.
	Exit int
	// Stdout is the first MaxStdout bytes the hook printed, Stderr the last MaxStderr.
	Stdout, Stderr []byte
	// TimedOut is a hook its deadline ended; StartFailed one that never started, its reason in
	// Stderr.
	TimedOut, StartFailed bool
	Duration              time.Duration
	// InputSHA256 is set when the executor augments the driver's hook input.
	InputSHA256 string `json:"input_sha256,omitempty"`
	// StdoutCut is a hook that printed more than MaxStdout bytes.
	StdoutCut bool `json:"stdout_cut,omitempty"`
}

// Env is what a hook's environment says about where it runs: Claude Code's and Codex's variables
// and the harness's own.
type Env struct {
	// ProjectDir is the session's workspace (CLAUDE_PROJECT_DIR); PluginRoot and PluginData are a
	// bundle's directory and its data directory, for a bundle's hooks.
	ProjectDir, PluginRoot, PluginData string
	Session, Root                      uuid.UUID
	Parent                             *uuid.UUID
	HookID                             string
}

const (
	// MaxStdout is how much of a hook's stdout is read: a decision is one JSON object, and the
	// added text a session renders is cut far below this.
	MaxStdout = 1 << 20
	// MaxStderr is how much of the end of a hook's stderr is kept: its reason or its last error.
	MaxStderr = 4 << 10
)

// hostEnv is every variable a hook gets from the host's environment. A hook is given no other
// variable of the process that runs it, so the executor's and the driver's own settings and
// credentials stay out of it.
var hostEnv = []string{"PATH", "HOME", "LANG", "TZ", "TMPDIR"}

// environ is the whole environment of a hook: hostEnv from this process, then the variables of e
// that are set. It is never nil, which exec.Cmd would read as this process's whole environment.
func (e Env) environ() []string {
	env := []string{}
	for _, k := range hostEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	add := func(k, v string) {
		if v != "" {
			env = append(env, k+"="+v)
		}
	}
	id := func(u uuid.UUID) string {
		if u == uuid.Nil {
			return ""
		}
		return u.String()
	}
	add("CLAUDE_PROJECT_DIR", e.ProjectDir)
	add("CLAUDE_PLUGIN_ROOT", e.PluginRoot)
	add("CLAUDE_PLUGIN_DATA", e.PluginData)
	add("PLUGIN_ROOT", e.PluginRoot)
	add("PLUGIN_DATA", e.PluginData)
	add("LEGION_SESSION_ID", id(e.Session))
	add("LEGION_ROOT_SESSION_ID", id(e.Root))
	if e.Parent != nil {
		add("LEGION_PARENT_SESSION_ID", id(*e.Parent))
	}
	add("LEGION_HOOK_ID", e.HookID)
	return env
}

// placeholders replaces Claude Code's path placeholders in an exec-form hook's command and args
// (https://code.claude.com/docs/en/hooks.md#reference-scripts-by-path): there is no shell to
// expand them, and the workspace is known only when the hook runs. A shell-form hook's shell
// expands them from environ.
func (e Env) placeholders() *strings.Replacer {
	return strings.NewReplacer(
		"${CLAUDE_PROJECT_DIR}", e.ProjectDir,
		"${CLAUDE_PLUGIN_ROOT}", e.PluginRoot,
		"${CLAUDE_PLUGIN_DATA}", e.PluginData,
	)
}

// Run runs the hook s once with input on its stdin and returns how it ended. A command hook runs
// in cwd as cred's user (this process's own when nil), in a process group of its own, which the
// deadline ends whole: SIGTERM to the group, then SIGKILL to what is left of it (procgroup). The
// exec form starts Command from PATH with Args, and the shell form runs `sh -c Command`. A Go hook
// (Type legion) runs in this process under the same deadline.
func Run(ctx context.Context, s Spec, input []byte, env Env, cwd string, cred *syscall.Credential) Output {
	ctx, cancel := context.WithTimeout(ctx, s.deadline())
	defer cancel()
	if s.Type == TypeLegion {
		return runGo(ctx, s, input)
	}
	var cmd *exec.Cmd
	if s.Args != nil {
		expand := env.placeholders()
		args := make([]string, len(s.Args))
		for i, a := range s.Args {
			args[i] = expand.Replace(a)
		}
		cmd = exec.CommandContext(ctx, expand.Replace(s.Command), args...)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", s.Command)
	}
	killed := procgroup.Configure(cmd)
	cmd.SysProcAttr.Credential = cred
	cmd.Dir = cwd
	cmd.Env = env.environ()
	cmd.Stdin = bytes.NewReader(input)
	var stdout headBuffer
	var stderr tailBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := procgroup.Run(cmd, procgroup.NoReaper)
	out := Output{
		Exit:     -1,
		Stdout:   stdout.buf,
		Stderr:   stderr.bytes(),
		TimedOut: killed() && errors.Is(ctx.Err(), context.DeadlineExceeded),
		Duration: time.Since(start),
	}
	out.StdoutCut = stdout.cut
	switch {
	case cmd.Process == nil:
		out.StartFailed = true
		out.Stderr = []byte(err.Error())
	case cmd.ProcessState != nil:
		out.Exit = cmd.ProcessState.ExitCode()
	}
	return out
}

// headBuffer keeps the first MaxStdout bytes written to it and takes the rest unread, so a hook
// that prints more is never blocked on a full pipe; cut records that it did.
type headBuffer struct {
	buf []byte
	cut bool
}

func (b *headBuffer) Write(p []byte) (int, error) {
	room := MaxStdout - len(b.buf)
	if len(p) > room {
		b.cut = true
	}
	if room > 0 {
		b.buf = append(b.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// tailBuffer keeps the last MaxStderr bytes written to it.
type tailBuffer struct {
	buf  []byte
	full bool
	next int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= MaxStderr {
		b.buf = append(b.buf[:0], p[n-MaxStderr:]...)
		b.full, b.next = true, 0
		return n, nil
	}
	for len(p) > 0 {
		if !b.full {
			take := min(MaxStderr-len(b.buf), len(p))
			b.buf = append(b.buf, p[:take]...)
			p = p[take:]
			b.full = len(b.buf) == MaxStderr
			continue
		}
		copied := copy(b.buf[b.next:], p)
		p = p[copied:]
		b.next = (b.next + copied) % MaxStderr
	}
	return n, nil
}

func (b *tailBuffer) bytes() []byte {
	if !b.full || b.next == 0 {
		return b.buf
	}
	return append(append([]byte{}, b.buf[b.next:]...), b.buf[:b.next]...)
}
