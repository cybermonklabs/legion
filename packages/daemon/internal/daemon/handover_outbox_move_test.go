package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAnOutboxHandOverReadmitsOnlyOnTheMoveItsEventProves: a lingering tree hands X over. X's local
// cursor is 4. A stop of another source reached X, and Dispatch wrote X's own notice of it at X:6,
// which the daemon has not received. The hand-over write moves X to todo at X:8. The outbox runs
// before X:8 is delivered, and it must open no generation: nothing it read proves a move back to
// todo, and a generation opened at the cursor 4 is one the late notice at X:6 would end. The
// delivered X:8 re-admits X at 8. The late X:6 notice then ends nothing and holds nothing, and a
// notice at X:9 holds the run.
func TestAnOutboxHandOverReadmitsOnlyOnTheMoveItsEventProves(t *testing.T) {
	t.Parallel()
	const root, child, source = "LEGION-207", "LEGION-208", "OTHER-1"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}, phase.Done); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 4}, phase.Planning); err != nil {
			return err
		}
		return records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1})
	}); err != nil {
		t.Fatalf("seed the hand-over: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)

	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	notice := func(seq, bySeq int64) json.RawMessage {
		return issueEvent(child, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	}
	move := nativeStatusMove(child, 8, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(child)}, "todo",
		map[string]any{"parent": root, "rank": "B", "handed_over": true, "labels": []string{dispatch.LegionLabel}})
	queue := nativeStopQueue(t, pool, records, &nativeStopBoard{events: map[int64]json.RawMessage{1006: notice(6, 20), 1009: notice(9, 21)}}, handlers...)
	read := func() *record.Issue { return readIssue(t, pool, child) }
	ends := func() int {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`, child).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Project: "LEGION", Title: child, Status: "in_progress", Parent: &parent, Rank: "B", LastSeq: 4,
		ResolvedRepo: "acme/widgets"}}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
	runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("run the hand-over: %v", err)
	}
	if len(client.handOvers) != 1 {
		t.Fatalf("premise: the outbox wrote hand-overs %v, want one", client.handOvers)
	}
	if got := read(); got.Generation != 1 || got.ReadmittedSeq != 0 {
		t.Fatalf("%s after the outbox's hand-over, before its move at 8 is delivered = %s/%s in tree %s, generation %d, re-admitted at %d; "+
			"want generation 1 with no re-admission until a move back to todo is proven", child, got.Phase, got.Status, got.Tree, got.Generation, got.ReadmittedSeq)
	}

	fact, _, err := intake.DecodeDispatchEvent("LEGION", child, move)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "1008", fact, handlers...); err != nil {
		t.Fatalf("deliver the hand-over's move at 8: %v", err)
	}
	if got := read(); got.Generation != 2 || got.ReadmittedSeq != 8 {
		t.Fatalf("%s after its hand-over's move at 8 = %s/%s in tree %s, generation %d, re-admitted at %d; want generation 2 re-admitted at 8",
			child, got.Phase, got.Status, got.Tree, got.Generation, got.ReadmittedSeq)
	}

	before := ends()
	if err := queue.applyStopReached(ctx, intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}, queue.work.dispatch.IssueEvent); err != nil {
		t.Fatalf("the late notice at 6: %v", err)
	}
	if got, n := read(), ends(); got.StoppedBy != "" || got.Generation != 2 || n != before {
		t.Fatalf("%s after the late notice at 6 = stopped by %q, generation %d, %d end_session rows (were %d); want the run re-admitted at 8 untouched",
			child, got.StoppedBy, got.Generation, n, before)
	}
	if err := queue.applyStopReached(ctx, intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1009, Revision: 9}, queue.work.dispatch.IssueEvent); err != nil {
		t.Fatalf("the notice at 9: %v", err)
	}
	if got := read(); got.StoppedBy != source {
		t.Fatalf("%s after the notice at 9, later than its move at 8 = stopped by %q, generation %d; want it held by %s",
			child, got.StoppedBy, got.Generation, source)
	}
}

// TestARootsCloseTimeHandOverIsWrittenOnlyWhileTheMemberStillLeftItsTree: a root's done queues a
// hand-over of a member whose recorded Dispatch parent is in another tree (HandOverLeft). The outbox
// runs it later. It writes the todo only where the member still carries the legion label, is not
// stopped, and has its parent outside the tree in the Dispatch read the write is made against. A
// member moved back under the old tree, unlabelled or stopped meanwhile is left unwritten and its
// hand-over fence is dropped. Where Dispatch shows a move the daemon has not recorded yet, the read
// decides, in both directions. A move back after the linger window passed is written: the linger's
// expiry queued no second hand-over of a member whose hand-over a lane was writing.
func TestARootsCloseTimeHandOverIsWrittenOnlyWhileTheMemberStillLeftItsTree(t *testing.T) {
	t.Parallel()
	const root, member, elsewhere = "LEGION-207", "LEGION-208", "LEGION-230"
	for _, tc := range []struct {
		name      string
		parent    string
		shown     string
		unlabeled bool
		stopped   bool
		lingerEnd time.Duration
		writes    bool
	}{
		{name: "control: the member's parent is still outside the tree", parent: elsewhere, lingerEnd: time.Hour, writes: true},
		{name: "the member moved back under the old root", parent: root, lingerEnd: time.Hour},
		{name: "the member moved back in Dispatch before the daemon read the move", parent: elsewhere, shown: root, lingerEnd: time.Hour},
		{name: "the member's parent moved out in Dispatch before the daemon read the move", parent: root, shown: elsewhere, lingerEnd: time.Hour, writes: true},
		{name: "the member lost its legion label", parent: elsewhere, unlabeled: true, lingerEnd: time.Hour},
		{name: "the member is stopped", parent: elsewhere, stopped: true, lingerEnd: time.Hour},
		{name: "the member moved back after the linger window passed", parent: root, lingerEnd: -time.Hour, writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			until := time.Now().Add(tc.lingerEnd)
			parent := tc.parent
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}, phase.Done); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: elsewhere, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: elsewhere, Project: "LEGION", Title: elsewhere, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true}, phase.Planning); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: member, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 4, HandedOver: true}, phase.Planning); err != nil {
					return err
				}
				if tc.stopped {
					if _, err := tx.Exec(ctx, `update issues set stopped_by = 'OTHER-1' where key = $1`, member); err != nil {
						return err
					}
				}
				return records.PutHandover(ctx, tx, record.Handover{Issue: member, Tree: root, Generation: 1})
			}); err != nil {
				t.Fatalf("seed the close-time hand-over: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			labels := []string{dispatch.LegionLabel}
			if tc.unlabeled {
				labels = []string{}
			}
			shown, shownSeq := parent, int64(4)
			if tc.shown != "" {
				shown, shownSeq = tc.shown, 5
			}
			client := &outboxDispatch{issue: dispatch.Issue{Key: member, Project: "LEGION", Title: member, Status: "in_progress", Parent: &shown, Rank: "B", LastSeq: shownSeq,
				ResolvedRepo: "acme/widgets", Labels: labels, HandedOver: !tc.unlabeled}}
			write := record.HandOverStatusWrite("todo", "in_progress", root, 1)
			write.HandOverLeft = true
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, member, write, time.Now()))
			runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the close-time hand-over: %v", err)
			}
			if wrote := len(client.handOvers) == 1; wrote != tc.writes || len(client.handOvers) > 1 {
				t.Fatalf("the outbox wrote hand-overs %v for %s; want one written %v", client.handOvers, tc.name, tc.writes)
			}
			if tc.writes {
				return
			}
			var fences int
			if err := pool.QueryRow(ctx, `select count(*) from handovers where issue = $1`, member).Scan(&fences); err != nil {
				t.Fatal(err)
			}
			if fences != 0 {
				t.Fatalf("the hand-over fences of %s after the unwritten hand-over = %d, want it dropped", member, fences)
			}
		})
	}
}
