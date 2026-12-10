package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// ReviewDecision is what one review decided: its state (changes_requested or approved), its body,
// handed to the next implementer, the head it was written on, whose code an approval approves,
// and whether a person wrote it.
//
// Person is whether the review came from an account with write access to the repository rather
// than from the reviewer's own session of the review App (workflow's DecidesRound), which are the
// only two kinds of review that decide a round. A person's approval ends the round only once the
// reviewer has completed it (workflow's reviewRound), since an agent can submit an approval on a
// person's account and nothing in the review says so. A decision an older daemon wrote holds no
// Person, and its approval ends the round as every approval did before.
//
// ToldStuckHead and ToldStuckState are the daemon's own mark beside it rather than anything the
// review said: the head and GitHub's merge state an approval of this decision was last reported
// stuck on, in the review-stuck notice an approval GitHub will not merge from writes (workflow's
// settleRound, stuckMergeState), which the state build shows. ToldStuck is every finding already
// told for ToldStuckHead: a state, or what held the head beside its state (a StuckHold). Together
// they make that notice once for each head and finding rather than once for each fact or for each
// turn findings take: GitHub answers one head `blocked`, then `unknown` while it recomputes, then
// `blocked` again, and a head held on a review request is held on a null `mergeable` for a while
// after each push to its base, then on the review request again - and the mark is the only thing
// that survives the answers in between. A mark that kept only the last finding would tell each
// finding again every time another came between. A decision an earlier release marked carries no
// list, and its ToldStuckState stands as the one finding told, for the check and for the next
// append alike (workflow's toldFindings), so the upgrade forgets no finding. They live with
// the decision because the notice is of the approval this decision is: a review that decides the
// round afresh replaces the decision and the mark with it, and the next head the new approval
// sticks on is told in its turn. Empty until a notice goes out.
//
// Refused is the daemon's explanation when a decision row holds no decision:
// why the daemon set aside a review that would otherwise have decided the round (workflow's
// refusesRound), which is what the stuck notice of a round nothing decided names
// (workflow's undecidedReason). It is written only on a row that holds no deciding decision -
// State empty - so a refusal that follows an approval cannot erase it, and the clear every entry
// into a phase makes of the role's row (workflow's clearHandoff) takes it with the decision, so
// no round inherits the refusal of the round before it. The decision column is jsonb, so a row
// an older daemon wrote simply has none.
// DeferredStuck likewise belongs to a row with no decision. It waits for a decisive read
// after a technical handoff, or for the entry sweep to reach its deadline.
type ReviewDecision struct {
	State          string               `json:"state"`
	Body           string               `json:"body,omitempty"`
	Head           string               `json:"head,omitempty"`
	Refused        string               `json:"refused,omitempty"`
	ToldStuckHead  string               `json:"toldStuckHead,omitempty"`
	ToldStuckState MergeState           `json:"toldStuckState,omitempty"`
	ToldStuck      []StuckTold          `json:"toldStuck,omitempty"`
	Person         bool                 `json:"person,omitempty"`
	DeferredStuck  *DeferredReviewStuck `json:"deferredStuck,omitempty"`
}

// DeferredReviewStuck identifies the completed handoff whose undecided-round notice is waiting
// for GitHub. The phase entry clears the decision and this wait together.
type DeferredReviewStuck struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Head           string `json:"head"`
	HandoffRecord  string `json:"handoffRecord"`
	HandoffVersion int    `json:"handoffVersion"`
}

// StuckTold is one finding a review-stuck notice told for a head (ReviewDecision.ToldStuck): what
// held the head when GitHub's merge state was beside a hold, or else the state itself.
type StuckTold struct {
	State MergeState `json:"state,omitempty"`
	Hold  StuckHold  `json:"hold,omitempty"`
}

// StuckHold is what holds a head GitHub answers `blocked` or `unknown` for, when the daemon can read
// it (classify.MergeOutcome.Hold): a finding of its own, whatever state GitHub gives beside it.
type StuckHold string

