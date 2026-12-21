package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ErrNoAnswer is a request whose reply did not arrive within that request's reply deadline. The
// deadline counts from the request's start, so it also covers the wait for the stream's writer and
// the write. A deadline that ends before the frame is written writes no frame. For most requests
// the deadline is the RPC timeout (worker_rpc_timeout_seconds), the bound the shipped client puts
// on a request (worker-rpc.ts:407-421). Two carry a longer one of their own: a compaction waits
// for the bound its caller passes (CompactTimeout), and a read of the workspace's work waits for
// the shim's own timeout plus the RPC timeout, the round trip. It is the transport's silence,
// which is no answer of either kind.
var ErrNoAnswer = errors.New("no answer on the worker stream within the request's reply deadline")

// RefusalReason is the words the agent refused with — Oh My Pi's `error` beside its
// `success: false` — read from the error in err's chain that carries them, or "" when none does.
// The stream's refusal carries them (stream.RefusedError), and so does the fake connection's.
func RefusalReason(err error) string {
	var refusal interface{ RefusalReason() string }
	if errors.As(err, &refusal) {
		return refusal.RefusalReason()
	}
	return ""
}

// ErrTokenRefused is the agent's shim answering AgentSecretsToken without a token: it could not
// read its projected token, or it was built before the request and Oh My Pi refused the frame as
// an unknown command. Asking the same shim again changes neither.
var ErrTokenRefused = errors.New("runtime: the shim did not read its projected token")

// CompactTimeout is how long Oh My Pi is given to shorten a session: the operation's own bound,
// not worker_rpc_timeout_seconds, because the handoff that shortens it is a model call over the
// whole transcript. Every other request on this interface is a frame the far side answers at once,
// or, for the read of the workspace's work, a few jj commands the shim runs within the timeout its
// caller passes (ErrNoAnswer). It is a constant rather than a setting: a compaction that cannot
// finish in this long is one the caller is told about rather than one the daemon waits longer for.
// Ten minutes is the ladder's own widest step (supervise's promptRetryMax), so a compaction never
// outlasts the wait the stuck claim is already in.
const CompactTimeout = 10 * time.Minute

// Conn is one agent's live connection, as everything above the transport sees it: a way to ask
// the agent's side to do something, and nothing more. A task reaches the agent over Envoy, never
// over this connection (supervise's Deps.Tasks), so nothing here hands the agent work. The facts
// that come back — the agent taking a task's card, a run starting and ending, the connection
// closing — are events on the stream, never return values here.
//
// The interface lives in this package so that the runtime, its fake, and the supervisor depend
// on these methods rather than on the stream's own struct.
type Conn interface {
	// GetState asks the agent what it is doing. The one field the daemon reads back is whether
	// a turn is in flight, which is how a claim the daemon holds working without having seen its
	// turn end learns that the turn is over (supervise's askTurnOver).
	GetState(ctx context.Context) (ConnState, error)
	// Shutdown asks the agent to end its own process — the graceful half of a stop.
	Shutdown(ctx context.Context) error
	// Compact asks Oh My Pi to shorten its session's context with a handoff, the document
	// written to customInstructions, and returns when it answers or bound runs out. It never
	// asks for Oh My Pi's `compact`, whose summary request Anthropic refuses for a long Claude
	// session (dispatch://INFRA-5798). Nil is a session shortened. A handoff Oh My Pi refused —
	// one asked for in a turn, a session with nothing to hand off, a model call that failed —
	// answered with no document, or answered with a result that is not an object, is a refusal
	// carrying the reason (RefusalReason), and the session is not reported shortened; every other
	// error is transport.
	Compact(ctx context.Context, customInstructions string, bound time.Duration) error
	// WorkspaceWork has the agent's side read whether the workspace every role of issue shares
	// holds work that no branch or tag on origin holds, within timeout, leaving out mergedHeads,
	// the final heads of the issue's merged pull requests, and their ancestors
	// (WorkspaceWorkReader). A frame with more heads than shimwire.MaxWorkspaceWorkMergedHeads, or
	// with a head that is not a commit id, is refused before it is sent
	// (shimwire.WorkspaceWork.Validate). The read snapshots the
	// working copy, as every jj command that reads it does: jj records an operation and, where
	// files changed, a new working-copy commit and the git ref jj keeps for it (refs/jj/keep). It
	// changes no file of the working copy, moves no bookmark and pushes nothing. A shim that
	// cannot read it refuses with its reason, which is a refusal that carries its words
	// (RefusalReason) and is a read that could not be made. A shim built before the read sends it
	// on to Oh My Pi, which refuses it as a command it does not know: that refusal is
	// ErrShimCannotReadWorkspace and carries Oh My Pi's words, and each later call on the same
	// connection answers it again at once and sends nothing. Neither is an answer of no work. A
	// shim built before the merged heads ignores them.
	WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (WorkspaceWork, error)
	// AgentSecretsEnrollment hands the agent's shim the secrets broker's enrollment id for its
	// process, which the shim keeps beside the key it generated.
	AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error
	// AgentSecretsToken asks the agent's shim to read its projected service-account token again
	// and returns it as the mount holds it now. A shim that cannot is ErrTokenRefused; every other
	// error is transport.
	AgentSecretsToken(ctx context.Context) (string, error)
	// ModelTotals reads what the agent's shim counted of its launch's calls, by model, since its
	// harness started. ctx bounds the whole read: its wait for the connection's writer, its write
	// and its wait for the answer. The transport's own write bound can end the write sooner. A
	// read of a shim that does not count fails at once.
	ModelTotals(ctx context.Context) (LaunchTotals, error)
	// Sequence is the order the connection was registered in: one registered later has a larger
	// sequence, so a caller can tell a connection newer than another.
	Sequence() uint64
}

// Conns is the directory of live connections, keyed by claim. A claim with no connection is not
// an error: a pane whose agent has not connected yet, or has gone away, is an ordinary state,
// and the caller's answer to it is to wait or to skip the graceful step.
type Conns interface {
	Conn(claim claim.Token) (Conn, bool)
}

// ConnState is the agent's answer to `get_state`, reduced to the one field the daemon acts on.
type ConnState struct {
	IsStreaming bool
}

// LaunchTotals is one read of a launch's model totals: the generation of the launch whose
// connection answered, and what its shim counted.
type LaunchTotals struct {
	Generation uint64
	Totals     shimwire.Totals
}
