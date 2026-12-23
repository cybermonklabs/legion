package record

import (
	"fmt"
	"time"
)

// MergeQueueRead is the daemon's one read of a pull request that GitHub reported leaving the merge
// queue (intake.PullRequestDequeued). The transaction that applies that event writes it, while the
// issue is in merging at the head the event names and GitHub gives no reason, or a reason other
// than the merge (intake.DequeuedByMerge), and its executor reads the pull request from
// GitHub once, retrying only a read that failed. A merged answer applies the merge, as the
// webhook's merge would. Any other answer, or no answer from any read the executor makes, applies
// the fact that writes the merger's message (MergeQueueRemoval), and ends this row. Number is the
// pull request, and Head the head that left the queue.
//
// The read and the message are two rows because no row's payload is rewritten and every retry is
// an attempt: one row that both read and waited for the merger's session would read GitHub again
// at each of those waits, and a later failed read would hold back a message an earlier read had
// already decided. A durable row, rather than a read held in memory, is what a restart between the
// event and the read cannot lose, since the event is acknowledged once its transaction commits.
// repoOrIssues is the repository a row names, repo, and its issue's, issueRepo, for a row that
// names none: a payload that names a pull request by its number names its repository, and the
// release before read each such row in its issue's repository, so a row it wrote means that one.
func repoOrIssues(repo, issueRepo string) string {
	if repo == "" {
		return issueRepo
	}
	return repo
}

type MergeQueueRead struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func (MergeQueueRead) OutboxKind() OutboxKind { return OutboxKindMergeQueueRead }

// RepoOf is the repository of the pull request the row reads, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeQueueRead) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// MergeQueueRemoval tells the issue's merger, on the merger's own role topic, that the pull request
// left the merge queue at Head. The fact the merge-queue read applies writes it when GitHub did not
// report the pull request merged (MergeQueueRead). Repo and Number are the pull request, its
// repository "" in a row of the release before, which means the issue's (RepoOf), and Head the head
// that left the queue. Unread is that no read of GitHub succeeded, so the daemon does not know
// whether GitHub merged the pull request, and the message says so. The row carries no reason for
// the removal, so the merger reads the reason on GitHub itself. The row names no role: the
// merger is the one role it is ever for.
//
// The row is held as an architect's notice is held, not ended as a hook prompt nobody holds is:
// it wakes a released merger and waits until the merger's session holds its role, since
// a merger whose pod was released would otherwise never learn that its pull request is out of the
// queue. While the root's design gate is closed, or while the merger is owed news of the approved
// design whose change set is not recorded yet, it neither wakes nor tells a released merger, which
// could enqueue the pull request again against the gate or before it reads what changed, and it
// waits as the merger's start waits; a merger whose session holds its role is told at once. The
// row ends undelivered when the issue has left merging at Head (its phase is not merging, it is
// out of the workflow, its tree lingers, or its pull request is not open at Head), and when the
// merger's claim is failed or retired. A merger with no claim yet is no end: the row waits for it.
type MergeQueueRemoval struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Unread bool   `json:"unread,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

// RepoOf is the repository of the pull request that left the queue, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeQueueRemoval) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// Message is what the runner publishes for issue to its merger, where repo is the repository the
// record holds the pull request under (PullRequest.Repo): it starts with the issue key, as a merge
// forward's message does, names the pull request as `owner/name#n` and the head, and says that it
// gives no reason for the removal, so the merger reads the reason on GitHub as the message says.
// With Unread it also says that the daemon could not read the pull request, so the merger does not
// take the message to mean that GitHub did not merge it. The sentences are short and plain, one
// instruction to a sentence, because an agent reads them (ASD-STE100).
func (p MergeQueueRemoval) Message(issue, repo string) string {
	unread := ""
	if p.Unread {
		unread = " The daemon could not read the pull request from GitHub. So it does not know if GitHub merged it."
	}
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s.%s"+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub."+
		" Then act on what you read.",
		issue, repo, p.Number, p.Head, unread)
}

// ConflictConfirm is the daemon's second read of a pull request whose head a first read found
// conflicting with its base (PullRequest.ConflictRead). The transaction
// that records the first read writes it, due a minute after that read (workflow's mergeability),
// and its executor reads the pull request from GitHub again. GitHub computes mergeability in a
// background job and can answer CONFLICTING about a base it has not caught up with, so one read
// acts on nothing: a CONFLICTING answer about the same head and base branch, a minute or more
// after the first read, confirms the conflict, and a MERGEABLE answer releases it, each through
// the mergeability fact every read of the pull request applies. An UNKNOWN answer is read again,
// a bounded number of times; when the last read still answers UNKNOWN, or no read succeeded, the
// row applies the fact that releases the first read (intake.ConflictConfirmDone). Number is the
// pull request, Head the head the first read found conflicting, and FirstReadAt when that first
// read was made (PullRequest.ConflictRead.At).
//
// A first read a MERGEABLE read released and a later CONFLICTING read of the same head made again
// is a new first read with a row of its own, so the head alone does not say which first read a row
// is the second read of: FirstReadAt does. Its executor finishes without a read once the record's
// first read was made at another time, and the fact its last attempt applies carries the time
// (intake.ConflictConfirmDone.FirstReadAt), so a row of a released first read can neither read for
// nor release the newer one. Both this payload and pull_requests.conflict_read are jsonb, where
// Go's time is kept to the nanosecond, so the two times compare equal for the same read.
//
// It is a durable row rather than a timer held in memory for the reason MergeQueueRead is: a
// restart between the two reads loses nothing, since the first read's fact is acknowledged once
// its transaction commits.
type ConflictConfirm struct {
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	FirstReadAt time.Time `json:"firstReadAt"`
}

