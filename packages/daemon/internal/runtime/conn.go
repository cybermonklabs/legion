package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ErrPromptRefused is Oh My Pi answering a prompt frame with `success: false`. Prompt wraps it
// for a refusal and for nothing else, because the supervisor logs and handles the two failures
// apart: a refusal is the agent's answer, which says it is live, while a prompt lost to the
// transport was never the agent's answer. Neither is charged to the prompt budget, which only a
// prompt acknowledged and never answered spends. A refusal also carries the words Oh My Pi gave
// (RefusalReason), for the log, and the stream's refusal carries the outcome it minted from the
// code beside them (RefusalOutcome, stream.RefusedError), since one of them — a turn already
// running — is no refusal of the work.
var ErrPromptRefused = errors.New("runtime: the agent refused the prompt")

// ErrAdoptRefused is the agent's shim refusing AdoptWorkingCopy, or answering it with an answer
// the daemon could not act on (shimwire.AdoptWorkingCopyResult.Validate). A refusal (the shim's
// `ok: false`, or Oh My Pi's refusal of the command where an older shim forwards it) means the
// working copy could not be given the role's App identity. An answer the daemon could not act on,
// such as one naming more edits commits than the daemon takes, carries the daemon's check as its
// reason rather than the shim's words, whatever its `ok`. The causes of an `ok: false` include a
// jj wedged on a stale lock, a metaedit that failed, the shim's own command timeout, a wait for
// the workspace lock or for jj's working-copy lock that outlasted the adoption's budget, a wait for
// either lock that the shim's end cut off, a lock the shim could not take, a freshness check that
// could not read the working copy, an update of a stale working copy that failed, and a change
// that jj commands kept overwriting through each of its runs. AdoptWorkingCopy wraps it for these
// two kinds of answer and for nothing else, and the supervisor reads it as OutcomeAdoptionRefused.
// It is the far side's own answer about this workspace, so it says the worker is live and costs
// the claim no prompt budget: a relaunch would run the same jj on the same working copy. The task
// waits for the next send, and each refusal is counted on the pending task, so a claim waiting on
// a wedged working copy shows why on its record.
//
// What is not this, because it is no answer about the workspace: no answer within the request's
// reply deadline (ErrNoAnswer), a closed connection, a frame lost on the way — the prompt never
// reached the far side — a failure to mint the role's identity, which is ErrIdentityUnavailable
// below, and a failure of the daemon's store to read or write the issue's mark of its start at the
// branch, which is ErrBranchStartMarkUnavailable below.
//
// Every `ok: false` is this, the shim's own command timeout included, and the refusal's text is
// never read to decide: a jj wedged on a stale lock reports as that timeout, and that is the very
// fault the measured incident was.
var ErrAdoptRefused = errors.New("runtime: the shim refused to adopt the working copy")

// ErrStartAtRefused is the agent's shim answering StartAtBranch with `ok: false`: the working copy
// could not be started at the issue's branch. Its causes include a bookmark in conflict, a branch
// whose commit origin does not hold, a working copy that reaches work no bookmark and no tag
// holds, a fetch that failed, a jj that ran out of its time, a wait for the workspace lock that
// another adoption, workspace read or start at the branch of the workspace held past the start's
// budget (StartAtBranchTimeout; shim's lockWorkspace), a wait for that lock that the shim's end
// cut off, a lock the shim could not take, and a shim built before the start, whose Oh My Pi
// refuses the frame as an unknown command. The shim's refusal leaves the working copy where it
// was, though the start's fetch may have moved the branch's bookmark, and a refusal after the track
// step leaves a new local bookmark tracked at origin's commit. StartAtBranch wraps it for a
// refusal and for nothing else, and the supervisor reads it as OutcomeStartAtRefused. Like a
// refused adoption it is the far side's own answer about this workspace, so it says the worker is
// live: the send's site charges it nothing and asks supervise.Charges nothing, ends the claim's
// run of silent prompt failures, and counts it on the pending task as an answered failure
// (supervise's answeredFailure), whose count tells the issue's architect at the prompt-failure
// limit. The lock's wait clears by itself once the lock's holder ends, and what resolves each
// other cause is a person's or the owning architect's act on the bookmark or on the working copy's
// work, so the owning architect is also told of the refusal once per task, with the shim's words
// (supervise's tellStartRefused). The task waits for the next send, which tries the start again.
var ErrStartAtRefused = errors.New("runtime: the shim refused to start the working copy at the branch")

// ErrIdentityUnavailable is the daemon failing to mint the role's GitHub App identity for the
// working copy it is about to adopt: supervise's Machine.adopt wraps it around the error its
// Identity dep gave, and around nothing else. Like a lost frame it is charged nothing
// (OutcomeIdentityUnavailable) — the token is minted daemon-side, before any frame
// leaves, so the failure is no answer about this workspace or this agent — and the delivery waits
// for the next hello, sweep, turn end or ready.
//
// It is a sentinel of its own rather than one more unnamed uncharged failure because the
// supervisor's log is where an operator diagnoses a send that never lands, and these two are
// diagnosed in different places: a frame lost on the way is the cluster's wiring, while this is
// an outage of the GitHub App, which no amount of looking at the network shows. Reported as a
// transport loss, it sends that operator to the wrong side of the daemon.
var ErrIdentityUnavailable = errors.New("runtime: the role's GitHub App identity could not be minted")