// The holds a review-stuck notice names: GitHub has not computed whether the head merges
// (`mergeable` null), or it holds a review request open on the pull request.
const (
	StuckHoldMergeableNull   StuckHold = "mergeable-null"
	StuckHoldReviewRequested StuckHold = "review-requested"
)

// ReviewOrder is where a review falls among the pull request's reviews: when it was submitted, then
// GitHub's review id. The id alone is not enough, since GitHub assigns it when a review is created
// and a draft keeps it when it is submitted later. SubmittedAt is zero for a review a listener that
// predates submitted_at carried, one whose time could not be read, and every mark recorded before
// the field. Among reviews that all carry a time the order does not depend on delivery; with an
// untimed review in play it is not transitive, so the outcome can depend on the order reviews are
// delivered in. No stored mark can recover a time it never had. The order decides a round only
// among reviews that arrive before it ends (workflow's review).
type ReviewOrder struct {
	SubmittedAt time.Time
	ID          int64
}

// After is whether o was submitted after other. Submission times decide when both reviews have one
// and they differ; otherwise the ids do, so a review without a time is ordered by id against any
// other, rather than losing to every review that has one.
func (o ReviewOrder) After(other ReviewOrder) bool {
	if !o.SubmittedAt.IsZero() && !other.SubmittedAt.IsZero() && !o.SubmittedAt.Equal(other.SubmittedAt) {
		return o.SubmittedAt.After(other.SubmittedAt)
	}
	return o.ID > other.ID
}

// StackedCheckWait is a close whose check waits for the queried branch to merge after After, and
// the branch of the pull request of Issue that holds the wait, the row SetStackedCheckWait writes.
type StackedCheckWait struct {
	Issue  string
	Branch string
	After  time.Time
}

// ConflictRead is a first CONFLICTING read of a pull request's head (PullRequest.ConflictRead):
// the head GitHub answered about, the base branch it answered against, and when that read was
// made. Base is the branch's name, the one the read named (intake.PullRequestMergeability.Base)
// or else the recorded PullRequest.Base, and never a commit: GitHub's base.sha does not name the
// base commit its mergeability was computed against, and a conflict with a newer base is still a
// conflict, so a push to the base between the two reads does not start the two reads again. It
// is stored as the jsonb of pull_requests.conflict_read (migration 20261119003157), null for nil.
type ConflictRead struct {
	Head string    `json:"head"`
	Base string    `json:"base"`
	At   time.Time `json:"at"`
}

