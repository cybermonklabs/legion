package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root architect whose human decided no change at the design gate ends its tree while the root
// is admitted: the daemon queues its own close, done with the architect's reason, whose row posts
// the reason on the issue (after the close_root route's own done write in Dispatch), and the tree
// leaves the workflow as at any close, with its close queued due at once. The journal follows the
// tree: the root's leave with its status, the queued close of its tree, and that close once its row
// runs. The Dispatch event the daemon's own write brings back changes nothing and logs nothing
// more.
func TestAnArchitectClosesItsAdmittedRootBeforeItsFirstPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}

	if result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "the human decided no change is needed"}); result.Refusal != nil {
		t.Fatalf("close refused: %+v", result.Refusal)
	}
	var status string
	var rootPhase phase.Phase
	if err := pool.QueryRow(context.Background(), "select status, phase from issues where key = 'LEGION-1'").Scan(&status, &rootPhase); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if status != "done" || rootPhase != phase.Done {
		t.Fatalf("root status=%s phase=%s; want done, parked in done", status, rootPhase)
	}
	var write record.StatusWrite
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'status', payload->>'observedStatus', payload->>'reason',
		coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status'`).
		Scan(&write.Kind, &write.Status, &write.ObservedStatus, &write.Reason, &write.CloseGeneration); err != nil {
		t.Fatalf("read the status write: %v", err)
	}
	if write != record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: the human decided no change is needed", 2) {
		t.Fatalf("status write %+v; want the close of generation 2, done over in_progress with the architect's reason", write)
	}
	if closes := issueOutboxOf(t, pool, "LEGION-1", string(record.OutboxKindCloseTree)); len(closes) != 1 || !closes[0].nextAt.Equal(engine.now()) {
		t.Fatalf("the root's close_tree rows = %+v, want one due at once, %s", closes, engine.now())
	}
	var reasons []string
	rows, err := pool.Query(context.Background(), "select distinct payload->>'reason' from outbox where kind = 'supervise' and payload->>'op' = 'suspend'")
	if err != nil {
		t.Fatalf("read the suspends: %v", err)
	}
	if reasons, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || fmt.Sprint(reasons) != "[the tree of LEGION-1 left the workflow]" {
		t.Fatalf("suspend reasons %q, %v; want the tree's leave", reasons, err)
	}

	apply("done-event", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root", Rank: "U"})
	apply(CloseTreeEventID("LEGION-1", 2), intake.CloseTree{Issue: "LEGION-1", Generation: 2})
	want := []string{
		`msg="workflow: issue left the workflow" issue=LEGION-1 tree=LEGION-1 status=done`,
		`msg="workflow: the close of the tree is queued" tree=LEGION-1 generation=2`,
		`msg="workflow: the tree closed" tree=LEGION-1 generation=2 issues=1`,
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		got = append(got, line[strings.Index(line, "msg="):])
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A root waiting on a person has started no phase either — it reaches awaiting_person only from
// admitted — so the answer "close this" ends its tree the same way: the reason posted, done
// written over the status the record kept, and the close of the tree queued. Before, close_root
// refused it as a tree past its first phase, and the only way out was a person's own status write
// (dispatch://INFRA-545).
func TestAnArchitectClosesItsRootThatWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	since := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress",
		Rank: "U", Awaiting: &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 3, At: since}}}, phase.AwaitingPerson)

	result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "close",
		intake.CloseRoot{Issue: "LEGION-1", Reason: "the person answered: close this"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("close = %+v, %v; want it accepted for a root waiting on a person", result.Refusal, err)
	}

	var status string
	var rootPhase phase.Phase
	if err := pool.QueryRow(context.Background(), "select status, phase from issues where key = 'LEGION-1'").Scan(&status, &rootPhase); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if status != "done" || rootPhase != phase.Done {
		t.Fatalf("root status=%s phase=%s; want done, parked in done", status, rootPhase)
	}
	var write record.StatusWrite
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'status', payload->>'observedStatus', payload->>'reason',
		coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status'`).
		Scan(&write.Kind, &write.Status, &write.ObservedStatus, &write.Reason, &write.CloseGeneration); err != nil {
		t.Fatalf("read the status write: %v", err)
	}
	if write != record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: the person answered: close this", 1) {
		t.Fatalf("status write %+v; want the close of generation 1, done over in_progress with the architect's reason", write)
	}
	assertOutboxCount(t, pool, string(record.OutboxKindCloseTree), 1)
}

