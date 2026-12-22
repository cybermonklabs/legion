package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// S7 entry (INFRA-3570): the core decides, at each actual entry into a merge, which owner's
// sign-off the entry consumes and whether it opens the task's retro beside the merge (entry.go), and,
// from the move writer's observation of each entry, the ordered merge-forward work of the place
// entered (entry_merge_forward.go). The engine writes what it selects.

// SignOffMark is one owner's sign-off the record holds of a task's acceptance place
// (record.SignOffsOf), whatever its generation: the task, the acceptance place on its line as the
// core numbers it, the generation it was made at, its moment, and the reason a backfill could not
// prove it ("" for a proved mark).
type SignOffMark struct {
	Task       string
	Place      int64
	Generation int64
	SignedAt   core.Time
	Unproved   string
}

// SignOffCredit is what the merger's start an entry into a merge owes carries of the sign-off the
// entry consumed: Proved for a current proved mark (the start's supervise priority), or the
// Unproved reason of a current unproved mark (logged once after that start succeeds); the zero
// value for none, as for a stale mark, a take of a merge already made and a merge with no merger.
type SignOffCredit struct {
	Proved   bool
	Unproved string
}

// RetroBesideMerge is the retro of no phase an entry into Task's merge at Place opens beside the
// merge, of Generation, keyed by (issue, Generation, Task) (record.TaskRetroKey).
type RetroBesideMerge struct {
	Task       string
	Place      int64
	Generation int64
}

// EntryKind is the occurrence an EntryApplied names: a move (a core or table move), a first start,
// a restart from a stop, or the release of a task held before its retro.
type EntryKind string

const (
	EntryMove            EntryKind = "move"
	EntryFirstStart      EntryKind = "first_start"
	EntryRestartFromStop EntryKind = "restart_from_stop"
	EntryHeldRelease     EntryKind = "held_release"
)

// EntryApplied is the move writer's observation that Task stands at Place of the issue's
// Generation, entered by the occurrence Kind, sampled after the fact's starts (the §4 boundary of
// the S7 plan): a same-entry retry, a resend and a refused start that never reached the entry make
// none.
type EntryApplied struct {
	Generation int64
	Task       string
	Place      int64
	Kind       EntryKind
}

// EventEntryApplied is an entry's observation (EntryApplied), on which the core selects the
// merge-forward work of the place entered.
const EventEntryApplied EventKind = "entry_applied"

// NewEntryApplied is the observation e of an entry (EventEntryApplied).
func NewEntryApplied(at core.Time, e EntryApplied) Event {
	return Event{Kind: EventEntryApplied, At: at, Entry: e}
}

// EffectSignOffCredit has the runner carry Credit on the merger's start the same step owes Step's
// task at Step's place, or keep it with that start where its agent is busy.
const EffectSignOffCredit EffectKind = "sign_off_credit"

// EffectRetroBesideMerge has the runner open and give the retro Retro names, beside the merge the
// same step entered, after that entry's start.
const EffectRetroBesideMerge EffectKind = "retro_beside_merge"

// EffectMergeForward has the runner apply ForwardOps, in order, each operation on the exact pull
// request row it names.
const EffectMergeForward EffectKind = "merge_forward"

// MergeForwardOpKind names one merge-forward operation an entry selects.
type MergeForwardOpKind string

const (
	// ForwardDrop drops the row's merge forward and its forward read (the implementation step's).
	ForwardDrop MergeForwardOpKind = "drop"
	// ForwardWithdraw tells Role the row's ask is no longer its work and keeps the ask withdrawn.
	ForwardWithdraw MergeForwardOpKind = "withdraw"
	// ForwardAsk asks Role to merge the base forward onto Head at Phase, Own where the
	// implementation step's own agent is asked, for Why; an ask that is not Own also tells the
	// owner the checks-red notice.
	ForwardAsk MergeForwardOpKind = "ask"
	// ForwardHold holds Role, the worker the entry started, while the row's owed ask runs.
	ForwardHold MergeForwardOpKind = "hold"
	// ForwardReask sends the row's retained merger ask again to the merger claim's current launch.
	ForwardReask MergeForwardOpKind = "reask"
	// ForwardTell tells the owner the row's confirmed conflict, where no ask is owed.
	ForwardTell MergeForwardOpKind = "tell"
)

// MergeForwardOp is one operation of an entry's merge forward, on the exact pull request row Row
// at the head Head the core judged.
type MergeForwardOp struct {
	Kind  MergeForwardOpKind
	Row   PullRequestKey
	Head  string
	Role  string
	Phase Phase
	Own   bool
	Why   string
	// Recipient is the claim selected by the retained-ask read. ReplacedRole names the old
	// worker to withdraw when a new merger ask replaces its unwithdrawn ask at the same head.
	Recipient    string
	ReplacedRole string
}

// EntryWorkers are the moved task's workers at its effective phase under the two run views of the
// S7 plan §4: RunningRole over the issue's running steps alone (record.Issue.RunWorkerAt with no
// runs), LatestRunRole over the latest run of each place, open or ended (Store.Runs), HoldRole the
// worker a hold reaches in that latest-run view under the deployment ("" for none), and
// ImplementationRole the agent of the task's implementation step at that phase, whom a fresh ask
// away from merging asks.
type EntryWorkers struct {
	RunningRole        string
	LatestRunRole      string
	HoldRole           string
	ImplementationRole string
	// Claim identities let the core exclude holds on a worker asked to make the merge itself.
	HoldClaim           string
	AskedClaim          string
	ImplementationClaim string
	MergerClaim         string
}

// EntryReask is the merger claim's own run row an entry reads for a retained merger ask: Known
// where the claim's open run, else its latest run, else the claim task's first row applies; Task,
// that run's task, Left where that task left its plan, Effective its effective phase, Row its exact
// pull request selection (key, state, current head and stored ask, which can name an older head),
// and RunningRole the worker of that task at Effective under its latest stored runs.
type EntryReask struct {
	Known       bool
	Task        string
	Left        bool
	Effective   Phase
	Row         PullRequest
	RunningRole string
	// Recipient is the merger claim; AskedClaim is the claim of a different role on Row.
	// A different asked role can be reached only when the two claims are the same.
	Recipient  string
	AskedClaim string
}