// MergeForward is the daemon's ask that a role merge Base forward onto Head
// (PullRequest.MergeForward). Role is the role asked: the implementer before merging, and the
// merger in merging (MergeForwardAsker, cybermonklabs/legion#4979); Asked reads it. Phase is the phase
// the issue stood in when the daemon asked, and stays in. Why is the first of R0's reasons that
// held (ConflictWhy). Checks is the required checks that had no pass on
// the head when the ask was made, each once and sorted (classify.RequiredWithNoPass), for why
// ConflictCheckNotGreen, and empty for every other why; the ask and the hold name them
// (MergeForwardMessage.Checks). AskedAt is when the ask was written. Landed is the
// first new head that arrived after the ask, "" until one does; a stored key `reviewAsked` is read
// as nothing. Earlier is every merge forward that landed
// before this ask in the same stretch of work, oldest first: a later ask replaces the one the
// record holds, so when the head a merge left conflicts in its turn and is merged forward again,
// Earlier is what still names the head the first merge replaced (PullRequest.MergeForward says how
// long the stretch lasts).
// Withdrawn is whether the implementer was told that the ask is no longer its work (workflow's
// MergeForwardWithdrawn): the merge of the head is owed to nobody then until a role is asked
// again. SentLaunch is the latest launch of the asked role's claim (intake.ClaimReady.Launch) a
// row of the ask was delivered to, 0 while none was; it is recorded only at a delivered end
// (workflow's MergeForwardAskEnded), and a delivery where the listener names no holder is credited
// to the launch the daemon read before the publish. The record keeps the latest of that launch and
// the launch the row was sent at. The ask is sent again to a later launch of that role while
// the merge of the head is still owed to it and no row of the ask is queued for it: at that
// launch's ready (workflow's askAgainAtLaunch); at the end of a row of the ask that did not reach
// it (workflow's MergeForwardAskEnded), since a claim that failed, that an operator stopped or
// whose agent reported its own exit takes no row of the ask queued after it ended; and, to the
// merger, at a move into merging (workflow's askMergerAtEntry), since a row of its ask that ended
// while the issue stood outside merging reached no launch. It is
// stored as the jsonb of pull_requests.merge_forward (migration
// 20261119003157), null for nil;
// the jsonb takes Earlier, Role, Withdrawn, SentLaunch and Checks with no migration of their own,
// and leaves each out while it is empty. scanPullRequest reads the jsonb with json.Unmarshal,
// which refuses no key it does not know, so a release before them reads the jsonb without them.
type MergeForward struct {
	Head       string               `json:"head"`
	Base       string               `json:"base"`
	Role       claim.Role           `json:"role,omitempty"`
	Phase      phase.Phase          `json:"phase"`
	Why        ConflictWhy          `json:"why"`
	Checks     []string             `json:"checks,omitempty"`
	AskedAt    time.Time            `json:"askedAt"`
	Landed     string               `json:"landed,omitempty"`
	Earlier    []LandedMergeForward `json:"earlier,omitempty"`
	Withdrawn  bool                 `json:"withdrawn,omitempty"`
	SentLaunch uint64               `json:"sentLaunch,omitempty"`
}

// Asked is the role the ask names: Role, or the implementer for an ask that names none, which a
// daemon before cybermonklabs/legion#4979 wrote, since it asked the implementer in every phase. So an
// implementer that daemon asked in merging still merges after the upgrade, and the merger is asked
// only by a new act (workflow's mergeForward).
func (m MergeForward) Asked() claim.Role {
	if m.Role == "" {
		return claim.RoleImplementer
	}
	return m.Role
}

// LandedMergeForward is a merge forward that landed before the ask the record holds
// (MergeForward.Earlier): Head is the head it was asked of, the one its merge replaced, and
// Landed the head the merge left.
type LandedMergeForward struct {
	Head   string `json:"head"`
	Landed string `json:"landed"`
}

