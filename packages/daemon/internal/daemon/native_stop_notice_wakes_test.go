package daemon

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestANativeStopNoticeReadAgainWakesNoOtherIssue: another project's stop writes one issue.stopped
// notice on each of two local tree roots, which both stay open in Dispatch. The issue worker takes
// both. Reading one root's notice again, as a replayed delivery or the read of the root's log after
// its cursor does, changes nothing, so it must wake no other issue: a wake of the other root, whose
// own read then wakes this one, never settles. The control: the first read of a notice wakes the
// open child its stop marked.
func TestANativeStopNoticeReadAgainWakesNoOtherIssue(t *testing.T) {
	t.Parallel()
	const first, second, child, source = "LEGION-395", "LEGION-396", "LEGION-397", "OTHER-1"
	ctx := t.Context()
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	under := first
	for _, seeded := range []struct {
		key  string
		seq  int64
		tree string
		up   *string
	}{{key: first, seq: 1, tree: first}, {key: second, seq: 2, tree: second}, {key: child, seq: 1, tree: first, up: &under}} {
		putOutboxIssue(t, pool, records, record.Issue{Key: seeded.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: seeded.tree, Parent: seeded.up, Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: seeded.seq, HandedOver: seeded.up == nil})
	}
	notice := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": 9, "cause": "backlog"})
	}
	board := &perIssueBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: notice(first, 2), 1003: notice(second, 3)}},
		snapshots: map[string]*dispatch.WorkflowSnapshot{
			first:  {Issue: first, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2},
			second: {Issue: second, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 3},
		},
	}
	worker := func() *taskIssueQueue {
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = perIssueSnapshots{board: board}
		return queue
	}
	deliveries := map[string]intake.IssueHint{
		first:  {Issue: first, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2},
		second: {Issue: second, Kind: intake.StopReachedEventType, Event: 1003, Revision: 3},
	}

	taking := worker()
	for _, key := range []string{first, second} {
		if err := taking.reconcile(ctx, deliveries[key]); err != nil {
			t.Fatalf("the worker's read of %s's notice on %s: %v", source, key, err)
		}
		if got := readIssue(t, pool, key).StoppedBy; got != source {
			t.Fatalf("premise: %s after %s's notice is stopped by %q, want %s", key, source, got, source)
		}
	}
	if !queuedRead(taking, child) {
		t.Fatalf("control: the first read of %s's notice on %s marked its open child %s (stopped by %q) and woke no read of it",
			source, first, child, readIssue(t, pool, child).StoppedBy)
	}

	for _, again := range []struct {
		name string
		hint intake.IssueHint
	}{
		{name: "a replayed delivery of the notice", hint: deliveries[first]},
		{name: "a reload that reads the root's log after its cursor", hint: intake.IssueHint{Issue: first, Reload: true}},
	} {
		replaying := worker()
		if err := replaying.reconcile(ctx, again.hint); err != nil {
			t.Fatalf("%s on %s: %v", again.name, first, err)
		}
		for _, other := range []string{second, child} {
			if queuedRead(replaying, other) {
				t.Errorf("%s on %s, which changed nothing, woke a read of %s; want no wake", again.name, first, other)
			}
		}
	}
}
