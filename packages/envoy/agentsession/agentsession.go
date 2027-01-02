// Package agentsession decides whether this process runs in an agent session, and which session
// that is.
//
// A session variable alone does not prove an agent session: a process that outlives its session
// still carries the variables, and the broker binds each session name to the pod or identity that
// holds it. So the variables count only while a known agent harness process (Oh My Pi, Claude Code
// or Codex) is an ancestor of this process, and the nearest harness ancestor decides which of
// them names the session. With ENVOY_AGENT_SOCKET set, no variable names the session: the
// socket's GET /session answer does.
//
// The package reads no process environment of its own. The caller passes a Lookup and an
// Ancestry; ProcessAncestry reads the real one.
package agentsession

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Lookup reads one variable of the caller's environment, as os.LookupEnv does. An empty value is
// an unset variable.
type Lookup func(name string) (value string, ok bool)

// The variables the predicate reads.
const (
	SocketVar     = "ENVOY_AGENT_SOCKET"
	SocketKindVar = "ENVOY_AGENT_SOCKET_KIND"
	GoHarnessKind = "go-harness"

	EnvoySessionVar  = "ENVOY_SESSION_ID"
	OhMyPiSessionVar = "OMP_SESSION_ID"
	PodCodexVar      = "AGENT_SESSION_OMP_ID"
	ClaudeSessionVar = "CLAUDE_CODE_SESSION_ID"
	CodexThreadVar   = "CODEX_THREAD_ID"
	DispatchVar      = "DISPATCH_SESSION_ID"

	OhMyPiMarker = "OMPCODE"
	ClaudeMarker = "CLAUDECODE"
)

// Harness is an agent harness that the predicate knows by its process name.
type Harness string

// The harnesses, by the name the predicate matches against a process's comm and the base name of
// its executable. A ".exe" suffix is ignored, and Oh My Pi's executable is also "omp.real". Codex
// is also known by the names its npm package gave its native binary before Codex 0.41.0,
// codex-<target triple>, and by the start of those names that the kernel keeps as a comm: 15
// bytes on Linux, 16 on darwin.
const (
	OhMyPi     Harness = "omp"
	ClaudeCode Harness = "claude"
	Codex      Harness = "codex"
)

var harnessNames = map[string]Harness{
	"omp":      OhMyPi,
	"omp.real": OhMyPi,
	"claude":   ClaudeCode,
	"codex":    Codex,

	"codex-x86_64-unknown-linux-musl":  Codex,
	"codex-aarch64-unknown-linux-musl": Codex,
	"codex-aarch64-unknown-linux-gnu":  Codex,
	"codex-x86_64-apple-darwin":        Codex,
	"codex-aarch64-apple-darwin":       Codex,
	"codex-x86_64-pc-windows-msvc":     Codex,
	"codex-aarch64-pc-windows-msvc":    Codex,
}

var commLengths = []int{15, 16}

// SessionVariables are the variables that name the session of an agent session under harness, in
// the order Detect reads them; for an empty harness, every such variable.
func SessionVariables(harness Harness) []string {
	if harness == "" {
		return slices.Clone(unreadOrder)
	}
	return append(append([]string{EnvoySessionVar}, ownVariables[harness]...), DispatchVar)
}

var ownVariables = map[Harness][]string{
	OhMyPi:     {OhMyPiSessionVar},
	ClaudeCode: {ClaudeSessionVar},
	Codex:      {PodCodexVar, CodexThreadVar},
}

var unreadOrder = []string{EnvoySessionVar, OhMyPiSessionVar, ClaudeSessionVar, PodCodexVar, CodexThreadVar, DispatchVar}

var markers = []string{OhMyPiMarker, ClaudeMarker}

// Variables are all the variables the predicate reads: the socket's two, the session variables
// and the harness markers. A process started with none of them set is outside any agent session
// unless a harness is its ancestor.
func Variables() []string {
	return append(append([]string{SocketVar, SocketKindVar}, unreadOrder...), markers...)
}

// Detection is what the predicate decided for one process.
//
// Agent is true when the process runs in an agent session: a socket is set, a harness is an
// ancestor, or the ancestry could not be read whole while a session variable holds a session id.
// An agent refuses a message body on the command line.
//
// Session is the owner session: the session whose login a credential proves and that a broker
// trade names; empty when the process names no session. ReplyAddress is what a direct message
// names as source_session, so that replies reach the sender; empty when a message names none.
// Without a socket both are the predicate's session. With a socket both are empty until
// WithSocketSession sets them from the socket's answer.
//
// Socket is ENVOY_AGENT_SOCKET and GoHarness is ENVOY_AGENT_SOCKET_KIND=go-harness. Harness and
// HarnessPID name the nearest harness ancestor, which decides also when the ancestry above it
// could not be read whole. AncestryErr is why the ancestry could not be read whole (a failed read,
// or ErrNestedPIDNamespace) when no harness was found in what was read. Reason says in one line
// what decided, naming variables but no value other than a session id.
//
// UnknownIdentity is true for an agent session whose identity cannot be read: a harness ancestor
// with no variable of its order that holds a session id, or AncestryErr while one of
// ENVOY_SESSION_ID, OMP_SESSION_ID, CLAUDE_CODE_SESSION_ID, AGENT_SESSION_OMP_ID, CODEX_THREAD_ID
// and DISPATCH_SESSION_ID holds one. Agent is then true and Session empty. A command that needs
// the identity exits 1 with the reason and points to the socket; nothing is sent as a process
// with no session.
type Detection struct {
	Agent           bool
	Session         string
	ReplyAddress    string
	Socket          string
	GoHarness       bool
	Harness         Harness
	HarnessPID      int
	AncestryErr     error
	UnknownIdentity bool
	Reason          string
}