// ErrBranchStartMarkUnavailable is the daemon's store failing to read or to write the issue's mark
// that its generation's start of the working copy at the branch ran (supervise's Deps.BranchStarted
// and Deps.MarkBranchStarted): supervise's Machine.branchStarted and Machine.markBranchStarted wrap
// it around the error each hook gave, and around nothing else. Like a lost frame and an identity
// the daemon could not mint, it is no answer of the far side — the mark is the daemon's own record,
// read before the start and written after it, before the adoption and the prompt, so the failure
// is no answer about this workspace or this agent — and it is handled as they are
// (OutcomeBranchStartMarkUnavailable): charged nothing, counted on no task as an answered failure,
// ending no run of silent prompt failures, and sent again at once on a hello that came while the
// send was out, else at the next hello, sweep, turn end or ready.
//
// It is a sentinel of its own for the reason ErrIdentityUnavailable is: reported as a transport
// loss, it sends the operator to the cluster's wiring while the daemon's store is what failed.
var ErrBranchStartMarkUnavailable = errors.New("runtime: the issue's mark of its start at the branch could not be read or written")

// ErrNoAnswer is a request whose reply did not arrive within that request's reply deadline. The
// deadline counts from the request's start, so it also covers the wait for the stream's writer and
// the write. A deadline that ends before the frame is written writes no frame. For most requests
// the deadline is the RPC timeout (worker_rpc_timeout_seconds), the bound the shipped client puts
// on a request (worker-rpc.ts:407-421). Four carry a longer one of their own: a compaction waits
// for the bound its caller passes (CompactTimeout), and an adoption of the working copy, a read of
// the workspace's work and a start of the working copy at the issue's branch wait for the shim's
// own timeout plus the RPC timeout, the round trip. It is the transport's silence, which is no
// answer of either kind.
var ErrNoAnswer = errors.New("no answer on the worker stream within the request's reply deadline")

// ErrPromptUnanswered is a prompt whose frame the daemon wrote to the worker stream and whose
// reply did not come within its deadline. It says the frame was written, not that the agent
// received it. It is the one no-answer of a send that says a prompt frame went out: an adoption,
// an identity mint or a protocol negotiation that times out comes before the prompt is written,
// and carries ErrNoAnswer or the context's error alone. Oh My Pi can hold a prompt it was handed
// and answer it only later — it parks a prompt that reaches it while a handoff runs until the
// handoff ends — so the prompt this names may still run.
var ErrPromptUnanswered = errors.New("the prompt was written and no answer came within its wait")

// RefusalReason is the words the agent refused with — Oh My Pi's `error` beside its
// `success: false`, or for an adoption answer the daemon could not act on the daemon's check —
// read from the error in err's chain that carries them, or "" when none does.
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
// or, for the adoption of the working copy, the read of the workspace's work and the start of the
// working copy at the issue's branch, a few jj commands the shim runs within the timeout its caller
// passes (ErrNoAnswer). It is a constant rather than a setting: a compaction that cannot finish in
// this long is one the caller is told about rather than one the daemon waits longer for. Ten
// minutes is the ladder's own widest step (supervise's promptRetryMax), so a compaction never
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
	// (ErrNoAnswer or the context's deadline): the frame was written, not known to be received,
	// and the agent may still run it. Every other error is transport and wraps neither, a deadline
	// that passes before the prompt frame is written among them, such as a protocol
	// negotiation's: an implementation wraps ErrPromptUnanswered only once the frame is written.
	// The turn it may start is observed on the stream. The delivery id is the daemon's: an agent
	// that receives the same id twice answers it without starting a second turn. It answers the
	// request id the prompt frame was built with, "" where it built none: every prompt of a task
	// carries the task's one delivery id, so the request id is what tells one send's answers from
	// another's (a late refusal names it).
	Prompt(ctx context.Context, deliveryID, message string) (request string, err error)
	// GetState asks the agent what it is doing. The one field the daemon reads back is whether
	// a turn is in flight, which is how a restart tells a delivery already in progress from one
	// that never arrived.
	GetState(ctx context.Context) (ConnState, error)
	// Shutdown asks the agent to end its own process — the graceful half of a stop.
	Shutdown(ctx context.Context) error
	// AdoptWorkingCopy makes the agent's side set the author of the working copy of the task
	// whose branch is branch ("" for the issue's own), for a workspace the daemon cannot reach
	// itself. It answers what the agent's side said of the adoption beside the error (Adoption): a
	// refusal names the commits a stale working copy's update left its edits in, as an adoption
	// that succeeded does. The daemon sends the branch of the delivery's task
	// (supervise.Delivery.Branch), and the shim adopts the issue's own working copy for "" and the
	// issue's branch, makes or brings up to date the working copy of a task's own branch beside it
	// and adopts there, and refuses a branch of another issue (internal/shim's adoptionDir,
	// shimwire.AdoptWorkingCopy).
	AdoptWorkingCopy(ctx context.Context, id GitIdentity, branch string, timeout time.Duration) (Adoption, error)
	// StartAtBranch makes the agent's side start the working copy of its workspace at the
	// issue's branch, within timeout, and answers what it did (Runtime.StartAtBranch).
	StartAtBranch(ctx context.Context, at StartAt, timeout time.Duration) (StartedAt, error)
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