// ConflictNoticeState is the notice of a confirmed conflict the record keeps
// (PullRequest.ConflictNotice). Head and Generation are the head and the issue generation it is
// of. Phase and Owner are the owner it is assigned to: the phase the issue stood at (StandsAt)
// and the claim token of that phase's role, or of the owning architect where the phase is the
// architect's or has no role. Delivered means a delivery credited a launch. A first publish
// with no named holder credits none, so the notice can be retried or passed to the next owner.
// Once a launch is credited, no other phase owner is assigned the notice. SentLaunch is the
// latest credited launch (workflow's launchReached), or 0 if none is known. A later launch
// can receive the notice once (workflow's tellConflictAgain). The state is stored as
// pull_requests.conflict_notice (migration 20261129140936), null for nil.
type ConflictNoticeState struct {
	Head       string      `json:"head"`
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Owner      claim.Token `json:"owner"`
	Delivered  bool        `json:"delivered,omitempty"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

// ConflictWhy is one of the reasons R0 acts on a confirmed conflict for (dispatch://INFRA-4374
// R0, classify.ConflictNeedsMerge, which reads them in this order), as the one word the daemon
// records the act's reason in (MergeForward.Why, MergeForwardMessage.Why) and logs it under. It is
// a string, so the JSON of a record or a row that carries one is the word itself. They are
// declared here, and classify's names are these, because record is what both the decision and
// the message that states it import.
type ConflictWhy string

const (
	// ConflictMergeNext: the issue stands in merging, or is held from it. A conflict where the
	// merge comes next before merging - retro, or accepting where no step of the task follows the
	// acceptance (classify.MergeComesNext) - waits for merging, where the merger merges the base
	// forward (cybermonklabs/legion#4979).
	ConflictMergeNext ConflictWhy = "merge-next"
	// ConflictRulesUnread: the daemon could not read the base branch's rules.
	ConflictRulesUnread ConflictWhy = "base-rules-unread"
	// ConflictRequiresCurrent: a ruleset of the base requires a pull request to be current with it.
	ConflictRequiresCurrent ConflictWhy = "base-requires-current"
	// ConflictCheckNotGreen: a required check was not green. After a technical review, it
	// means the required check has no result at the head. Where the base's rules decide, it is
	// answered only while no check of the head is running (classify.ConflictNeedsMerge), and the
	// ask names each required check with no pass on the head (MergeForwardMessage.Checks).
	ConflictCheckNotGreen ConflictWhy = "required-check-not-green"
)

// MergeForwardAsker is the role the daemon asks to merge the base forward while the issue stands
// in at (cybermonklabs/legion#4979): the merger in merging, where the merge is its own work, and
// the implementer in every earlier phase where a merge forward stands (classify.MergeForwardStands:
// the task at the implementer's place, or a place after it on the task's line). The ask's row goes to it
// (MergeForwardMessage), and the record's ask keeps it (MergeForward.Role).
func MergeForwardAsker(at phase.Phase) claim.Role {
	if at == phase.Merging {
		return claim.RoleMerger
	}
	return claim.RoleImplementer
}

// BaseRules is what the daemon read of the rules a pull request's base branch holds for its
// required status checks, on a read that found the head conflicting with that base
// (intake.PullRequestMergeability.Rules). It is what R0 decides a confirmed conflict on
// (dispatch://INFRA-4374 R0, classify.ConflictNeedsMerge): a base that requires a check which has
// not passed on the head, or that requires a pull request to be current with it, is a base the
// head cannot merge into until the base is merged forward. A head that conflicts with its base can
// still have checks running, and a merge pushed onto it cancels them, so a required check with no
// pass asks for the merge only once the read shows no check of the head running
// (HeadChecksRunning).
//
// Required is every required status-check context, each once and sorted: the contexts of each
// `required_status_checks` rule the base's rulesets apply, then a classic protection rule's
// `contexts` and `checks[].context`. Strict is whether a ruleset's rule sets
// `strict_required_status_checks_policy`; a classic rule is read as not strict, since the answer
// the daemon can read of it carries no such field, so its required contexts decide as a
// ruleset's do. Unread is "" when the read answered, and otherwise why it failed (the HTTP status
// or the error), which R0 reads as rules it cannot tell anything from. GitHub's 403 whose message
// contains `make this repository public to enable this feature` is no failure: it is the answer
// of a plan that holds neither rulesets nor classic protection, so it reads as no rules (Required
// empty, Unread "").
type BaseRules struct {
	Required []string
	Strict   bool
	Unread   string
}

// HeadRun is a pull request's head run (PullRequest.Run): Anchor, the judgement before the run's
// first step; Pushes, the anchor's pushes and every push recorded since, in delivery
// order, less those the record's bound let go; Names, the moves synchronizes that moved no head
// named while the run was open (classify.NameMove), less those an arrival spent; and Steps, in the
// order they were applied. Replaying the steps from the anchor with every push and every named
// move gives the judgement the facts would have given had every push and synchronize arrived
// before every head (classify.ApplyPush).
type HeadRun struct {
	Anchor Judgement        `json:"anchor"`
	Pushes []ClassifiedPush `json:"pushes"`
	Names  []Named          `json:"names,omitempty"`
	// Since is GitHub's clock of the anchor's head (PullRequest.HeadUpdatedAt when the run opened),
	// zero when unknown: a named move older than it is no arrival's of the run.
	Since time.Time `json:"since,omitzero"`
	// Settled is what the pull request remembered of its settled heads at the anchor
	// (PullRequest.SettledHeads), which the replay starts from: each settlement among the steps is
	// then weighed against what was settled before it, as it was when it arrived, never against a
	// later step of the same run. The pull request's own SettledHeads holds every step already, and
	// against it a step that was not stale when it arrived can be: one newer for some check names
	// and older for others than a later step, or one newer for its statuses alone. Such a step
	// shows a head again after its fence was reset (classify's settle) when it arrives, and would
	// show nothing in the replay.
	//
	// The head_run column's JSON leaves it out: the store keeps it in pull_request_settled_heads as
	// the rows of kind head_run, beside the pull request's own, and the whole reads of a pull
	// request (PullRequest.SettledHeads names them) load it while a run is open. A daemon of the
	// release before the table writes the run and never those rows, so after a roll forward an open
	// run reads the rows this release last wrote: those of the run open at the rollback, a memory
	// no newer than a later run's anchor, which fences no more than that anchor's would; or none,
	// where no run was open then, and the replay starts from nothing remembered.
	Settled []Settlement `json:"-"`
	Steps   []RunStep    `json:"steps"`
}

// Named is a move a synchronize named without moving the head: the move from Before to SHA, made by
// the push of Sender, at At by GitHub's clock (the pull request's updated_at).
type Named struct {
	Before string    `json:"before"`
	SHA    string    `json:"sha"`
	Sender string    `json:"sender"`
	At     time.Time `json:"at,omitzero"`
}

// Judgement is the part of a pull request a head run replays: its head, its CI settlement, the
// moves it has made, and GitHub's verdict on merging the head it stood at with the time that
// verdict was read.
//
// The verdict is the anchor's alone to give back, and only to a record that holds none: a move no
// push links yet takes the verdict with it (classify's advance), and the push that links the move
// replays the run, which is where a verdict the move turns out to have carried comes back. A read
// of GitHub made while the run was open answers for the head the run has reached, which is newer
// than the anchor's, so it stands and the anchor's is dropped (classify's withJudgement). A run
// recorded before these fields carries no verdict, and gives none back.
type Judgement struct {
	HeadSHA     string       `json:"headSha"`
	CheckedHead string       `json:"checkedHead,omitempty"`
	Failing     []string     `json:"failing"`
	Cancelled   []string     `json:"cancelled"`
	CheckRuns   []AttemptRun `json:"checkRuns"`
	Generation  int64        `json:"generation,omitempty"`
	Snapshot    string       `json:"snapshot,omitempty"`
	// omitempty, so a run anchored before the field reads as it did, and one anchored on a record
	// that keeps no status writes the same bytes as before it.
	Statuses     []CommitStatus `json:"statuses,omitempty"`
	Moves        []Move         `json:"moves,omitempty"`
	Mergeability Mergeability   `json:"mergeability,omitempty"`
	MergeState   MergeState     `json:"mergeState,omitempty"`
	// omitempty and omitzero, so a run anchored before any of these fields reads as it did, and a
	// nil count, no read of it, stays nil (PullRequest.ReviewsRequested, HeadChecks, the null reads
	// and EvidenceReadAt).
	ReviewsRequested   *int       `json:"reviewsRequested,omitempty"`
	HeadChecks         HeadChecks `json:"headChecks,omitempty"`
	NullMergeableReads int        `json:"nullMergeableReads,omitempty"`
	NullMergeableSince time.Time  `json:"nullMergeableSince,omitzero"`
	EvidenceReadAt     time.Time  `json:"evidenceReadAt,omitzero"`
	// omitzero, as HeadRun.Since and Named.At are: omitempty leaves a zero time in the JSON. A run
	// anchored before any read answered carries none, and so does one anchored before migration
	// 20261112070503 (PullRequest.StateReadAt says what that means).
	StateReadAt time.Time `json:"stateReadAt,omitzero"`
}

// Move is a move from the head Before to the head SHA, which a push with the same two heads makes.
// Pushed is whether that push is recorded: the move was made by it, it arrived after the move and
// the move spent it, or a chain of several recorded pushes made the move, for which GitHub sends no
// push of its own. Repeats are the pushes of the same two heads that arrived once the move was
// pushed, oldest first and at most 16: each is the push delivered again or the branch moving
// between the two heads again, which only a head's next arrival by that move tells apart.
// An arrival takes one of them for its push only through the head its synchronize says it moved
// from: its sender's when the synchronize names its sender, the oldest otherwise
// (classify.arrivalPushes). A move recorded before these fields existed reads as not
// pushed, with no repeats, so the next push of its two heads is taken as its own, as every such
// push was before.
type Move struct {
	Before  string           `json:"before"`
	SHA     string           `json:"sha"`
	Pushed  bool             `json:"pushed,omitempty"`
	Repeats []ClassifiedPush `json:"repeats,omitempty"`
}

// RunStep is one fact a head run replays: exactly one of a head's arrival (Head, with Before the
// head its synchronize says the branch moved from and Sender the account whose push moved it, each
// empty when the fact named none, and SyncedAt GitHub's clock of the synchronize), a CI settlement
// (Settlement), or a reopen, which starts the CI settlement afresh (Reopened). A step stored
// before Before, Sender or SyncedAt existed reads as naming none, and one a daemon before
// dispatch://INFRA-714 wrote for a read of what the base branch required, for the clearing of the
// head its workflow runs were read at, or for the arrival clock of a head whose red was held,
// reads as a step that replays as nothing: no required set and no held red is left to replay
// (classify.applyStep).
type RunStep struct {
	Head       string      `json:"head,omitempty"`
	Before     string      `json:"before,omitempty"`
	Sender     string      `json:"sender,omitempty"`
	SyncedAt   time.Time   `json:"syncedAt,omitzero"`
	Settlement *Settlement `json:"settlement,omitempty"`
	Reopened   bool        `json:"reopened,omitempty"`
}

// Settlement is a CI settlement of Head, in one of two uses. As a step of a head run (RunStep) it
// is one settlement as the listener reported it (classify.SettlementFor): Statuses are the commit
// statuses it named, in context order and with no stamp of their own (CommitStatus.Head);
// omitempty, so a step stored before the field reads as naming none, and a step of a settlement
// that names none is the same bytes as before it.
//
// As an entry of what a pull request remembers of its settled heads (PullRequest.SettledHeads,
// HeadRun.Settled) it is Head's check fence as the last settlement applied on it left it, the merge
// of every settlement applied on the head rather than one report of the listener's: CheckRuns is
// the run of highest id of each check name, stamped with the head and what it concluded; Failing
// and Cancelled are the names that came to failed and to cancelled, a check GitHub started no run
// of among them; Generation and Snapshot number the settlement in the listener's record; and
// Statuses is the status of latest created_at of each context, stamped with the head. CheckRuns
// is never nil on such an entry: a fence a settlement applied to holds a list
// (classify.ApplySettlement), and a nil one would read as a head never settled. The store keeps
// such an entry in a row of its own rather than as this JSON (settled_heads.go), and reads it back
// as it was put.
type Settlement struct {
	Head       string         `json:"head"`
	CheckRuns  []AttemptRun   `json:"checkRuns"`
	Generation int64          `json:"generation"`
	Snapshot   string         `json:"snapshot"`
	Failing    []string       `json:"failing"`
	Cancelled  []string       `json:"cancelled"`
	Statuses   []CommitStatus `json:"statuses,omitempty"`
}
