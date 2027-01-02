// Package agentsessiontest holds the cases of the session predicate as inputs, an environment and
// a fake ancestry for each, with what the predicate must decide, so that every reader of
// agentsession (the envoy command, envoy mcp serve, cipher) runs the same cases.
package agentsessiontest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/agentsession"
)

// Session ids of the cases.
const (
	SessionA = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
	SessionB = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
	SessionC = "0e9d8c7b-6a59-4847-a635-241302f1e0d9"
	// SessionAUpper is SessionA in upper case.
	SessionAUpper = "5D0C3F8E-6A1B-4C2D-9E7F-0A1B2C3D4E5F"
)

// Fake ancestries, nearest first.
var (
	// UnderOhMyPi is a shell tool process of Oh My Pi as measured on a Legion pod: comm omp,
	// executable /opt/omp/bin/omp.real, under omp-reaper.
	UnderOhMyPi = []agentsession.Process{
		{PID: 4021, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 346, Comm: "omp", Exe: "/opt/omp/bin/omp.real"},
		{PID: 115, Comm: "omp-reaper", Exe: "/usr/bin/python3.13"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// UnderOhMyPiByExe is Oh My Pi known only by its executable's base name.
	UnderOhMyPiByExe = []agentsession.Process{
		{PID: 4021, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 346, Comm: "MainThread", Exe: "/opt/omp/bin/omp.real"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// UnderClaudeCode is a shell of Claude Code's native install: comm claude, the executable a
	// version file.
	UnderClaudeCode = []agentsession.Process{
		{PID: 5120, Comm: "zsh", Exe: "/usr/bin/zsh"},
		{PID: 5001, Comm: "claude", Exe: "/home/ada/.local/share/claude/versions/2.1.3"},
		{PID: 4800, Comm: "zsh", Exe: "/usr/bin/zsh"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// UnderClaudeCodeExe is Claude Code's npm binary, whose comm is claude.exe.
	UnderClaudeCodeExe = []agentsession.Process{
		{PID: 5120, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 5001, Comm: "claude.exe", Exe: "/usr/lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// UnderCodex is a shell of the Codex CLI.
	UnderCodex = []agentsession.Process{
		{PID: 6230, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 6100, Comm: "codex", Exe: "/usr/local/bin/codex"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// UnderNativeCodex is a shell of Codex 0.174.0 as measured on a Legion pod, started from an
	// Oh My Pi shell with its sandbox off: the npm launcher replaced itself with the native binary,
	// whose comm is codex, and Codex is nearer than Oh My Pi.
	UnderNativeCodex = []agentsession.Process{
		{PID: 1360835, Comm: "sh", Exe: "/usr/bin/dash"},
		{PID: 1360741, Comm: "codex", Exe: "/opt/mise/installs/npm-openai-codex/0.174.0/node_modules/.mise/@openai+codex-linux-x64@0.174.0-linux-x64/node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"},
		{PID: 404, Comm: "omp", Exe: "/opt/omp/bin/omp.real"},
		{PID: 137, Comm: "omp-reaper", Exe: "/usr/bin/python3.13"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// UnderCodexSandbox is a shell in Codex 0.174.0's Linux sandbox as measured on a Legion pod,
	// read from inside the sandbox: the sandbox helper (comm codex), bubblewrap, then Codex, with
	// the executables of processes outside the sandbox unreadable.
	UnderCodexSandbox = []agentsession.Process{
		{PID: 1312724, Comm: "sh", Exe: "/usr/bin/dash"},
		{PID: 1312721, Comm: "codex", Exe: "/opt/mise/installs/npm-openai-codex/0.174.0/node_modules/.mise/@openai+codex-linux-x64@0.174.0-linux-x64/node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"},
		{PID: 1312709, Comm: "bwrap"},
		{PID: 1312588, Comm: "codex"},
		{PID: 404, Comm: "omp"},
		{PID: 137, Comm: "omp-reaper"},
		{PID: 1, Comm: "sh"},
	}
	// UnderEarlyNativeCodex is a shell of a Codex npm package before 0.41.0 on Linux: node ran
	// the native binary bin/codex-x86_64-unknown-linux-musl as its child, and Linux keeps 15 bytes
	// of that name as its comm.
	UnderEarlyNativeCodex = []agentsession.Process{
		{PID: 6230, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 6101, Comm: "codex-x86_64-un", Exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-unknown-linux-musl"},
		{PID: 6100, Comm: "node", Exe: "/usr/bin/node"},
		{PID: 6000, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// UnderEarlyNativeCodexOnDarwin is the same on darwin with the binary
	// bin/codex-aarch64-apple-darwin: darwin keeps 16 bytes of its name as its p_comm, and the
	// ancestry reader reads no executable there.
	UnderEarlyNativeCodexOnDarwin = []agentsession.Process{
		{PID: 7230, Comm: "zsh"},
		{PID: 7101, Comm: "codex-aarch64-ap"},
		{PID: 7100, Comm: "node"},
		{PID: 7000, Comm: "zsh"},
		{PID: 1, Comm: "launchd"},
	}
	// UnderCodexHome is a shell of a program whose name starts with codex- and that is no
	// harness.
	UnderCodexHome = []agentsession.Process{
		{PID: 6230, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 6100, Comm: "codex-home", Exe: "/usr/local/bin/codex-home"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// UnderClaudeCodeUnderOhMyPi is Claude Code started from an Oh My Pi shell: Claude Code is
	// nearer.
	UnderClaudeCodeUnderOhMyPi = []agentsession.Process{
		{PID: 7300, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 7200, Comm: "claude", Exe: "/home/ada/.local/share/claude/versions/2.1.3"},
		{PID: 7100, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 346, Comm: "omp", Exe: "/opt/omp/bin/omp.real"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// Outlived is a process whose session ended: reparented to init, no harness above it.
	Outlived = []agentsession.Process{
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// UnderReaperOnly is a process under Oh My Pi's reaper after Oh My Pi exited.
	UnderReaperOnly = []agentsession.Process{
		{PID: 4021, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 115, Comm: "omp-reaper", Exe: "/usr/bin/python3.13"},
		{PID: 1, Comm: "sh", Exe: "/usr/bin/dash"},
	}
	// Timer is a job of a system timer.
	Timer = []agentsession.Process{
		{PID: 812, Comm: "bash", Exe: "/usr/bin/bash"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// Terminal is a person's terminal.
	Terminal = []agentsession.Process{
		{PID: 9001, Comm: "zsh", Exe: "/usr/bin/zsh"},
		{PID: 8990, Comm: "sshd", Exe: "/usr/sbin/sshd"},
		{PID: 1, Comm: "systemd", Exe: "/usr/lib/systemd/systemd"},
	}
	// InNestedNamespace is a shell in a PID namespace of its own (unshare --user --pid --fork)
	// under a job no harness started, read through the /proc of the outer namespace, which shows
	// no executable of a process outside the shell's user namespace.
	InNestedNamespace = []agentsession.Process{
		{PID: 2496292, Comm: "unshare"},
		{PID: 812, Comm: "bash"},
		{PID: 1, Comm: "systemd"},
	}
)

// ErrUnreadable is the error of a fake ancestry that cannot be read.
var ErrUnreadable = errors.New("open /proc/4021/stat: permission denied")

// ErrNestedNamespace is the error of a fake ancestry read in a PID namespace nested below the one
// /proc shows, as ProcessAncestry gives it with the whole chain it read.
var ErrNestedNamespace = fmt.Errorf("%w: /proc/self/status gives NSpid 2496317 2", agentsession.ErrNestedPIDNamespace)

// Case is one input of the predicate and what it must decide. Required names the required case
// of the design that the case holds (C1, C2, C3), or is empty. AncestryErr, when not nil, is the
// error of the ancestry read after Processes. WantUnknownIdentity is an agent session whose
// identity cannot be read. WantReason holds parts that Reason must contain.
type Case struct {
	Name        string
	Required    string
	Env         map[string]string
	Processes   []agentsession.Process
	AncestryErr error

	WantAgent           bool
	WantSession         string
	WantUnknownIdentity bool
	WantHarness         agentsession.Harness
	WantReason          []string
}

// Lookup reads c.Env.
func (c Case) Lookup() agentsession.Lookup {
	return func(name string) (string, bool) {
		v, ok := c.Env[name]
		return v, ok
	}
}

// Ancestry gives c.Processes and c.AncestryErr.
func (c Case) Ancestry() agentsession.Ancestry {
	return func() ([]agentsession.Process, error) {
		return slices.Clone(c.Processes), c.AncestryErr
	}
}

// Environ is c.Env as NAME=value entries in name order, for a child process.
func (c Case) Environ() []string {
	var env []string
	for _, name := range slices.Sorted(maps.Keys(c.Env)) {
		env = append(env, name+"="+c.Env[name])
	}
	return env
}

// Cases are the cases of the predicate without a socket: those of the design's section "The
// session predicate", its detection outcomes 2 to 5, and the required cases C1, C2 and C3.
func Cases() []Case {
	return []Case{
		{
			Name:       "a process that outlives its session",
			Env:        map[string]string{"OMP_SESSION_ID": SessionA, "DISPATCH_SESSION_ID": SessionB, "OMPCODE": "1"},
			Processes:  Outlived,
			WantReason: []string{"no agent harness", "OMP_SESSION_ID", "not trusted"},
		},
		{
			Name:       "a process under Oh My Pi's reaper after Oh My Pi exited",
			Env:        map[string]string{"OMP_SESSION_ID": SessionA},
			Processes:  UnderReaperOnly,
			WantReason: []string{"no agent harness"},
		},
		{
			Name:        "conflicting identifiers under Oh My Pi",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
			WantReason:  []string{"omp (pid 346)", "OMP_SESSION_ID", SessionA},
		},
		{
			Name:        "conflicting identifiers under Claude Code",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderClaudeCode,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.ClaudeCode,
			WantReason:  []string{"claude (pid 5001)", "CLAUDE_CODE_SESSION_ID", SessionB},
		},
		{
			Name:        "conflicting identifiers under Codex: the pod's registered session first",
			Env:         map[string]string{"AGENT_SESSION_OMP_ID": SessionA, "CODEX_THREAD_ID": SessionB},
			Processes:   UnderCodex,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 6100)", "AGENT_SESSION_OMP_ID"},
		},
		{
			Name:        "CODEX_THREAD_ID under Codex",
			Env:         map[string]string{"CODEX_THREAD_ID": SessionB, "OMP_SESSION_ID": SessionA},
			Processes:   UnderCodex,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"CODEX_THREAD_ID"},
		},
		{
			Name:        "Codex's native binary started from Oh My Pi: Codex is nearer",
			Env:         map[string]string{"AGENT_SESSION_OMP_ID": SessionA, "CODEX_THREAD_ID": SessionB, "OMP_SESSION_ID": SessionC, "OMPCODE": "1"},
			Processes:   UnderNativeCodex,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 1360741)", "AGENT_SESSION_OMP_ID"},
		},
		{
			Name:        "a command in Codex's Linux sandbox",
			Env:         map[string]string{"CODEX_THREAD_ID": SessionB, "OMP_SESSION_ID": SessionC},
			Processes:   UnderCodexSandbox,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 1312721)", "CODEX_THREAD_ID"},
		},
		{
			Name:        "Codex's native binary before 0.41.0 on Linux, by its comm",
			Env:         map[string]string{"CODEX_THREAD_ID": SessionB, "OMP_SESSION_ID": SessionA},
			Processes:   UnderEarlyNativeCodex,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 6101)"},
		},
		{
			Name:        "Codex's native binary before 0.41.0 on darwin, by its p_comm",
			Env:         map[string]string{"CODEX_THREAD_ID": SessionB},
			Processes:   UnderEarlyNativeCodexOnDarwin,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 7101)"},
		},
		{
			Name:       "a program named codex-home is no harness",
			Env:        map[string]string{"CODEX_THREAD_ID": SessionB},
			Processes:  UnderCodexHome,
			WantReason: []string{"no agent harness", "CODEX_THREAD_ID", "not trusted"},
		},
		{
			Name:        "the nearest harness decides: Claude Code under Oh My Pi",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderClaudeCodeUnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.ClaudeCode,
			WantReason:  []string{"claude (pid 7200)"},
		},
		{
			Name:        "ENVOY_SESSION_ID comes before the harness's own variable",
			Env:         map[string]string{"ENVOY_SESSION_ID": SessionB, "OMP_SESSION_ID": SessionA},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.OhMyPi,
			WantReason:  []string{"ENVOY_SESSION_ID"},
		},
		{
			Name:        "DISPATCH_SESSION_ID alone under Oh My Pi",
			Required:    "C2",
			Env:         map[string]string{"DISPATCH_SESSION_ID": SessionC},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionC,
			WantHarness: agentsession.OhMyPi,
			WantReason:  []string{"DISPATCH_SESSION_ID"},
		},
		{
			Name:        "DISPATCH_SESSION_ID alone under Claude Code",
			Required:    "C2",
			Env:         map[string]string{"DISPATCH_SESSION_ID": SessionC},
			Processes:   UnderClaudeCode,
			WantAgent:   true,
			WantSession: SessionC,
			WantHarness: agentsession.ClaudeCode,
		},
		{
			Name:        "DISPATCH_SESSION_ID alone under Codex",
			Required:    "C2",
			Env:         map[string]string{"DISPATCH_SESSION_ID": SessionC},
			Processes:   UnderCodex,
			WantAgent:   true,
			WantSession: SessionC,
			WantHarness: agentsession.Codex,
		},
		{
			Name:        "DISPATCH_SESSION_ID with both markers under Oh My Pi",
			Required:    "C2",
			Env:         map[string]string{"DISPATCH_SESSION_ID": SessionC, "OMPCODE": "1", "CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionC,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:        "DISPATCH_SESSION_ID with both markers under Claude Code",
			Required:    "C2",
			Env:         map[string]string{"DISPATCH_SESSION_ID": SessionC, "OMPCODE": "1", "CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderClaudeCode,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.ClaudeCode,
		},
		{
			Name:       "DISPATCH_SESSION_ID with both markers and no harness",
			Required:   "C2",
			Env:        map[string]string{"DISPATCH_SESSION_ID": SessionC, "OMPCODE": "1", "CLAUDECODE": "1"},
			Processes:  Timer,
			WantReason: []string{"no agent harness"},
		},
		{
			Name:        "host variables that conflict give one session",
			Required:    "C1",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "DISPATCH_SESSION_ID": SessionB, "AGENT_SECRETS_SESSION": SessionC},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:                "a marker with no identifier",
			Env:                 map[string]string{"OMPCODE": "1"},
			Processes:           UnderOhMyPi,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.OhMyPi,
			WantReason:          []string{"OMPCODE", "no variable names a session", "unknown identity"},
		},
		{
			Name:                "Claude Code's marker with no identifier",
			Env:                 map[string]string{"CLAUDECODE": "1"},
			Processes:           UnderClaudeCode,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.ClaudeCode,
		},
		jobCase("image-check"),
		jobCase("made-up-name-7"),
		{
			Name:       "a person's terminal with a made-up DISPATCH_SESSION_ID: no session",
			Env:        map[string]string{"DISPATCH_SESSION_ID": "made-up-name-7"},
			Processes:  Terminal,
			WantReason: []string{"DISPATCH_SESSION_ID"},
		},
		{
			Name:                "a name in ENVOY_SESSION_ID that is not a session id names no session",
			Env:                 map[string]string{"ENVOY_SESSION_ID": "claude-qa"},
			Processes:           UnderClaudeCode,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.ClaudeCode,
			WantReason:          []string{"ENVOY_SESSION_ID not a session id", "no variable names a session"},
		},
		{
			Name:        "a name in ENVOY_SESSION_ID that is not a session id is passed over",
			Env:         map[string]string{"ENVOY_SESSION_ID": "claude-qa", "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderClaudeCode,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.ClaudeCode,
			WantReason:  []string{"ENVOY_SESSION_ID not a session id"},
		},
		{
			Name:        "a fixed name in the harness's own variable is passed over",
			Env:         map[string]string{"OMP_SESSION_ID": "standalone", "DISPATCH_SESSION_ID": SessionC},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionC,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:       "a timer",
			Required:   "C3",
			Processes:  Timer,
			WantReason: []string{"no agent harness"},
		},
		{
			Name:       "a launcher that has an identifier before Oh My Pi starts",
			Env:        map[string]string{"DISPATCH_SESSION_ID": SessionA},
			Processes:  Outlived,
			WantReason: []string{"no agent harness", "DISPATCH_SESSION_ID"},
		},
		{
			Name:      "a person's terminal",
			Processes: Terminal,
		},
		{
			Name:                "a shell under Oh My Pi with no session variable or marker",
			Processes:           UnderOhMyPi,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.OhMyPi,
			WantReason:          []string{"omp (pid 346)", "no session variable or marker is set", "unknown identity"},
		},
		{
			Name:        "an Oh My Pi subagent names its parent's session",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "PI_SESSION_ID": SessionB, "DISPATCH_SESSION_ID": SessionA},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:                "scripts/agentbox clears the session variables",
			Env:                 map[string]string{"OMP_SESSION_ID": "", "CLAUDE_CODE_SESSION_ID": "", "DISPATCH_SESSION_ID": "", "OMPCODE": "1"},
			Processes:           UnderOhMyPi,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.OhMyPi,
		},
		{
			Name:                "scripts/agentbox clears the session variables and the markers",
			Env:                 map[string]string{"OMP_SESSION_ID": "", "CLAUDE_CODE_SESSION_ID": "", "DISPATCH_SESSION_ID": "", "OMPCODE": "", "CLAUDECODE": ""},
			Processes:           UnderOhMyPi,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.OhMyPi,
		},
		{
			Name:                "a Codex child with CODEX_THREAD_ID cleared and no registered thread",
			Env:                 map[string]string{"CODEX_THREAD_ID": "", "OMP_SESSION_ID": SessionC, "OMPCODE": "1"},
			Processes:           UnderCodex,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.Codex,
			WantReason:          []string{"codex (pid 6100)", "unknown identity"},
		},
		{
			Name:                "Codex's native binary before 0.41.0 on darwin with no session variable",
			Processes:           UnderEarlyNativeCodexOnDarwin,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantHarness:         agentsession.Codex,
			WantReason:          []string{"codex (pid 7101)", "unknown identity"},
		},
		{
			Name:        "a session id in upper case",
			Env:         map[string]string{"OMP_SESSION_ID": SessionAUpper},
			Processes:   UnderOhMyPi,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:        "Oh My Pi known by its executable alone",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA},
			Processes:   UnderOhMyPiByExe,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:        "Claude Code's npm binary claude.exe",
			Env:         map[string]string{"CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderClaudeCodeExe,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.ClaudeCode,
		},
		{
			Name:                "ancestry unreadable with a session variable: unknown identity",
			Env:                 map[string]string{"OMP_SESSION_ID": SessionA, "DISPATCH_SESSION_ID": SessionB},
			AncestryErr:         ErrUnreadable,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantReason:          []string{"could not be read", "permission denied", "OMP_SESSION_ID", "unknown identity"},
		},
		{
			Name:                "ancestry unreadable with Codex's thread alone: unknown identity",
			Env:                 map[string]string{"CODEX_THREAD_ID": SessionB},
			AncestryErr:         ErrUnreadable,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantReason:          []string{"CODEX_THREAD_ID"},
		},
		{
			Name:        "ancestry unreadable with a variable that names no session: no session",
			Env:         map[string]string{"DISPATCH_SESSION_ID": "image-check", "OMPCODE": "1"},
			AncestryErr: ErrUnreadable,
			WantReason:  []string{"could not be read", "DISPATCH_SESSION_ID", "no variable names a session"},
		},
		{
			Name:        "ancestry unreadable and no variable",
			AncestryErr: ErrUnreadable,
			WantReason:  []string{"could not be read"},
		},
		{
			Name:        "a read that fails above the harness: the harness decides",
			Env:         map[string]string{"OMP_SESSION_ID": SessionA, "CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:   UnderOhMyPi[:2],
			AncestryErr: ErrUnreadable,
			WantAgent:   true,
			WantSession: SessionA,
			WantHarness: agentsession.OhMyPi,
		},
		{
			Name:                "a read that fails below any harness with a session variable: unknown identity",
			Env:                 map[string]string{"CLAUDE_CODE_SESSION_ID": SessionB},
			Processes:           UnderOhMyPi[:1],
			AncestryErr:         ErrUnreadable,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantReason:          []string{"could not be read", "CLAUDE_CODE_SESSION_ID"},
		},
		{
			Name:        "a read that fails below any harness with no session variable: no session",
			Env:         map[string]string{"DISPATCH_SESSION_ID": "image-check", "OMPCODE": "1"},
			Processes:   UnderOhMyPi[:1],
			AncestryErr: ErrUnreadable,
			WantReason:  []string{"could not be read", "DISPATCH_SESSION_ID not a session id", "no variable names a session"},
		},
		{
			Name:                "a nested PID namespace with no harness in the walk and a session variable: unknown identity",
			Env:                 map[string]string{"OMP_SESSION_ID": SessionA, "OMPCODE": "1"},
			Processes:           InNestedNamespace,
			AncestryErr:         ErrNestedNamespace,
			WantAgent:           true,
			WantUnknownIdentity: true,
			WantReason:          []string{"nested", "NSpid", "OMP_SESSION_ID", "unknown identity"},
		},
		{
			Name:        "a nested PID namespace with no harness in the walk and no session variable: no session",
			Env:         map[string]string{"OMPCODE": "1"},
			Processes:   InNestedNamespace,
			AncestryErr: ErrNestedNamespace,
			WantReason:  []string{"nested", "no variable names a session"},
		},
		{
			Name:        "a nested PID namespace with no harness in the walk and a fixed service name: no session",
			Env:         map[string]string{"DISPATCH_SESSION_ID": "image-check"},
			Processes:   InNestedNamespace,
			AncestryErr: ErrNestedNamespace,
			WantReason:  []string{"nested", "DISPATCH_SESSION_ID not a session id", "no variable names a session"},
		},
		{
			Name:        "a nested PID namespace whose walk reaches the harness: the harness decides",
			Env:         map[string]string{"CODEX_THREAD_ID": SessionB, "OMP_SESSION_ID": SessionC},
			Processes:   UnderCodexSandbox,
			AncestryErr: ErrNestedNamespace,
			WantAgent:   true,
			WantSession: SessionB,
			WantHarness: agentsession.Codex,
			WantReason:  []string{"codex (pid 1312721)", "CODEX_THREAD_ID"},
		},
	}
}

func jobCase(name string) Case {
	return Case{
		Name:                "a job that sets DISPATCH_SESSION_ID to " + name,
		Env:                 map[string]string{"DISPATCH_SESSION_ID": name},
		Processes:           UnderOhMyPi,
		WantAgent:           true,
		WantUnknownIdentity: true,
		WantHarness:         agentsession.OhMyPi,
		WantReason:          []string{"DISPATCH_SESSION_ID", "not a session id"},
	}
}

// SocketCase is one GET /session answer of a configured socket and what the predicate must
// decide. Env sets the socket and the session variables that the socket's answer must win over.
// ReadErr, when not nil, is the reader's error. WantErr is a cause the resolve's error must wrap,
// or nil for no error.
type SocketCase struct {
	Name    string
	Env     map[string]string
	Answer  agentsession.SocketSession
	ReadErr error

	WantSession      string
	WantReplyAddress string
	WantErr          error
}

// Lookup reads c.Env.
func (c SocketCase) Lookup() agentsession.Lookup {
	return Case{Env: c.Env}.Lookup()
}

// Reader answers c.Answer, or c.ReadErr.
func (c SocketCase) Reader() agentsession.SocketSessionReader {
	return func(context.Context, string) (agentsession.SocketSession, error) {
		return c.Answer, c.ReadErr
	}
}

// Socket is the socket path of the socket cases.
const Socket = "/run/user/1000/envoy/agent.sock"

func socketEnv() map[string]string {
	return map[string]string{
		"ENVOY_AGENT_SOCKET": Socket, "OMP_SESSION_ID": SessionA, "DISPATCH_SESSION_ID": SessionA,
		"ENVOY_SESSION_ID": SessionA, "CLAUDE_CODE_SESSION_ID": SessionA, "AGENT_SECRETS_SESSION": SessionA,
	}
}

// ErrSocketDown is the reader's error of a socket that does not answer.
var ErrSocketDown = errors.New("dial unix " + Socket + ": connect: connection refused")

// SocketCases are the cases with ENVOY_AGENT_SOCKET set: the reply address absent, a string and
// null (C13), and a socket that fails (C6).
func SocketCases() []SocketCase {
	return []SocketCase{
		{
			Name:             "reply_address absent",
			Env:              socketEnv(),
			Answer:           agentsession.SocketSession{Session: SessionB},
			WantSession:      SessionB,
			WantReplyAddress: SessionB,
		},
		{
			Name:             "reply_address a string",
			Env:              socketEnv(),
			Answer:           agentsession.SocketSession{Session: SessionB, Reply: agentsession.ReplyGiven, ReplyAddress: "INFRA-12-reviewer"},
			WantSession:      SessionB,
			WantReplyAddress: "INFRA-12-reviewer",
		},
		{
			Name:        "reply_address null",
			Env:         socketEnv(),
			Answer:      agentsession.SocketSession{Session: SessionB, Reply: agentsession.ReplyNull},
			WantSession: SessionB,
		},
		{
			Name:        "the session in upper case",
			Env:         socketEnv(),
			Answer:      agentsession.SocketSession{Session: "7F1E2D3C-4B5A-4968-8776-A5B4C3D2E1F0"},
			WantSession: SessionB, WantReplyAddress: SessionB,
		},
		{
			Name:    "a socket that fails",
			Env:     socketEnv(),
			ReadErr: ErrSocketDown,
			WantErr: ErrSocketDown,
		},
		{
			Name:    "an answer whose session is not a session id",
			Env:     socketEnv(),
			Answer:  agentsession.SocketSession{Session: "image-check"},
			WantErr: agentsession.ErrInvalidSocketSession,
		},
		{
			Name:    "an answer with an empty session",
			Env:     socketEnv(),
			WantErr: agentsession.ErrInvalidSocketSession,
		},
		{
			Name:    "an answer whose given reply address is empty",
			Env:     socketEnv(),
			Answer:  agentsession.SocketSession{Session: SessionB, Reply: agentsession.ReplyGiven},
			WantErr: agentsession.ErrInvalidSocketSession,
		},
	}
}
