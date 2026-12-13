package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A merger is assigned when its issue's current run stands in merging and its claim serves that
// run at the merging entry its phases row names now. A fresh claim, which has retired no task,
// serves the task it holds as the claim's own serving read answers it: a task of the entry that a
// turn confirmed, that was delivered and not confirmed, or that was not sent yet.
func TestMergerAtWorkServesTheCurrentMergingEntry(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	merging := record.Issue{Key: "LEGION-7", Tree: "LEGION-7", Phase: phase.Merging, Generation: 3}
	served := func(run uint64, entry int64) *supervise.Claim {
		return &supervise.Claim{ServingGeneration: run, ServedEntry: entry, GivenEntry: entry}
	}
	holding := func(task supervise.Delivery) *supervise.Claim {
		return &supervise.Claim{GivenEntry: task.Entry, Pending: &task}
	}
	task := supervise.Delivery{ID: "outbox:41", Task: "Merge it.", Generation: 3, Phase: phase.Merging, Entry: 2, QueuedAt: at}
	confirmed, delivered := task, task
	confirmed.DeliveredAt, confirmed.ConfirmedAt = at, at
	delivered.DeliveredAt = at
	news := supervise.Delivery{ID: "outbox:42", Generation: 3, Phase: phase.Merging, NewsOnly: true, QueuedAt: at}
	reviewing := merging
	reviewing.Phase = phase.Reviewing
	for _, tc := range []struct {
		name  string
		issue record.Issue
		entry int64
		held  *supervise.Claim
		want  bool
	}{
		{name: "no claim", issue: merging, entry: 2, held: nil, want: false},
		{name: "an issue not in merging", issue: reviewing, entry: 2, held: served(3, 2), want: false},
		{name: "a claim serving the current entry of the current run", issue: merging, entry: 2, held: served(3, 2), want: true},
		{name: "a claim serving a later entry", issue: merging, entry: 2, held: served(3, 3), want: false},
		{name: "a claim serving an earlier entry", issue: merging, entry: 2, held: served(3, 1), want: false},
		{name: "a claim kept from an earlier run", issue: merging, entry: 2, held: served(2, 2), want: false},
		{name: "no phases row, with a claim serving the run", issue: merging, entry: 0, held: served(3, 0), want: false},
		{name: "a fresh claim whose task of the entry a turn confirmed", issue: merging, entry: 2, held: holding(confirmed), want: true},
		{name: "a fresh claim whose task of the entry was delivered and not confirmed", issue: merging, entry: 2, held: holding(delivered), want: true},
		{name: "a fresh claim whose task of the entry was not sent", issue: merging, entry: 2, held: holding(task), want: true},
		{name: "a fresh claim holding no task", issue: merging, entry: 2, held: &supervise.Claim{}, want: false},
		{name: "a fresh claim holding a task of news alone", issue: merging, entry: 2, held: holding(news), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := MergerAtWork(tc.issue, tc.entry, tc.held); got != tc.want {
				t.Fatalf("MergerAtWork(%s in %s at run %d, entry %d, %+v) = %t, want %t",
					tc.issue.Key, tc.issue.Phase, tc.issue.Generation, tc.entry, tc.held, got, tc.want)
			}
		})
	}
}