// close_root ends a tree only while its root has started no phase, and only a root: past that the
// tree ends through its workflow or a human, and a child closes from its merge and its checks, or
// by the controller or a person (record.EndChildRule).
func TestCloseRootIsRefusedOnceATreeHasStartedOrForAChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue record.Issue
		code  string
	}{
		{"a root in planning", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Planning, Status: "in_progress"}, "CLOSE_AFTER_PHASE_STARTED"},
		{"a root whose tree already left the workflow", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Done, Status: "done"}, "CLOSE_AFTER_PHASE_STARTED"},
		{"a root moved to backlog", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Admitted, Status: "backlog"}, "CLOSE_AFTER_PHASE_STARTED"},
		{"a child", record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Parent: new("LEGION-1"), Phase: phase.Admitted, Status: "in_progress"}, "ROOT_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.issue.Key != "LEGION-1" {
				seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
			}
			tc.issue.Project, tc.issue.Title, tc.issue.Generation, tc.issue.Rank = "LEGION", tc.issue.Key, 1, "V"
			seedAt(t, pool, tc.issue, tc.issue.Phase)
			result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "close", intake.CloseRoot{Issue: tc.issue.Key, Reason: "moot"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || result.Refusal == nil || result.Refusal.Code != tc.code {
				t.Fatalf("close = %+v, %v; want refused %s", result.Refusal, err, tc.code)
			}
			assertOutboxCount(t, pool, "dispatch_status", 0)
			assertOutboxCount(t, pool, string(record.OutboxKindCloseTree), 0)
		})
	}
}

// The close_root route writes done in Dispatch before it applies its fact, so the event of that
// write can reach the record first. It leaves nothing while the record holds the root in the
// workflow (closeRootWriteAhead), and the fact alone decides: at admitted the close is taken and
// queues its close row; once the root's first phase started after the route's judgement, the close
// is refused CLOSE_AFTER_PHASE_STARTED and the tree runs on, for the route to write the status
// back. The control: the same done written by a person leaves the running tree.
func TestACloseRootsOwnDoneEventLeavesNothingAndItsFactDecides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stands  phase.Phase
		daemon  bool
		refused string
	}{
		{name: "at admitted, the close is taken", stands: phase.Admitted, daemon: true},
		{name: "a first phase started since the judgement, the close is refused", stands: phase.Planning, daemon: true, refused: "CLOSE_AFTER_PHASE_STARTED"},
		{name: "control: a person's done leaves the running tree", stands: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: tc.stands, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, tc.stands)
			seedTreeLifecycle(t, pool, "LEGION-1")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := func(id string, fact intake.Fact) intake.Result {
				t.Helper()
				result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
				return result
			}

			apply("done-event", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root",
				Rank: "U", DaemonActor: tc.daemon})
			after := *issueRecord(t, pool, "LEGION-1")
			if !tc.daemon {
				if record.InWorkflow(after) {
					t.Fatalf("after a person's done, LEGION-1 = %+v, want it out of the workflow", after)
				}
				return
			}
			if !record.InWorkflow(after) || after.Phase != tc.stands {
				t.Fatalf("after the close's own done event, LEGION-1 = %+v, want it still in the workflow at %s", after, tc.stands)
			}

			result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "the human decided no change is needed"})
			var closes int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'dispatch_status' and payload->>'kind' = $1", string(record.CloseStatusRow)).Scan(&closes); err != nil {
				t.Fatalf("count the close rows: %v", err)
			}
			if tc.refused != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.refused || closes != 0 || !record.InWorkflow(*issueRecord(t, pool, "LEGION-1")) {
					t.Fatalf("the close = %+v with %d close rows, want refused %s, none queued and the tree still running", result.Refusal, closes, tc.refused)
				}
				return
			}
			if result.Refusal != nil || closes != 1 || record.InWorkflow(*issueRecord(t, pool, "LEGION-1")) {
				t.Fatalf("the close = %+v with %d close rows, want it taken, one close row with its reason, and the tree out of the workflow", result.Refusal, closes)
			}
		})
	}
}

