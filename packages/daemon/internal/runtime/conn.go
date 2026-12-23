package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ErrPromptRefused is Oh My Pi answering a prompt frame with `success: false`. Prompt wraps it
// for a refusal and for nothing else, because the two failures are charged differently: an agent
// that refuses prompts spends its prompt budget (a worker that refused every prompt would
// otherwise be retried forever), while a prompt lost to the transport was never the agent's
// answer and is sent again at no charge. A refusal also carries the words Oh My Pi gave
// (RefusalReason), for the log, and the stream's refusal carries the outcome it minted from the
// code beside them (RefusalOutcome, stream.RefusedError), since one of them — a turn already
// running — is no refusal of the work. Which outcomes charge is supervise.Charges's alone.
var ErrPromptRefused = errors.New("runtime: the agent refused the prompt")

// ErrNoAnswer is a request whose reply did not arrive within that request's reply deadline. The
// deadline counts from the request's start, so it also covers the wait for the stream's writer and
// the write. A deadline that ends before the frame is written writes no frame. For most requests
// the deadline is the RPC timeout (worker_rpc_timeout_seconds), the bound the shipped client puts
// on a request (worker-rpc.ts:407-421). Two carry a longer one of their own: a compaction waits
// for the bound its caller passes (CompactTimeout), and a read of the workspace's work waits for
// the shim's own timeout plus the RPC timeout, the round trip. It is the transport's silence,
// which is no answer of either kind.
var ErrNoAnswer = errors.New("no answer on the worker stream within the request's reply deadline")

// ErrPromptUnanswered is a prompt whose frame the daemon wrote to the worker stream and whose
// reply did not come within its deadline. It says the frame was written, not that the agent
// received it. It is the one no-answer of a send that says a prompt frame went out: a protocol
// negotiation that times out comes before the prompt is written, and carries ErrNoAnswer or the
// context's error alone. Oh My Pi can hold a prompt it was handed and answer it only later — it
// parks a prompt that reaches it while a handoff runs until the handoff ends — so the prompt this
// names may still run.
var ErrPromptUnanswered = errors.New("the prompt was written and no answer came within its wait")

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

// UnpushedReadTimeout is how long the agent's side is given to read the issue's unpushed work
// for a project release (Conn.ReadUnpushed): jj reads, one of which snapshots the working copy;
// nothing is packed or pushed. It is the runtimes' budget for the request, not a setting. It is
// five minutes: the release's read runs in no sweep but inside the
// release's own bound, and a read that runs out of time is a read the shim refused, for which
// the release asks the pod's roles rather than taking the pod as one with nothing unpushed.
const UnpushedReadTimeout = 5 * time.Minute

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
// the agent to do something, and nothing more. The facts that come back — the acknowledgement,
// the turn starting, the turn ending, the connection closing — are events on the stream, never
// return values here (an acknowledged prompt is not a delivered one, and the difference is the
// whole of LEGION-10).
//
// The interface lives in this package so that the runtime, its fake, and the supervisor depend
// on these methods rather than on the stream's own struct.
type Conn interface {
	Prompt(ctx context.Context, deliveryID, message string) (request string, err error)
	GetState(ctx context.Context) (ConnState, error)
	Shutdown(ctx context.Context) error
	Compact(ctx context.Context, customInstructions string, bound time.Duration) error
	WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (WorkspaceWork, error)
	ReadUnpushed(ctx context.Context, read UnpushedRead, timeout time.Duration) (UnpushedWork, error)
	AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error
	AgentSecretsToken(ctx context.Context) (string, error)
	ModelTotals(ctx context.Context) (LaunchTotals, error)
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

// UnpushedRead is what a read of the unpushed work of the workspace every role of an issue shares
// tells the agent's side (Conn.ReadUnpushed), and from which the shim tells the issue's own work
// from another's: the issue, whether the record holds its pull request merged, and the session
// names its claims hold that a commit's `Omp-Session` trailer can carry, sorted, each once.
type UnpushedRead struct {
	Issue       string
	Merged      bool
	Sessions    []string
	MergedHeads []string
}

// UnpushedWork is the agent's side's read of the issue's unpushed work in the workspace every
// role of the issue shares (Conn.ReadUnpushed). Commits is how many commits of the issue's work no
// remote branch or tag holds (the shim's unpushedRevset); WorkingCopyChanged is whether the working
// copy of the role that read it holds a change. Nothing of the work itself is in it.
type UnpushedWork struct {
	Commits            int
	WorkingCopyChanged bool
}

// LaunchTotals is one read of a launch's model totals: the generation of the launch whose
// connection answered, and what its shim counted.
type LaunchTotals struct {
	Generation uint64
	Totals     shimwire.Totals
}
