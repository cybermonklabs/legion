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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAnArchitectClosesItsAdmittedRootBeforeItsFirstPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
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
	var until *time.Time
	if err := pool.QueryRow(context.Background(), "select status, phase, linger_until from issues where key = 'LEGION-1'").Scan(&status, &rootPhase, &until); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if status != "done" || rootPhase != phase.Done || until == nil {
		t.Fatalf("root status=%s phase=%s linger=%v; want done, parked in done, lingering", status, rootPhase, until)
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
	assertOutboxCount(t, pool, "linger_close", 1)
	var reasons []string
	rows, err := pool.Query(context.Background(), "select distinct payload->>'reason' from outbox where kind = 'supervise' and payload->>'op' = 'end_session'")
	if err != nil {
		t.Fatalf("read the suspends: %v", err)
	}
	if reasons, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || fmt.Sprint(reasons) != "[the tree of LEGION-1 lingers]" {
		t.Fatalf("suspend reasons %q, %v; want the linger's", reasons, err)
	}

	apply("done-event", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root", Rank: "U"})
	apply("linger", intake.LingerExpired{Issue: "LEGION-1", Generation: 2})
	want := []string{
		`msg="workflow: issue left the workflow" issue=LEGION-1 tree=LEGION-1 status=done`,
		`msg="workflow: tree lingers" tree=LEGION-1 generation=2 until=2026-09-23T01:00:00.000Z`,
		`msg="workflow: linger closed the tree" tree=LEGION-1 generation=2 issues=1`,
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		got = append(got, line[strings.Index(line, "msg="):])
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAnArchitectClosesItsRootThatWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	since := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress",
		Rank: "U", Awaiting: &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 3, At: since}}}, phase.AwaitingPerson)

	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "close",
		intake.CloseRoot{Issue: "LEGION-1", Reason: "the person answered: close this"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("close = %+v, %v; want it accepted for a root waiting on a person", result.Refusal, err)
	}

	var status string
	var rootPhase phase.Phase
	var until *time.Time
	if err := pool.QueryRow(context.Background(), "select status, phase, linger_until from issues where key = 'LEGION-1'").Scan(&status, &rootPhase, &until); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if status != "done" || rootPhase != phase.Done || until == nil {
		t.Fatalf("root status=%s phase=%s linger=%v; want done, parked in done, lingering", status, rootPhase, until)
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
	assertOutboxCount(t, pool, "linger_close", 1)
}

func TestCloseRootIsRefusedOnceATreeHasStartedOrForAChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue record.Issue
		code  string
	}{
		{"a root in planning, whose branches the close did not read", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Planning, Status: "in_progress"}, intake.CloseBranchesUnread},
		{"a root already lingering", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Admitted, Status: "done", LingerUntil: new(time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC))}, "CLOSE_AFTER_PHASE_STARTED"},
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
			mirrorIssue(t, pool, tc.issue.Key, tc.issue.Status, "legion")
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "close", intake.CloseRoot{Issue: tc.issue.Key, Reason: "moot"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || result.Refusal == nil || result.Refusal.Code != tc.code {
				t.Fatalf("close = %+v, %v; want refused %s", result.Refusal, err, tc.code)
			}
			assertOutboxCount(t, pool, "dispatch_status", 0)
			assertOutboxCount(t, pool, "linger_close", 0)
		})
	}
}

func TestACloseRootsOwnDoneEventLeavesNothingAndItsFactDecides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stands  phase.Phase
		daemon  bool
		refused string
	}{
		{name: "at admitted, the close is taken", stands: phase.Admitted, daemon: true},
		{name: "a first phase started since the route judged it, so its branches went unread", stands: phase.Planning, daemon: true, refused: intake.CloseBranchesUnread},
		{name: "control: a person's done leaves the running tree", stands: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: tc.stands, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, tc.stands)
			seedTreeLifecycle(t, pool, "LEGION-1")
			mirrorIssue(t, pool, "LEGION-1", "in_progress", "legion")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := func(id string, fact intake.Fact) intake.Result {
				t.Helper()
				result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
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

func TestAPhaseChangeIsOneJournalLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, "LEGION-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateOff, slog.New(slog.NewTextHandler(&logged, nil)))
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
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
			result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot"}, engine, admissionStub{})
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
