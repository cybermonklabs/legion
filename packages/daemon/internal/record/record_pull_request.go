package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

type PullRequest struct {
	Issue string

	Task string

	Linked bool
	Repo   string
	Number int
	Branch string

	Base string
	// BaseMoved is the commit the last applied push onto Base reported. It marks the
	// merge state due for a read, and applying a read clears it.
	BaseMoved string
	HeadSHA   string
	// reopened, synchronize, a same-head edit or closed; one with no clock never lowers it): an older one is a late

	HeadUpdatedAt time.Time

	Draft bool

	DraftAt time.Time

	DraftChangedAt time.Time

	CheckedHead string

	Failing    []string
	Cancelled  []string
	CheckRuns  []AttemptRun
	Generation int64
	Snapshot   string

	Statuses []CommitStatus

	SettledHeads []Settlement

	readBy string

	Pushes []ClassifiedPush

	Moves []Move

	Run *HeadRun

	ReviewSeen ReviewOrder

	DismissedReviewIDs []int64

	ReviewApplied ReviewOrder

	ReviewAppliedHead string

	ReviewFences map[string]ReviewOrder

	DirectReview *DirectReview

	ReviewDecision *ReviewDecision
	State          PullRequestState

	Mergeability Mergeability

	MergeState MergeState

	ReviewsRequested *int

	HeadChecks HeadChecks

	NullMergeableReads int
	NullMergeableSince time.Time

	EvidenceReadAt time.Time
	// StateReadAt is when the daemon received its last merge-state answer about this head.

	// answered otherwise since. A confirming read advances the timestamp too; it records
	// when the answer arrived, not when its contents last changed. A fact with no read time
	// does not change this stamp and is not dropped for its time.
	// What clears it, with MergeState and Mergeability: moving or reopening the head, or
	// invalidating the answer (MergeReadFence). It must never represent an invalidation time.

	// (classify's replayRun and withJudgement). Replaying the same head preserves an unread
	// state's fence; an older anchor must not make it look read again.

	// predates it; beside MergeState's "" the record holds no answer for its head.
	StateReadAt time.Time
	// MergeReadFence is the latest time the daemon invalidated an answer or applied a base
	// push. It applies to this pull request across head replays. The store updates it
	// separately from the judgement, so a copy of an older row cannot lower it.
	MergeReadFence time.Time

	ConflictingHead string

	ConflictRead *ConflictRead

	MergeForward *MergeForward

	ForwardRead *ForwardRead

	ConflictNotice *ConflictNoticeState

	MergeSHA string

	MergedAt time.Time

	MergedIntoIssueBase bool

	MergedAsOwn bool
}

func (pr *PullRequest) ChangedAfter(other *PullRequest) bool {
	return pr.HeadUpdatedAt.After(other.HeadUpdatedAt) || pr.HeadUpdatedAt.Equal(other.HeadUpdatedAt) && pr.Number > other.Number
}

func MergeMadeAt(pr *PullRequest) time.Time {
	if pr.MergedAt.IsZero() {
		return pr.HeadUpdatedAt
	}
	return pr.MergedAt
}

func CompareMergeTimes(a, b *PullRequest) int {
	return MergeMadeAt(a).Compare(MergeMadeAt(b))
}

func (p PullRequest) MergeSnapshot() Merge {
	return Merge{Number: p.Number, Head: p.HeadSHA, SHA: p.MergeSHA, Base: p.Base, Repo: p.Repo, MergedAt: p.MergedAt}
}

type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	PullRequestClosed PullRequestState = "closed"
)

func LetsImplementationMove(pr *PullRequest) bool {
	return pr != nil && slices.Contains(implementationMoveStates, pr.State) && !pr.MergedIntoIssueBase
}

func IssueMerged(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && !pr.MergedIntoIssueBase
}

func MergedIntoIssueBranch(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && pr.MergedIntoIssueBase
}

func MergedInMerging(pr *PullRequest, at phase.Phase) bool {
	return at == phase.Merging && pr != nil && pr.State == PullRequestMerged
}

type Mergeability string

const (
	MergeabilityUnknown     Mergeability = "UNKNOWN"
	MergeabilityMergeable   Mergeability = "MERGEABLE"
	MergeabilityConflicting Mergeability = "CONFLICTING"
)

type MergeState string

const (
	MergeStateUnread   MergeState = ""
	MergeStateClean    MergeState = "clean"
	MergeStateUnstable MergeState = "unstable"
	MergeStateHasHooks MergeState = "has_hooks"
	MergeStateBlocked  MergeState = "blocked"
	MergeStateDirty    MergeState = "dirty"
	MergeStateBehind   MergeState = "behind"
	MergeStateDraft    MergeState = "draft"
	MergeStateUnknown  MergeState = "unknown"
)

func (m MergeState) Mergeable() bool {
	return m == MergeStateClean || m == MergeStateUnstable || m == MergeStateHasHooks
}

type HeadChecks string

const (
	HeadChecksUnread    HeadChecks = ""
	HeadChecksRunning   HeadChecks = "running"
	HeadChecksConcluded HeadChecks = "concluded"
)

type PullRequestLink struct {
	Issue       string
	Repo        string
	Number      int
	Refused     LinkRefusal
	ToldAt      *time.Time
	ClearedRead bool
}

type LinkWithRow struct {
	PullRequestLink
	RowRepo, RowBranch string
}

type LinkRefusal string

const (
	LinkRefusedNone       LinkRefusal = ""
	LinkRefusedFork       LinkRefusal = "fork"
	LinkRefusedOtherIssue LinkRefusal = "other-issue"
	LinkRefusedUnserved   LinkRefusal = "unserved"
	LinkRefusedUnreadable LinkRefusal = "unreadable"
)

func (r LinkRefusal) OutOfSet() bool {
	return r == LinkRefusedFork || r == LinkRefusedOtherIssue
}

func (r LinkRefusal) HoldsClose() bool {
	return r == LinkRefusedUnserved || r == LinkRefusedUnreadable
}