// Detect decides from the caller's environment and ancestry. With SocketVar set it reads no
// variable other than SocketKindVar and no ancestry: the socket's answer names the session.
// Without it:
//   - under a harness, the session is the first of ENVOY_SESSION_ID, the harness's own variables
//     (Oh My Pi: OMP_SESSION_ID; Claude Code: CLAUDE_CODE_SESSION_ID; Codex: AGENT_SESSION_OMP_ID,
//     then CODEX_THREAD_ID) and DISPATCH_SESSION_ID that has the form of a session id; with none,
//     the identity is unknown;
//   - with no harness in an ancestry read whole, there is no session, and no variable counts;
//   - with no harness in what was read of an ancestry that could not be read whole, a session
//     variable that holds a session id makes an agent session of unknown identity, and with none
//     there is no session.
func Detect(lookup Lookup, ancestry Ancestry) Detection {
	var d Detection
	d.Socket = value(lookup, SocketVar)
	d.GoHarness = value(lookup, SocketKindVar) == GoHarnessKind
	if d.Socket != "" {
		d.Agent = true
		d.Reason = SocketVar + " is set: the session is the socket's GET /session answer"
		return d
	}
	if d.GoHarness {
		d.Reason = SocketKindVar + "=" + GoHarnessKind + " is set without " + SocketVar
		return d
	}
	var set []string
	for _, name := range append(append([]string(nil), unreadOrder...), markers...) {
		if value(lookup, name) != "" {
			set = append(set, name)
		}
	}
	var processes []Process
	var err error
	if ancestry == nil {
		err = errors.New("no ancestry reader was given")
	} else {
		processes, err = ancestry()
	}
	harness, pid := nearest(processes)
	switch {
	case harness != "":
		d.Harness, d.HarnessPID, d.Agent = harness, pid, true
		d.Reason = fmt.Sprintf("%s (pid %d) is the nearest harness ancestor", harness, pid)
		name, id, passed := firstSession(lookup, SessionVariables(harness))
		if id != "" {
			d.Session, d.ReplyAddress = id, id
			d.Reason += "; the session is " + name + " " + id
		}
		d.Reason += notSessions(passed)
		if id == "" {
			d.UnknownIdentity = true
			d.Reason += noSession(set) + ": an agent session of unknown identity"
		}
	case err != nil:
		d.AncestryErr = err
		d.Reason = fmt.Sprintf("the ancestry of this process could not be read whole (%v)", err)
		name, id, passed := firstSession(lookup, unreadOrder)
		d.Reason += notSessions(passed)
		if id != "" {
			d.Agent, d.UnknownIdentity = true, true
			d.Reason += "; " + name + " holds a session id, but with no harness found it names no session: an agent session of unknown identity"
		} else {
			d.Reason += noSession(set) + ": no session"
		}
	default:
		d.Reason = "no agent harness (omp, claude, codex) is an ancestor of this process"
		if len(set) > 0 {
			d.Reason += "; " + strings.Join(set, ", ") + " not trusted"
		}
	}
	return d
}

func firstSession(lookup Lookup, order []string) (string, string, []string) {
	var passed []string
	for _, name := range order {
		v := value(lookup, name)
		if v == "" {
			continue
		}
		if id, ok := SessionID(v); ok {
			return name, id, passed
		}
		passed = append(passed, name)
	}
	return "", "", passed
}

func notSessions(passed []string) string {
	if len(passed) == 0 {
		return ""
	}
	return "; " + strings.Join(passed, ", ") + " not a session id"
}

func noSession(set []string) string {
	if len(set) == 0 {
		return "; no session variable or marker is set"
	}
	return "; " + strings.Join(set, ", ") + " set, and no variable names a session"
}

func value(lookup Lookup, name string) string {
	if lookup == nil {
		return ""
	}
	v, _ := lookup(name)
	return v
}

func nearest(processes []Process) (Harness, int) {
	for _, p := range processes {
		if h := harnessOf(p); h != "" {
			return h, p.PID
		}
	}
	return "", 0
}

func harnessOf(p Process) Harness {
	comm := strings.TrimSpace(p.Comm)
	if h := harnessNamed(comm); h != "" {
		return h
	}
	if slices.Contains(commLengths, len(comm)) {
		for name, h := range harnessNames {
			if len(name) > len(comm) && strings.HasPrefix(name, comm) {
				return h
			}
		}
	}
	if p.Exe == "" {
		return ""
	}
	return harnessNamed(filepath.Base(strings.TrimSuffix(p.Exe, " (deleted)")))
}

func harnessNamed(name string) Harness {
	return harnessNames[strings.TrimSuffix(strings.TrimSpace(name), ".exe")]
}

// SessionID returns s lower-cased and true when s has the form of a session id: a UUID, 8-4-4-4-12
// hexadecimal digits in any case.
func SessionID(s string) (string, bool) {
	if len(s) != 36 {
		return "", false
	}
	for i := range len(s) {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return "", false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return "", false
			}
		}
	}
	return strings.ToLower(s), true
}
