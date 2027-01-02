package mergewindow

import (
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"
)

// GitHubReadBound limits how long the window trusts GitHub facts it did not read again. A
// repository's read_at, the start of the last read made while the window's events were caught up,
// older than this bound makes the repository unread as a whole (Snapshot.Unread), and the window
// gives way (Snapshot.GiveWay, GivesWay): its events, not its reads, are behind. A read one pull
// request has owed for longer than the bound makes only that pull request unread
// (PullRequest.ReadOwedSince).
// A repository not read yet (no read_at, or no GitHubReadinessCompleteAt) gives way the bound after
// merge_window_passes.not_read_since, the first pass that found it not read yet (GiveWayUnreadSince).
// Pull-request heads without a known queued pull request get action_required until a fresh read.
// Within the bound, a repository never read completely is Not judged.
// Startup then posts no success to withdraw at its first complete read.
const GitHubReadBound = 15 * time.Minute

// IssueFacts is what the window reads of one Dispatch issue: its delivery rank as deliveryrank's
// loader reads it (Ranked), or, where the loader could not read that rank, why (Unread, "" where
// it was read), and the priority it resolves to (its own, else its nearest ancestor's; nil for
// none), which no rule of the window reads (DeliveryRank.Priority).
// Backlog is read independently of the rank so a rank bound cannot make a known backlog issue
// a possible holder.
type IssueFacts struct {
	Ranked   deliveryrank.Ranked
	Unread   string
	Priority *int
	Backlog  bool
}

// SnapshotPullRequest is one pull request as Dispatch read it, with the facts of its issue link:
// IssueKey is the issue its head row names, else, once a read decided the row names none and no
// link's read is owed, the issue whose external link names the pull request (delivery's
// windowIssueKey), "" for none; CheckedAt when a read of GitHub last decided that link (nil when
// none has), and LinkReadOwed whether an issue link changed since and the read that change owes
// the window has not answered it (delivery's pull_request_link_reads), so IssueKey is the answer of
// a read the links have overtaken. ReadOwedAt is when the window began to owe a read of it, nil
// where none is owed.
type SnapshotPullRequest struct {
	PullRequest
	IssueKey     string
	CheckedAt    *time.Time
	LinkReadOwed bool
	ReadOwedAt   *time.Time
}

// SnapshotInput is every fact the snapshot's rules read: the start time of the last read that
// renewed the repository's read_at (ReadAt, nil before the first; GitHubReadBound), its default
// branch and that branch's head, the effective rules, merge groups, queue, pull requests and linked
// issues, and the CI serving mode of the read (Snapshot.EventCIEvidence). QueueReadAt is nil until
// the first queue read completes.
type SnapshotInput struct {
	Repo                      string
	ReadAt                    *time.Time
	GitHubReadinessCompleteAt *time.Time
	DefaultBranch, BaseSHA    string
	RequiredChecks            []string
	Rules                     BranchRules
	Private                   bool
	EventCIEvidence           bool
	MergeGroups               []string
	Queue                     []QueueEntry
	QueueReadAt               *time.Time
	PullRequests              []SnapshotPullRequest
	Issues                    map[string]IssueFacts
}

