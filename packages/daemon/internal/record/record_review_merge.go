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
	// ReviewID identifies the GitHub review even on a second pull request that shares its head.
	ReviewID int64 `json:"reviewId,omitempty"`
	// Author is empty on a decision recorded without the GitHub login.
	Author string `json:"author,omitempty"`
	// PullRequest names the pull request the reviewer row's decision read at Head.
	PullRequest *StepPullRequest `json:"pullRequest,omitempty"`
}

// CarryReviewSource keeps the GitHub provenance when a caller updates a round's notice or handoff
// but has not replaced its decision.
func (d *ReviewDecision) CarryReviewSource(prior *ReviewDecision) {
	if d != nil && prior != nil && d.State == prior.State && d.Head == prior.Head &&
		d.Body == prior.Body && d.Person == prior.Person &&
		(d.ReviewID == 0 || d.ReviewID == prior.ReviewID) && (d.Author == "" || d.Author == prior.Author) {
		d.ReviewID, d.Author, d.PullRequest = prior.ReviewID, prior.Author, prior.PullRequest
	}
}

// PullRequestAt returns the recorded provenance for head, if the decision names it.
func (d *ReviewDecision) PullRequestAt(head string) *StepPullRequest {
	if d == nil || head == "" || d.Head != head {
		return nil
	}
	return d.PullRequest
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

// DirectReview is the newest review submitted on a pull request itself (PullRequest.DirectReview):
// its order, the head it is of, and the decision it writes, nil where GitHub dismissed it before
// its submission arrived.
type DirectReview struct {
	Order    ReviewOrder     `json:"order"`
	Head     string          `json:"head"`
	Decision *ReviewDecision `json:"decision,omitempty"`
}

// ReviewerReview holds a reviewer's submission and shared-head fences and the vote the current
// review entry took. A dismissal retires the vote without moving its fences back.
type ReviewerReview struct {
	Seen       ReviewOrder            `json:"seen"`
	Applied    ReviewOrder            `json:"applied"`
	CopiedHead string                 `json:"copiedHead,omitempty"`
	Fences     map[string]ReviewOrder `json:"fences,omitempty"`
	Direct     *DirectReview          `json:"direct,omitempty"`
	Decision   *ReviewDecision        `json:"decision,omitempty"`
	Entry      int64                  `json:"entry,omitempty"`
	Dismissed  bool                   `json:"dismissed,omitempty"`
}

// A wait lives on the merged pull request, not on its issue. Base can differ from the pull
// request's base because a merge can move the wait to another branch.
type StackedCheckWait struct {
	Issue  string
	Branch string
	After  time.Time
	Base   string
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
// (PullRequest.MergeForward). Role is the role asked: the role of the task's implementation step
// (the implementer on today's steps) before merging, and the merger in merging (workflow's
// mergeForward); Asked reads it. Phase is the phase the issue stood in when the
// daemon asked, and stays in. Why is the first of R0's reasons that held (dispatch://INFRA-4374
// R0, ConflictWhy). Own is whether the ask was made while the task stood at the implementation
// step itself (workflow's mergeForward): implementing on today's steps, or a step of the type
// implementation under another role's name, where the work the conflict needs already is. Such an
// ask sends no hold and no notice, tells its agent that its own assignment and its completion
// stand (MergeForwardMessage.MessageOf), and covers that step alone: once the task stands elsewhere
// at the same head, the ask is made again, with the hold and the notice. AskedAt is when the ask
// was written. Landed is the first new head that arrived after the ask, "" until one does; a
// stored key `reviewAsked` is read as nothing. Earlier is every merge forward that landed before
// this ask in the same stretch of work, oldest first: a later ask replaces the one the record
// holds, so when the head a merge left conflicts in its turn and is merged forward again, Earlier
// is what still names the head the first merge replaced (PullRequest.MergeForward says how long
// the stretch lasts). Withdrawn is whether the agent of the implementation step was told that the
// ask is no longer its work (workflow's MergeForwardWithdrawn): the merge of the head is owed to
// nobody then until a role is asked again. SentLaunch is the latest launch of the asked role's
// claim (intake.ClaimReady.Launch) a row of the ask was delivered to, 0 while none was; it is
// recorded only at a delivered end (workflow's MergeForwardAskEnded), and a delivery where the
// listener names no holder is credited to the launch the daemon read before the publish. The
// record keeps the latest of that launch and the launch the row was sent at. The ask is sent again
// to a later launch of that role while the merge of the head is still owed to it and no row of the
// ask is queued for it: at that launch's ready (workflow's askAgainAtLaunch); at the end of a row
// of the ask that did not reach it (workflow's MergeForwardAskEnded), since a claim that failed,
// that an operator stopped or whose agent reported its own exit takes no row of the ask queued
// after it ended; and, to the merger, at a move into merging (workflow's askMergerAtEntry), since
// a row of its ask that ended while the issue stood outside merging reached no launch. It is
// stored as the jsonb of pull_requests.merge_forward (migration 20261119003157), null for nil; the
// jsonb takes Earlier, Role, Withdrawn, SentLaunch and Checks with no migration of their own,
// and Own, which migration 20261205150818 marks on each ask recorded in implementing.
// It leaves each out while empty. scanPullRequest uses json.Unmarshal, so earlier releases ignore
// keys they do not know.
// Checks is the required checks that had no pass on the head when the ask was made, each once and
// sorted (classify.RequiredWithNoPass), for ConflictCheckNotGreen and empty for every other why.
type MergeForward struct {
	Head       string               `json:"head"`
	Base       string               `json:"base"`
	Role       claim.Role           `json:"role,omitempty"`
	Phase      phase.Phase          `json:"phase"`
	Own        bool                 `json:"own,omitempty"`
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
// of. Phase and Owner are the owner it is assigned to: the phase the task the pull request is read
// on stood at (workflow's conflictAt: the pull request's own task, the task that merges for a link
// of the issue, and the issue's standing, StandsAt, for a run with no plan rows) and the claim of
// the agent of that phase's role's step of that task (workflow's tellConfirmedConflict and
// taskWorker: the claim of that task's open run of the role, else the role's own token), or of the
// owning architect where the phase is the architect's or has no role.
// Delivered means a delivery credited a launch. A first publish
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
