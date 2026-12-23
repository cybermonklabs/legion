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
type ReviewDecision struct {
	State          string      `json:"state"`
	Body           string      `json:"body,omitempty"`
	Head           string      `json:"head,omitempty"`
	Refused        string      `json:"refused,omitempty"`
	ToldStuckHead  string      `json:"toldStuckHead,omitempty"`
	ToldStuckState MergeState  `json:"toldStuckState,omitempty"`
	ToldStuck      []StuckTold `json:"toldStuck,omitempty"`
	Person         bool        `json:"person,omitempty"`
	// ReviewID identifies the GitHub review even on a second pull request that shares its head.
	ReviewID int64 `json:"reviewId,omitempty"`
	// PullRequest names the pull request the reviewer row's decision read at Head.
	PullRequest *StepPullRequest `json:"pullRequest,omitempty"`
}

// CarryReviewSource keeps the GitHub provenance when a caller updates a round's notice or handoff
// but has not replaced its decision.
func (d *ReviewDecision) CarryReviewSource(prior *ReviewDecision) {
	if d != nil && prior != nil && d.State == prior.State && d.Head == prior.Head &&
		d.Body == prior.Body && d.Person == prior.Person {
		d.ReviewID, d.PullRequest = prior.ReviewID, prior.PullRequest
	}
}

// PullRequestAt returns the recorded provenance for head, if the decision names it.
func (d *ReviewDecision) PullRequestAt(head string) *StepPullRequest {
	if d == nil || head == "" || d.Head != head {
		return nil
	}
	return d.PullRequest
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
