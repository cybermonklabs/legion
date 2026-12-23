package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// PullRequest is the daemon's latest GitHub observation for one pull request of an issue: the table
// holds one row for each pull request, keyed by its repository and its number, GitHub's own name of
// it (store migration 20261204192929_pull_requests_by_repository_and_number), the repository
// compared without case, and Issue is a column of the row, since a pull request belongs to one
// issue. One branch can hold several of them, of one issue or in several repositories, and each
// keeps its own row.
type PullRequest struct {
	Issue               string
	Task                string
	Linked              bool
	Repo                string
	Number              int
	Branch              string
	Base                string
	BaseMoved           string
	HeadSHA             string
	HeadUpdatedAt       time.Time
	Draft               bool
	DraftAt             time.Time
	DraftChangedAt      time.Time
	CheckedHead         string
	Failing             []string
	Cancelled           []string
	CheckRuns           []AttemptRun
	Generation          int64
	Snapshot            string
	Statuses            []CommitStatus
	SettledHeads        []Settlement
	readBy              string
	Pushes              []ClassifiedPush
	Moves               []Move
	Run                 *HeadRun
	ReviewSeen          ReviewOrder
	ReviewDecision      *ReviewDecision
	State               PullRequestState
	Mergeability        Mergeability
	MergeState          MergeState
	ReviewsRequested    *int
	HeadChecks          HeadChecks
	NullMergeableReads  int
	NullMergeableSince  time.Time
	EvidenceReadAt      time.Time
	StateReadAt         time.Time
	ConflictingHead     string
	ConflictRead        *ConflictRead
	MergeForward        *MergeForward
	ForwardRead         *ForwardRead
	ConflictNotice      *ConflictNoticeState
	MergeSHA            string
	MergedAt            time.Time
	MergedIntoIssueBase bool
	MergedAsOwn         bool
}

// ChangedAfter says whether GitHub changed pr after other, the order an issue's pull requests are
// read newest first by where the record keeps no moment of its own: pr's HeadUpdatedAt is the later
// (a pull request with none the oldest), or, at the same moment, pr's number is the higher.
func (pr *PullRequest) ChangedAfter(other *PullRequest) bool {
	return pr.HeadUpdatedAt.After(other.HeadUpdatedAt) || pr.HeadUpdatedAt.Equal(other.HeadUpdatedAt) && pr.Number > other.Number
}

// MergeMadeAt is the time by which the merges of an issue's set are ordered (CompareMergeTimes):
// GitHub's merge time (MergedAt), which a merge event and a read of a link carry alike, and for a
// row that holds none, one an earlier release's read of a link wrote, the moment GitHub last
// changed the pull request as the record holds it (HeadUpdatedAt); zero where it holds neither.
// This legacy fallback orders merges only: workflow's madeInRun places a merge in a run by
// MergedAt alone, since the head's last update gives no merge time.
func MergeMadeAt(pr *PullRequest) time.Time {
	if pr.MergedAt.IsZero() {
		return pr.HeadUpdatedAt
	}
	return pr.MergedAt
}

// CompareMergeTimes orders the merges of two pull requests of an issue's set by the moments GitHub
// made them (MergeMadeAt), the one rule of the newest merge of the set (dispatch://INFRA-5910 D6):
// negative where a merged before b, positive where a merged after b, and 0 at one moment, which
// each reader breaks by a rule of its own and only then. The move into verifying takes by it the
// merge it writes as the issue's merge snapshot (workflow's newestMergeOfRun), a tie going to the
// merge the daemon applied last, and a clear the merge it keeps as the issue's snapshot
// (clearedMerge), a tie going to the task's own pull request.
func CompareMergeTimes(a, b *PullRequest) int {
	return MergeMadeAt(a).Compare(MergeMadeAt(b))
}

// MergeSnapshot is the merge p records as a merged row, in the merge snapshot's fields (Merge):
// its number, its final head, its merge commit, its base, its repository and GitHub's merged_at,
// each empty where the row names none.
func (p PullRequest) MergeSnapshot() Merge {
	return Merge{Number: p.Number, Head: p.HeadSHA, SHA: p.MergeSHA, Base: p.Base, Repo: p.Repo, MergedAt: p.MergedAt}
}

// PullRequestState is whether a pull request is open, merged, or closed unmerged.
type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	PullRequestClosed PullRequestState = "closed"
)