// BuildSnapshot applies the snapshot's rules to in at now. A pull request's rank is known
// when its IssueKey names an issue Dispatch holds and whose rank was read, or when a read decided
// it names none, and no read an issue link asked for is owed; an issue link no read has decided, a
// read a link change still owes, or an issue Dispatch does not hold, is the unread fact "the
// Dispatch issue of #<n>", never no issue and never the issue of the overtaken read, and an issue
// whose rank the loader could not read is the unread fact of that rank, naming why. A repository
// gives way when its ReadAt is older than GitHubReadBound at now; with no ReadAt, or before a
// readiness read came to the end of its full read of the open pull requests
// (GitHubReadinessCompleteAt), also where each confirming list saw them move, it is unread as a
// whole, "GitHub not read yet" (GiveWayUnreadSince).
// That completion time has no age: once it is
// recorded, events keep each pull request's facts current, and a fact of one pull request that
// stays missing is that pull request's own unread fact. A read a pull request has owed for more
// than GitHubReadBound is such a fact too (PullRequest.ReadOwedSince). The snapshot keeps ReadAt,
// and the soonest time an owed read passes the bound, for the moment it gives way (giveWayAt).
// A merge queue is the unread fact "the merge queue of <repo>", never an
// empty queue, where no read of it is recorded, where the recorded read is older than the
// repository's last complete read (a replica of an older release completes reads that record no
// queue), where it is older than GitHubReadBound, where it is older than a queue fact written
// after it: a pull request queued by a read of its queue place that the recorded queue does not
// name, which a replica of an older release leaves when it refreshes the queue alone (a read of
// this release writes both in one transaction, so they agree), and where its order and GitHub's
// positions disagree (queueDisorder), the check the tail removal makes too.
func BuildSnapshot(in SnapshotInput, now time.Time) Snapshot {
	s := Snapshot{
		Repo: in.Repo, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA, EventCIEvidence: in.EventCIEvidence,
		RequiredChecks: in.RequiredChecks, Rules: in.Rules, Private: in.Private, MergeGroups: in.MergeGroups, Queue: in.Queue,
		GitHubReadinessCompleteAt: in.GitHubReadinessCompleteAt,
		PullRequests:              make([]PullRequest, len(in.PullRequests)),
	}
	switch {
	case in.ReadAt == nil || in.GitHubReadinessCompleteAt == nil:
		s.Unread = notReadYet
	case now.Sub(*in.ReadAt) > GitHubReadBound:
		giveWay(&s, *in.ReadAt)
	}
	if s.Unread != notReadYet {
		s.readAt = in.ReadAt
	}
	newer := false
	for i, p := range in.PullRequests {
		pr := p.PullRequest
		pr.Rank = rankOf(p, in.Issues)
		pr.IssueBacklog = !p.LinkReadOwed && in.Issues[p.IssueKey].Backlog
		switch {
		case p.ReadOwedAt == nil:
		case now.Sub(*p.ReadOwedAt) > GitHubReadBound:
			pr.ReadOwedSince = p.ReadOwedAt
		default:
			s.owedReadDue = sooner(s.owedReadDue, p.ReadOwedAt.Add(GitHubReadBound+time.Nanosecond))
		}
		s.PullRequests[i] = pr
		newer = newer || queuedAndRead(&pr) && !slices.ContainsFunc(in.Queue, func(e QueueEntry) bool { return e.Number == pr.Number })
	}
	if in.QueueReadAt == nil || in.ReadAt != nil && in.QueueReadAt.Before(*in.ReadAt) || now.Sub(*in.QueueReadAt) > GitHubReadBound || newer || queueDisorder(in.Queue) != "" {
		s.QueueUnread = "the merge queue of " + in.Repo
	}
	return s
}

const notReadYet = "GitHub not read yet"

// GiveWayUnreadSince applies GitHubReadBound to a repository not read yet (Unread notReadYet): it
// gives way when now is more than the bound after since, the time of the first pass that found it
// not read yet (merge_window_passes.not_read_since), with an unread reason that names since.
// Otherwise, s is unchanged.
func GiveWayUnreadSince(s Snapshot, since, now time.Time) Snapshot {
	if s.Unread == notReadYet && now.Sub(since) > GitHubReadBound {
		giveWay(&s, since)
	}
	return s
}

func giveWay(s *Snapshot, since time.Time) {
	s.Unread, s.GiveWay = "GitHub not read since "+since.UTC().Format(time.RFC3339), true
}

func giveWayAt(s Snapshot, notReadSince time.Time) time.Time {
	switch {
	case s.GiveWay:
		return time.Time{}
	case s.readAt != nil:
		return sooner(s.readAt.Add(GitHubReadBound+time.Nanosecond), s.owedReadDue)
	case s.Unread == notReadYet:
		return notReadSince.Add(GitHubReadBound + time.Nanosecond)
	}
	return time.Time{}
}

func rankOf(p SnapshotPullRequest, issues map[string]IssueFacts) DeliveryRank {
	unread := DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", p.Number)}
	if p.LinkReadOwed {
		unread.LinkUnread = true
		return unread
	}
	if p.IssueKey == "" {
		if p.CheckedAt == nil {
			unread.LinkUnread = true
			return unread
		}
		return DeliveryRank{Known: true}
	}
	issue, ok := issues[p.IssueKey]
	switch {
	case !ok:
		return unread
	case issue.Unread != "":
		return DeliveryRank{Unread: fmt.Sprintf("the delivery rank of the Dispatch issue of #%d (%s)", p.Number, issue.Unread)}
	}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: p.IssueKey, Project: issue.Ranked.Own.Project, Ranked: issue.Ranked,
		Priority: issue.Priority, BoardRank: issue.Ranked.Own.Board}
}
