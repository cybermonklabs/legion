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

// Lookup reads one variable of the caller's environment, as os.LookupEnv does.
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
// its executable (a ".exe" suffix is ignored; Oh My Pi's executable is also "omp.real").
const (
	OhMyPi     Harness = "omp"
	ClaudeCode Harness = "claude"
	Codex      Harness = "codex"
)

// Detection is what the predicate decided for one process.
type Detection struct {
	// Agent is true when the process runs in an agent session: a socket is set, or a harness is
	// an ancestor and a session variable or marker is set. An agent refuses a message body on
	// the command line.
	Agent bool
	// Session is the owner session: the session whose login a credential proves and that a
	// broker trade names. Empty when the process names no session. With a socket it is empty
	// until WithSocketSession sets it.
	Session string
	// ReplyAddress is what a direct message names as source_session, so that replies reach the
	// sender. Empty when a message names none. Without a socket it is Session.
	ReplyAddress string
	// Socket is ENVOY_AGENT_SOCKET, empty when unset.
	Socket string
	// GoHarness is true when ENVOY_AGENT_SOCKET_KIND is go-harness.
	GoHarness bool
	// Harness is the nearest harness ancestor, empty when none was found or the ancestry was
	// not read.
	Harness Harness
	// HarnessPID is the process id of Harness.
	HarnessPID int
	// AncestryErr is why the ancestry could not be read; the session variables are then
	// trusted without a harness, in the order EnvoySessionVar, OhMyPiSessionVar,
	// ClaudeSessionVar, PodCodexVar, CodexThreadVar, DispatchVar.
	AncestryErr error
	// Reason says in one line what decided, naming variables but no value other than a session
	// id.
	Reason string
}

// Detect decides from the caller's environment and ancestry. With SocketVar set it reads no other
// variable than SocketKindVar and no ancestry.
func Detect(lookup Lookup, ancestry Ancestry) Detection {
	return Detection{}
}

// SessionID returns s lower-cased and true when s has the form of a session id: a UUID, 8-4-4-4-12
// hexadecimal digits in any case.
func SessionID(s string) (string, bool) {
	return "", false
}
