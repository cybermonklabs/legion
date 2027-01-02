package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type countingStopBoard struct {
	*perIssueBoard
	beneath atomic.Int64
}

func (b *countingStopBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	b.beneath.Add(1)
	return b.perIssueBoard.ListChildren(ctx, parent)
}

func (b *countingStopBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	b.beneath.Add(1)
	return b.perIssueBoard.EventsAfter(ctx, key, after)
}

func TestANativeStopNoticeTheRecordTookIsSkippedBeforeAnyReadLockOrWake(t *testing.T) {
	const root, child, resumed, other, source = "LEGION-430", "LEGION-431", "LEGION-432", "LEGION-433", "OTHER-1"
	ctx := t.Context()
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	var mu sync.Mutex
	transactions := map[string]int{}
	t.Cleanup(intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, from, id string, _ intake.Fact) error {
		if from == "dispatch" {
			mu.Lock()
			defer mu.Unlock()
			transactions[id]++
		}
		return nil
	}}))
	transacted := func(event int64) int {
		mu.Lock()
		defer mu.Unlock()
		return transactions[intake.DispatchEventID(event)]
	}
	under := root
	for _, seeded := range []record.Issue{
		{Key: root, Tree: root, LastDispatchSeq: 1, Generation: 1, HandedOver: true},
		{Key: other, Tree: other, LastDispatchSeq: 2, Generation: 1, HandedOver: true},
		{Key: child, Tree: root, Parent: &under, LastDispatchSeq: 1, Generation: 1},
		{Key: resumed, Tree: root, Parent: &under, LastDispatchSeq: 4, Generation: 2, ReadmittedGeneration: 2, ReadmittedSeq: 4},
	} {
		seeded.Repo, seeded.DefaultBranch, seeded.GitHubRepo, seeded.Project, seeded.Title = "acme/widgets", "main", "acme/widgets", "LEGION", seeded.Key
		seeded.Phase, seeded.Status, seeded.DispatchStatus, seeded.Rank = phase.Implementing, "in_progress", "in_progress", "U"
		putOutboxIssue(t, pool, records, seeded)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.ClaimStopSeen(ctx, tx, resumed, source, 9, time.Now())
		return err
	}); err != nil {
		t.Fatalf("seed the receipt %s took of %s's stop before its own todo: %v", resumed, source, err)
	}
	notice := func(key, by string, seq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": by, "by_seq": 9, "cause": "backlog"})
	}
	withID := func(raw json.RawMessage, id int64) json.RawMessage {
		var event map[string]any
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		event["id"] = id
		out, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	board := &countingStopBoard{perIssueBoard: &perIssueBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
			1002: notice(root, source, 2), 1003: notice(other, source, 3), 1004: withID(notice(root, "OTHER-2", 3), 1004),
		}},
		snapshots: map[string]*dispatch.WorkflowSnapshot{
			root:  {Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2},
			other: {Issue: other, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 3},
		},
	}}
	worker := func() *taskIssueQueue {
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = perIssueSnapshots{board: board.perIssueBoard}
		return queue
	}
	delivered := intake.IssueHint{Issue: root, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}

	taking := worker()
	if err := taking.reconcile(ctx, delivered); err != nil {
		t.Fatalf("the first read of %s's notice on %s: %v", source, root, err)
	}
	if got := readIssue(t, pool, root).StoppedBy; got != source || transacted(1002) != 1 || !queuedRead(taking, child) {
		t.Fatalf("control: the first read of %s's notice left %s stopped by %q after %d fact transactions, a read of %s queued %t; want it held, one transaction and the read queued",
			source, root, got, transacted(1002), child, queuedRead(taking, child))
	}

	for _, again := range []struct {
		name string
		hint intake.IssueHint
	}{
		{name: "a replayed delivery of the notice", hint: delivered},
		{name: "a reload that reads the root's log after its cursor", hint: intake.IssueHint{Issue: root, Reload: true}},
	} {
		replaying, beneath := worker(), board.beneath.Load()
		if err := replaying.reconcile(ctx, again.hint); err != nil {
			t.Fatalf("%s on %s: %v", again.name, root, err)
		}
		if n := transacted(1002); n != 1 {
			t.Errorf("%s on %s, a notice the record took, opened %d fact transactions in all; want only the first", again.name, root, n)
		}
		if n := board.beneath.Load() - beneath; n != 0 {
			t.Errorf("%s on %s read Dispatch beneath it %d times; want none", again.name, root, n)
		}
		for _, key := range []string{child, resumed, other} {
			if queuedRead(replaying, key) {
				t.Errorf("%s on %s woke a read of %s; want no wake", again.name, root, key)
			}
		}
	}

	board.snapshots[root] = &dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 3}
	if err := worker().reconcile(ctx, intake.IssueHint{Issue: root, Kind: intake.StopReachedEventType, Event: 1004, Revision: 3}); err != nil {
		t.Fatalf("control: a new notice on %s: %v", root, err)
	}
	if n := transacted(1004); n != 1 {
		t.Fatalf("control: a new notice of OTHER-2 on %s opened %d fact transactions; want one", root, n)
	}
	if err := worker().reconcile(ctx, intake.IssueHint{Issue: other, Reload: true}); err != nil {
		t.Fatalf("control: a reload of %s, whose notice the record has not taken: %v", other, err)
	}
	if got := readIssue(t, pool, other).StoppedBy; got != source || transacted(1003) != 1 {
		t.Fatalf("control: %s after a reload of the log that holds its untaken notice is stopped by %q after %d fact transactions; want it held by %s once",
			other, got, transacted(1003), source)
	}
}