// LetsImplementationMove reports whether pr lets an issue's implementation move on
// (implementationMoveStates), which a merge into another issue's branch or a join branch never
// does. It is nil-safe: no pull request recorded lets nothing move.
func LetsImplementationMove(pr *PullRequest) bool {
	return pr != nil && slices.Contains(implementationMoveStates, pr.State) && !pr.MergedIntoIssueBase
}

// IssueMerged reports whether pr records the issue's own merge: merged, and not into another
// issue's branch or a join branch (MergedIntoIssueBase), which is no merge of the issue. It is
// nil-safe: no pull request recorded is no merge. Every reader of a recorded PullRequest that asks
// whether the issue's work merged asks it. Three readers hold no PullRequest and spell the same
// rule over their own fields: the merge evidence over a MergeEvidencePullRequest's State and
// MergedIntoIssueBase (mergeEvidenceOf), and the store over the state and merged_into_issue_base
// columns it scans of a row (Postgres.PutPullRequest, clearPullRequests).
func IssueMerged(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && !pr.MergedIntoIssueBase
}

// MergedIntoIssueBranch reports whether pr records a merge into another Legion issue's branch or a
// join branch (MergedIntoIssueBase): merged, but no merge of the issue (IssueMerged). It is
// nil-safe: no pull request recorded is no such merge. A retro of such an issue sends its findings
// to the tree's root architect, since the issue never reaches a next change, and the two readers
// that say so ask it: the task of the retro beside the merge (workflow's handRetroTask) and the
// report of a start in retro (workflow's startReport).
func MergedIntoIssueBranch(pr *PullRequest) bool {
	return pr != nil && pr.State == PullRequestMerged && pr.MergedIntoIssueBase
}

// MergedInMerging is whether the issue stands in merging (at) with pr, its pull request, merged:
// the fact that finishes merging, by the rule workflow.PhaseFinished applies, since the merger
// merges and the merge then moves the issue on to verifying (workflow's closeMerged), where its
// close waits for its checks and for the issues beneath it; a merge into another issue's branch or
// a join branch (PullRequest.MergedIntoIssueBase) moves nothing, and still leaves the merger
// nothing to merge. A
// merger in merging owes nothing once it holds (PhaseOwed), and owes the merge while the pull
// request is not merged. A pull request the record does not hold (nil) is not merged.
func MergedInMerging(pr *PullRequest, at phase.Phase) bool {
	return at == phase.Merging && pr != nil && pr.State == PullRequestMerged
}

// Mergeability is GitHub's lazily computed verdict for whether a pull request's head can be merged
// into its base without a conflict, decoded from GitHub's nullable `mergeable` field
// (daemon.readIssuePullRequest). "" (the zero value) means the record holds no verdict for its
// head; PullRequest.StateReadAt's doc says when that is.
type Mergeability string

const (
	MergeabilityUnknown     Mergeability = "UNKNOWN"
	MergeabilityMergeable   Mergeability = "MERGEABLE"
	MergeabilityConflicting Mergeability = "CONFLICTING"
)

// MergeState is GitHub's merge state for a pull request's head, read from `mergeable_state` on
// GitHub's /pulls/{number} answer (daemon.readIssuePullRequest). It is kept in GitHub's own
// lowercase spelling rather than one of the daemon's: the state is GitHub's judgement, weighing the
// repository's required checks and reviews, and the daemon only records what it read. "" (the zero
// value) means the record holds no merge state for its head; PullRequest.StateReadAt's doc says
// what that means beside a read time and beside none.
type MergeState string

// The eight states GitHub spells in `mergeable_state`: clean, which GitHub would merge now;
// unstable, where a check that the repository does not require failed; has_hooks, clean on a
// repository whose pre-receive hooks run on the merge; blocked, held by a check or review the
// repository requires; dirty, conflicting with the base; behind, whose base requires the head be
// up to date and it is not; draft; and unknown, which GitHub answers while it is still computing
// the merge.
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

// Mergeable says whether this is a merge state the issue may advance on. The spec's R1 reads:
// "Mergeable means GitHub's merge state for the head is CLEAN, UNSTABLE (only checks the
// repository does not require failed) or HAS_HOOKS" (dispatch://INFRA-714/spec). unstable counts
// because the only thing it says failed is a check the repository does not require, which is no
// reason to hold the work; has_hooks counts because it is clean on a repository whose pre-receive
// hooks run on the merge. blocked does not count: GitHub holds the head on a check or a review
// the repository itself requires, and GitHub weighs those rules, so this judgement reads no
// rulesets of the daemon's own. The daemon reads the base's rules for its required checks only on
// a read that finds the head conflicting with its base (BaseRules), which R0 decides a confirmed
// conflict on (dispatch://INFRA-4374 R0), not whether a head may advance. dirty, behind, draft and
// unknown are not states GitHub would merge from either.
func (m MergeState) Mergeable() bool {
	return m == MergeStateClean || m == MergeStateUnstable || m == MergeStateHasHooks
}

