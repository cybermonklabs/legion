package raw

import (
	"strconv"
	"testing"
	"time"
)

// A removal from a merge queue is named by its cause: GitHub's own reason where one is given, else
// the class GitHub's REST facts give. Each row holds the timeline of one pull request, #7, which
// was added to the queue at 10:00 and removed at 11:00, the merge_group runs around it, and the
// cause the removal must read as: merged where the queue's App removed it and the merge came within
// seconds of it; failed-checks where a run of the entry's last group failed before it, or was
// cancelled after it while it ran at it; conflict where the queue's App removed it and built no
// group of it since its add; head-pushed where another actor removed it after a commit or a force
// push since the add; dequeued where a person or an agent's App removed it with no push since; and
// unknown where the queue's App removed it and none of those hold. GitHub's reason, where given,
// is the cause whatever the REST facts say, and a reason this reader does not know is unknown,
// with GitHub's word kept beside it.
func TestTheRemovalClassifierNamesEachCause(t *testing.T) {
	t.Parallel()
	const pr = 7
	base := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	clock := func(minutes, seconds int) time.Time {
		return base.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second)
	}
	added := TimelineEvent{Kind: EventAddedToQueue, ID: 1, At: clock(0, 0), Actor: "person-agent[bot]"}
	removedBy := func(actor string) TimelineEvent {
		return TimelineEvent{Kind: EventRemovedFromQueue, ID: 2, At: clock(60, 0), Actor: actor}
	}
	group := func(number int, sha string, created, ended int, conclusion string) Run {
		return Run{ID: int64(100 + created), Name: "CI", Event: "merge_group", HeadBranch: "gh-readonly-queue/main/pr-" + strconv.Itoa(number) + "-" + sha,
			Status: "completed", Conclusion: conclusion, Attempt: 1, Created: clock(created, 0), Started: clock(created, 0), Updated: clock(ended, 0),
			Group: &QueueGroup{Base: "main", PullRequest: number, BaseSHA: sha}}
	}
	const shaA, shaB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	commit := TimelineEvent{Kind: EventCommitted, At: clock(50, 0), Commit: shaA}
	forcePush := TimelineEvent{Kind: EventForcePushed, ID: 3, At: clock(59, 30), Actor: "person-agent[bot]", Commit: shaB}
	earlierCommit := TimelineEvent{Kind: EventCommitted, At: clock(-30, 0), Commit: shaA}
	mergedAt := func(seconds int) TimelineEvent {
		return TimelineEvent{Kind: EventMerged, ID: 4, At: clock(60, seconds), Actor: "person-agent[bot]", Commit: shaB}
	}
	for _, tc := range []struct {
		name     string
		removal  TimelineEvent
		timeline []TimelineEvent
		groups   []Run
		reason   string
		want     RemovalCause
	}{
		{name: "the queue merged it, the merge three seconds after the removal", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added, mergedAt(3)}, groups: []Run{group(pr, shaA, 5, 40, "success")},
			want: RemovalCause{Class: RemovalMerged}},
		{name: "the queue merged it, the merge in the same second", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added, mergedAt(0)}, want: RemovalCause{Class: RemovalMerged}},
		{name: "a run of its group failed before the removal", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, groups: []Run{group(pr, shaA, 5, 55, "failure"), group(8, shaA, 5, 70, "success")},
			want: RemovalCause{Class: RemovalFailedChecks}},
		{name: "the run of its group ran at the removal and was cancelled after it", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, groups: []Run{group(pr, shaA, 5, 20, "cancelled"), group(pr, shaB, 30, 75, "cancelled")},
			want: RemovalCause{Class: RemovalFailedChecks}},
		{name: "the queue built no group of it since its add", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, groups: []Run{group(pr, shaA, -20, -5, "failure"), group(8, shaA, 10, 40, "success")},
			want: RemovalCause{Class: RemovalConflict}},
		{name: "a commit was pushed after its add", removal: removedBy("person-agent[bot]"),
			timeline: []TimelineEvent{earlierCommit, added, commit}, want: RemovalCause{Class: RemovalHeadPushed}},
		{name: "a force push after its add", removal: removedBy("person-1"),
			timeline: []TimelineEvent{added, forcePush}, want: RemovalCause{Class: RemovalHeadPushed}},
		{name: "a person removed it with no push since its add", removal: removedBy("person-1"),
			timeline: []TimelineEvent{earlierCommit, added}, groups: []Run{group(pr, shaA, 5, 70, "cancelled")},
			want: RemovalCause{Class: RemovalDequeued}},
		{name: "the queue removed it after its group passed, and nothing says why", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, groups: []Run{group(pr, shaA, 5, 40, "success")},
			want: RemovalCause{Class: RemovalUnknown}},
		{name: "the merge a minute after the removal is not its cause", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added, mergedAt(60)}, groups: []Run{group(pr, shaA, 5, 40, "success")},
			want: RemovalCause{Class: RemovalUnknown}},
		{name: "GitHub's reason is the cause where it is given", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, reason: "failed_checks",
			want: RemovalCause{Class: RemovalFailedChecks, GitHubReason: "failed_checks"}},
		{name: "GitHub's manual is a dequeue, whatever the push", removal: removedBy("person-agent[bot]"),
			timeline: []TimelineEvent{added, commit}, reason: "manual", want: RemovalCause{Class: RemovalDequeued, GitHubReason: "manual"}},
		{name: "GitHub's merge_conflict is a conflict", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, groups: []Run{group(pr, shaA, 5, 70, "cancelled")}, reason: "merge_conflict",
			want: RemovalCause{Class: RemovalConflict, GitHubReason: "merge_conflict"}},
		{name: "GitHub's merged is a merge", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added}, reason: "merged", want: RemovalCause{Class: RemovalMerged, GitHubReason: "merged"}},
		{name: "a reason GitHub gives that this reader does not know", removal: removedBy(MergeQueueApp),
			timeline: []TimelineEvent{added, mergedAt(0)}, reason: "timed_out",
			want: RemovalCause{Class: RemovalUnknown, GitHubReason: "timed_out"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			timeline := append(append([]TimelineEvent(nil), tc.timeline...), tc.removal)
			if got := ClassifyRemoval(pr, tc.removal, timeline, tc.groups, tc.reason); got != tc.want {
				t.Errorf("the removal reads as %+v, want %+v", got, tc.want)
			}
		})
	}
}