func (ConflictConfirm) OutboxKind() OutboxKind { return OutboxKindConflictConfirm }

// RepoOf is the repository of the pull request the row reads again, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p ConflictConfirm) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// ConflictNotice describes a confirmed conflict.
func ConflictNotice(pr *PullRequest) string {
	return fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with %s. The merger handles the conflict during merging.",
		pr.Repo, pr.Number, pr.HeadSHA, pr.Base)
}

// PullRequestLinkRead is the daemon's read of a pull request that the row's issue links in Dispatch
// (PullRequestLink): Repo and Number name it, in its own repository, which need not be the issue's.
// A link whose pull request the record holds no row of is a link whose read is still owed, and the
// read is what records it, or what refuses the link (LinkRefusal). It is a durable row rather than
// a read held in memory for the reason MergeQueueRead is: a restart between the link and its read
// loses nothing. The daemon's outbox runs it on the role-message lane (LaneRoleMessage).
//
// Cleared marks the read a clear of the issue's generation queues (workflow's rereadLinks), which
// records the pull request only where GitHub shows it open: a merge or a
// close the clear deleted is the earlier run's, and does not come back. Every other read, a new
// link's, a link change's, a refused link's again or an event's of a pull request the record holds
// no row of, carries none and records what GitHub shows, save a read of a link marked read with
// nothing recorded (PullRequestLink.ClearedRead), which records nothing of a pull request GitHub
// shows merged or closed either, and a read of a pull request GitHub merged or closed before the
// issue's run began, which records nothing of it. The executor carries it onto the read's fact
// (intake.PullRequestLinkReadDone.Cleared). It is left out where false, so a read that is not a
// clear's is written as before. No earlier release decodes the kind at all, and the way back of
// 20261204192929 deletes every row of it, so the key needs no way back of its own.
type PullRequestLinkRead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Cleared bool   `json:"cleared,omitempty"`
}

func (PullRequestLinkRead) OutboxKind() OutboxKind { return OutboxKindPullRequestLinkRead }

// PullRequestBranchRead is the daemon's read from GitHub, in the row's issue's repository and with
// the implement App, of the open pull requests on each branch a task of the issue holds there
// (Branches), as the per-issue read lists a task's branch. The workflow
// queues it where Number of Repo, the last open pull request of the issue's set that held its close
// (a link that holds it, or a task's own pull request), closed without a merge at the issue's
// generation Generation, and decides nothing of that close in that transaction. It is a durable row
// for the reason MergeQueueRead is: a restart between the close and the read loses nothing.
type PullRequestBranchRead struct {
	// Generation is the issue's generation at the close: the fact of a read queued at another
	// generation decides nothing.
	Generation uint64 `json:"generation"`
	// Repo and Number name the pull request that closed, in its own repository, which need not be
	// the issue's: a linked pull request is of the set too.
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Branches is each branch a task of the issue holds in the issue's repository
	// (StoredPlan.HoldsBranch), in name order: the issue's own branch for an issue with no plan
	// rows.
	Branches []string `json:"branches"`
}

func (PullRequestBranchRead) OutboxKind() OutboxKind { return OutboxKindPullRequestBranchRead }

// StackedCarryRead is the daemon's read of whether a merge into an issue's default branch holds
// the change a done issue's production check waits for on a branch of another task of that issue:
// GitHub's compare of Commit and Head, in Repo with the implement App (workflow's
// readStackedCarry queues it at the merge of the issue's task that merges, the merge that may
// carry the wait). The row's issue is the issue whose check waits. Branch, Base and After are its
// wait as the row was queued: the branch of its pull request that holds the wait
// (StackedCheckWait.Branch), the branch the wait is on, and the time after which a merge of that
// branch carries it. Commit is the merge commit at which the change stands on Base (the waiting
// merge), and Number and Head the pull request that merged into the default branch and its head
// at that merge, whose tree the merge puts on the default branch whether GitHub made a merge
// commit or a squash commit. The read answers whether Commit is an ancestor of Head or Head itself
// (ahead or identical), applied as intake.StackedCarryReadDone. It is a durable row for the reason
// MergeQueueRead is: a restart between the merge and the read loses nothing. No earlier release
// decodes the kind, so a rollback deletes its unsent rows first (store's
// stacked_carry_read_way_back.sql;
// docs/rollbacks/sections/rolling-back-the-release-that-reads-whether-a-stacked-change-reached-the-default-branch.md).
type StackedCarryRead struct {
	Repo   string    `json:"repo"`
	Branch string    `json:"branch"`
	Base   string    `json:"base"`
	After  time.Time `json:"after"`
	Commit string    `json:"commit"`
	Number int       `json:"number"`
	Head   string    `json:"head"`
}

func (StackedCarryRead) OutboxKind() OutboxKind { return OutboxKindStackedCarryRead }
