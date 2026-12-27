package record

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

type PullRequest struct {
	Issue              string
	Task               string
	Linked             bool
	Repo               string
	Number             int
	Branch             string
	Base               string
	BaseMoved          string
	HeadSHA            string
	HeadConfirmed      bool
	HeadUpdatedAt      time.Time
	Draft              bool
	DraftAt            time.Time
	DraftChangedAt     time.Time
	CheckedHead        string
	Failing            []string
	Cancelled          []string
	CheckRuns          []AttemptRun
	Generation         int64
	Snapshot           string
	Statuses           []CommitStatus
	SettledHeads       []Settlement
	readBy             string
	Pushes             []ClassifiedPush
	Moves              []Move
	Run                *HeadRun
	ReviewSeen         ReviewOrder
	DismissedReviewIDs []int64
	ReviewApplied      ReviewOrder
	ReviewAppliedHead  string
	ReviewFences       map[string]ReviewOrder
	DirectReview       *DirectReview
	ReviewDecision     *ReviewDecision
	State              PullRequestState
	Mergeability       Mergeability
	MergeState         MergeState
	ReviewsRequested   *int
	HeadChecks         HeadChecks
	NullMergeableReads int
	NullMergeableSince time.Time
	EvidenceReadAt     time.Time
	StateReadAt        time.Time
	MergeReadFence     time.Time
	ConflictingHead    string
	ConflictRead       *ConflictRead
	ConflictNotice     *ConflictNoticeState
	MergeSHA           string
	MergedAt           time.Time
	MergedAsOwn        bool
	// DispatchProtected is Dispatch's answer whether the pull request's merge is protected:
	// merged into its repository's default branch with a merge commit at a valid head.
	// It is nil when Dispatch never answered for the row.
	DispatchProtected *bool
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
	return Merge{Number: p.Number, Head: p.HeadSHA, HeadConfirmed: p.HeadConfirmed, SHA: p.MergeSHA, Base: p.Base, Repo: p.Repo, MergedAt: p.MergedAt}
}

type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	PullRequestClosed PullRequestState = "closed"
)

func LetsImplementationMove(pr *PullRequest) bool {
	return pr != nil && slices.Contains(implementationMoveStates, pr.State)
}

func IssueMerged(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged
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
	return m == MergeStateClean || m == MergeStateUnstable || m == MergeStateHasHooks || m == MergeStateBehind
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

func ConflictNotice(pr *PullRequest) string {
	return fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with %s. The merger handles the conflict during merging.",
		pr.Repo, pr.Number, pr.HeadSHA, pr.Base)
}