// HeadChecks reports whether the merge-state read found any running contexts on the exact head.
// Its zero value means unread.
type HeadChecks string

// A required check nobody has reported is not running; GitHub can still refuse the merge.
const (
	HeadChecksUnread    HeadChecks = ""
	HeadChecksRunning   HeadChecks = "running"
	HeadChecksConcluded HeadChecks = "concluded"
)

// PullRequestLink is one link of an issue to a pull request, the daemon's copy of a link Dispatch
// holds on the issue (its external_links) whose URL names a pull request,
// https://github.com/<owner>/<name>/pull/<number>. Dispatch is the source: each event of the issue
// that carries its links, and the boot's read, replace the issue's links whole
// (Store.ReplacePullRequestLinks). The store keeps the links in pull_request_links (migration
// 20261204192929), keyed by Repo and Number, the repository compared without case, since Dispatch
// lets one URL link one issue alone, so a pull request is linked by one issue at most.
//
// Refused is why the daemon took the link into no set of pull requests, "" (LinkRefusedNone) for a
// link it took (LinkRefusal). ToldAt is when a notice to the issue's architect named the link, nil
// while none did, so each link is told once. ClearedRead is whether a read of the link recorded
// nothing of its pull request, which GitHub showed merged or closed, as no part of the issue's run
// (the workflow's pullRequestLinkRead): the read a clear of the issue's generation queued (the
// workflow's rereadLinks) that found the pull request as the clear left it (dispatch://INFRA-5910
// D3), or a read of a pull request GitHub merged or closed before the run began (D6). The link is
// read, and, while the record holds no row of its pull request, holds nothing of the issue's close
// (the workflow's setHolds). No later read of a link so marked, the boot's or a link change's,
// records its pull request while GitHub shows it merged or closed; the first read that finds it
// open records it, and the mark weighs nothing while the record holds that row. A link that stays
// across a replacement keeps all three, and a link removed and added again is a new link, written
// with no mark; a new generation of the issue, and a next change, clear ToldAt and ClearedRead and
// keep the link (Store.ClearGeneration, Store.ClearChangeGeneration), since the links are
// Dispatch's and outlive a run, and the read the clear queues is owed until it lands.
type PullRequestLink struct {
	Issue       string
	Repo        string
	Number      int
	Refused     LinkRefusal
	ToldAt      *time.Time
	ClearedRead bool
}

// LinkWithRow is a link (PullRequestLink) with what the record's row of its pull request, of the
// link's issue, says of it: RowRepo, the repository as that row spells it, which is GitHub's own,
// and RowBranch, its head branch; each is "" where the record holds no row of that pull request for
// that issue.
type LinkWithRow struct {
	PullRequestLink
	RowRepo, RowBranch string
}

// LinkRefusal is why the daemon took a link of an issue to a pull request into no set
// (PullRequestLink.Refused), "" (LinkRefusedNone) for a link it took. The column's check names the
// same values.
type LinkRefusal string

// The refusals of a link: none for a link the daemon took; the pull request's head is in a fork,
// which is in no set (D2); the record holds the pull request for another issue, whose row stays
// with its issue; its repository fails the checks the daemon makes of a recorded repository; and
// GitHub answered 404 for it. A link refused as unserved or unreadable is read again at each boot
// and at each change of the issue's links.
const (
	LinkRefusedNone       LinkRefusal = ""
	LinkRefusedFork       LinkRefusal = "fork"
	LinkRefusedOtherIssue LinkRefusal = "other-issue"
	LinkRefusedUnserved   LinkRefusal = "unserved"
	LinkRefusedUnreadable LinkRefusal = "unreadable"
)

// OutOfSet says whether r takes its link's pull request into no set of pull requests, a fork's or
// another issue's: such a link holds no close, names no repository the daemon works, and stays
// refused whatever a read of it shows.
func (r LinkRefusal) OutOfSet() bool {
	return r == LinkRefusedFork || r == LinkRefusedOtherIssue
}

// HoldsClose says whether r holds the close of its link's issue, a refusal whose pull request Legion
// cannot read or see merge, unserved or unreadable: such a link is read again at each boot and at
// each change of the issue's links.
func (r LinkRefusal) HoldsClose() bool {
	return r == LinkRefusedUnserved || r == LinkRefusedUnreadable
}
