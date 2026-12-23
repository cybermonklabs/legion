package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Send is one send of a delivery's prompt (Conn.Prompt). One delivery can be sent more than once,
// after a restart or a lost transport, and the worker answers each send under its own id, the
// stream request id of that send: its delivery id, SendSeparator, and random text that never holds
// the separator.
type Send struct {
	Delivery string
	ID       string
}

// SendSeparator ends the delivery id a send's id begins with. No delivery id the daemon makes holds
// it: each is random text or an outbox row's `outbox:<row>`, alone or behind one of supervise's
// prefixes that end in a colon (relaunchTaskID, RetroWakeTaskID, updateTaskID).
const SendSeparator = "."

// NewSend is a send of delivery under a fresh id.
func NewSend(delivery string) Send {
	return Send{Delivery: delivery, ID: delivery + SendSeparator + rand.Text()}
}

// SendDelivery is the delivery a send's id names, or "" for an id that holds no separator: the id of
// every other request the stream sends is random text, which holds none. It splits at the last
// separator, the one NewSend put before its own suffix.
func SendDelivery(id string) string {
	at := strings.LastIndex(id, SendSeparator)
	if at < 0 {
		return ""
	}
	return id[:at]
}

// ErrPromptWritten marks a prompt whose frame was written but whose connection closed before an answer.
var ErrPromptWritten = errors.New("runtime: prompt written before connection closed")

// ErrPromptRefused is Oh My Pi answering a prompt frame with `success: false`. Prompt wraps it
// for a refusal and for nothing else, because the two failures are charged differently: an agent
// that refuses prompts spends its prompt budget (a worker that refused every prompt would
// otherwise be retried forever), while a prompt lost to the transport was never the agent's
// answer and is sent again at no charge. A refusal also carries the words Oh My Pi gave
// (RefusalReason), for the log, and the stream's refusal carries the outcome it minted from the
// code beside them (RefusalOutcome, stream.RefusedError), since one of them — a turn already
// running — is no refusal of the work. Which outcomes charge is supervise.Charges's alone.
var ErrPromptRefused = errors.New("runtime: the agent refused the prompt")

// ErrWorkerEventUnavailable is the daemon's store failing to record a prompt on the worker lane
// before the prompt is sent (supervise's Machine.startSend wraps it around the error the
// Deps.WorkerEvent hook gave, and around nothing else). Like a lost frame it is charged nothing
// (OutcomeWorkerEventUnavailable, supervise.Charges) — the record is the daemon's own, written
// before the prompt leaves, so the failure is no answer about this workspace or this agent — and
// the delivery waits for the next hello, sweep, turn end or ready. It is a sentinel of its own
// because, reported as a transport loss, it sends the operator to the cluster's wiring while the
// daemon's store is what failed.
var ErrWorkerEventUnavailable = errors.New("runtime: the prompt could not be recorded on the worker lane")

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
	// Prompt hands the agent a task and returns when Oh My Pi has acknowledged the frame — or
	// refused it, or the transport failed. Its errors are of three kinds, which the supervisor
	// tells apart (supervise's refused). A refusal wraps ErrPromptRefused. A reply deadline that
	// passes after the prompt frame was written wraps ErrPromptUnanswered beside its own cause
	// (ErrNoAnswer or the context's deadline), and a connection that closes after that write wraps
	// ErrPromptWritten beside its own cause: the frame was written, not known to be received, and
	// the agent may still run it. supervise's refused takes an ErrPromptWritten as a transport loss,
	// and only the worker lane records it apart, as `closed` (supervise's recordPromptResult). Every
	// other error is transport and wraps neither, a deadline or a close before the prompt frame is
	// written among them, such as a protocol negotiation's: an implementation wraps
	// ErrPromptUnanswered or ErrPromptWritten only once the frame is written.
	// The turn it may start is observed on the stream. The send's delivery id is the daemon's: an
	// agent that receives the same delivery twice answers it without starting a second turn. The
	// send's own id is the stream request id of this send, which the agent's answer to it names,
	// a refusal replayed on a later connection among them (Send): every prompt of a task carries
	// the task's one delivery id, so the send's id is what tells one send's answers from another's.
	Prompt(ctx context.Context, send Send, message string) error
	// GetState asks the agent what it is doing. The one field the daemon reads back is whether
	// a turn is in flight, which is how a restart tells a delivery already in progress from one
	// that never arrived.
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
	// ReadUnpushed has the agent's side read whether the workspace every role of read.Issue shares
	// holds the issue's unpushed work, for a project release about to delete the pod with its
	// disk. It runs no git and sends no commit. A shim that could not read the workspace, and
	// one too old to know the read, are each a refusal carrying its words (RefusalReason), never
	// an answer that nothing is unpushed; every other error is transport.
	ReadUnpushed(ctx context.Context, read UnpushedRead, timeout time.Duration) (UnpushedWork, error)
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