// Every phase change is one journal line once its fact commits, naming the issue, tree, phases,
// trigger and resulting status. Here the design gate is off, so the architect's registration
// opens it and the admitted root moves to planning.
func TestAPhaseChangeIsOneJournalLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, "LEGION-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateOff, slog.New(slog.NewTextHandler(&logged, nil)))
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	// The gate's opening releases the root; the waiting line starts its first phase.
	startUnblockedChildren(t, pool, engine)
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if strings.Contains(line, `msg="workflow: phase changed"`) {
			got = append(got, line[strings.Index(line, "msg="):])
		}
	}
	if len(got) != 1 {
		t.Fatalf("phase lines %q, want one, of the move from admitted to planning", got)
	}
	for _, attr := range []string{" issue=LEGION-1 ", " tree=LEGION-1 ", " from=admitted ", " to=planning ", " trigger=gate_opened ", " status=in_progress "} {
		if !strings.Contains(got[0]+" ", attr) {
			t.Fatalf("the phase line %q, want it to carry %q", got[0], strings.TrimSpace(attr))
		}
	}
}

// The close_root route queues the daemon's set-back of the old status before its Dispatch write
// (the API's queueSetBack). A close that is taken drops it, with every status row queued for the
// root before its own close row, so the set-back cannot run after the close and write the old
// status over it: for in_progress that reopens the root, for todo it re-admits the closed tree. The
// control, a close refused at a started root, leaves the set-back standing, the undo of a write
// back that could not be made.
func TestATakenCloseDropsTheSetBackItsRouteQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stands phase.Phase
		taken  bool
	}{
		{name: "a close that is taken", stands: phase.Admitted, taken: true},
		{name: "control: a close refused at a started root", stands: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: tc.stands, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, tc.stands)
			seedTreeLifecycle(t, pool, "LEGION-1")
			engine := testEngine(config.DesignGateRootIssues, nil)
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				row, err := record.NewOutboxRow("LEGION-1", record.ReassertStatusWrite("in_progress", "done", 1), time.Now().UTC())
				if err != nil {
					return err
				}
				return record.NewStore().Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatalf("queue the route's set-back: %v", err)
			}
			result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot"}, engine, admissionStub{})
			if err != nil {
				t.Fatalf("apply the close: %v", err)
			}
			var setBacks, closes int
			if err := pool.QueryRow(ctx, "select count(*) filter (where payload->>'kind' = $1), count(*) filter (where payload->>'kind' = $2) from outbox where issue = 'LEGION-1' and kind = 'dispatch_status'",
				string(record.ReassertStatusRow), string(record.CloseStatusRow)).Scan(&setBacks, &closes); err != nil {
				t.Fatalf("count LEGION-1's status rows: %v", err)
			}
			if tc.taken && (result.Refusal != nil || setBacks != 0 || closes != 1) {
				t.Fatalf("the close = %+v with %d set-backs and %d close rows, want it taken, the set-back dropped and the one close row", result.Refusal, setBacks, closes)
			}
			if !tc.taken && (result.Refusal == nil || setBacks != 1 || closes != 0) {
				t.Fatalf("the close = %+v with %d set-backs and %d close rows, want it refused and the set-back standing", result.Refusal, setBacks, closes)
			}
		})
	}
}
