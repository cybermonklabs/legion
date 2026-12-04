package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root architect whose human decided no change at the design gate ends its root while the root
// is admitted: the daemon queues done to Dispatch with the architect's reason, which the write
// posts first, and the root keeps its phase and its status until Dispatch shows it done (R24 of
// dispatch://INFRA-3320: a close Dispatch may refuse changes nothing). That done, the echo of the
// write, ends the run: the root moves to phase done and leaves Legion's work as any close does
// (leave), its claims close, and no deadline is armed for anything. The journal follows the close.
func TestAnArchitectClosesItsAdmittedRootBeforeItsFirstPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), pool, "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}
	rootIs := func(wantStatus string, wantPhase phase.Phase) {
		t.Helper()
		if root := storedIssue(t, pool, "LEGION-1"); root.Status != wantStatus || root.Phase != wantPhase {
			t.Fatalf("root status=%s phase=%s; want %s, %s", root.Status, root.Phase, wantStatus, wantPhase)
		}
	}

	if result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "the human decided no change is needed"}); result.Refusal != nil {
		t.Fatalf("close refused: %+v", result.Refusal)
	}
	rootIs("in_progress", phase.Admitted)
	if got, want := statusWrites(t, pool, "LEGION-1"), []record.StatusWrite{record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: the human decided no change is needed", 2)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status writes %+v; want the close of generation 2, done over in_progress with the architect's reason, %+v", got, want)
	}
	assertOutboxCount(t, pool, "issue_suspend", 0)

	apply("done-event", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root", Rank: "U"})
	rootIs("done", phase.Done)
	assertOutboxCount(t, pool, "issue_suspend", 1)
	want := []string{
		`msg="workflow: the daemon's close of an issue is queued" issue=LEGION-1 kind=close_root generation=2 entry=1`,
		`msg="workflow: phase changed" issue=LEGION-1 tree=LEGION-1 from=admitted to=done trigger=close_root status=done`,
		`msg="workflow: issue left Legion's work" issue=LEGION-1 status=done phase=done`,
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
// admitted — so the answer "close this" ends it the same way: the reason posted, done written over
// the status the record kept, and the root leaves its wait once Dispatch shows it done. Before,
// close_root refused it as a tree past its first phase, and the only way out was a person's own
// status write (dispatch://INFRA-545).
func TestAnArchitectClosesItsRootThatWaitsOnAPerson(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	since := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress",
		Rank: "U", Awaiting: &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 3, At: since}}})
	engine := testEngine(config.DesignGateRootIssues, nil)

	result, err := intake.ApplyFact(context.Background(), pool, "api", "close",
		intake.CloseRoot{Issue: "LEGION-1", Reason: "the person answered: close this"}, engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("close = %+v, %v; want it accepted for a root waiting on a person", result.Refusal, err)
	}
	if root := storedIssue(t, pool, "LEGION-1"); root.Phase != phase.AwaitingPerson || root.Status != "in_progress" || root.Awaiting == nil {
		t.Fatalf("the root before Dispatch shows done = phase %s, status %s, awaiting %+v; want its wait kept", root.Phase, root.Status, root.Awaiting)
	}
	if got, want := statusWrites(t, pool, "LEGION-1"), []record.StatusWrite{record.CloseStatusWrite("done", "in_progress", "Closed by its architect before its first phase: the person answered: close this", 1)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status writes %+v; want the close of generation 1, done over in_progress with the architect's reason, %+v", got, want)
	}

	landClose(t, pool, engine, "LEGION-1")
	if root := storedIssue(t, pool, "LEGION-1"); root.Phase != phase.Done || root.Status != "done" || root.Awaiting != nil {
		t.Fatalf("the root once Dispatch shows done = phase %s, status %s, awaiting %+v; want done with no wait", root.Phase, root.Status, root.Awaiting)
	}
}

// close_root ends a root only while it has started no phase, and only a root: past that the root
// ends through its workflow or a human, and a child leaves by the status its owning architect
// writes on it in Dispatch.
func TestCloseRootIsRefusedOnceATreeHasStartedOrForAChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue record.Issue
		code  string
	}{
		{"a root in planning", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Planning, Status: "in_progress"}, "CLOSE_AFTER_PHASE_STARTED"},
		{"a root moved to backlog", record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Phase: phase.Admitted, Status: "backlog"}, "CLOSE_AFTER_PHASE_STARTED"},
		{"a child", record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Parent: new("LEGION-1"), Phase: phase.Admitted, Status: "in_progress"}, "ROOT_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.issue.Key != "LEGION-1" {
				seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
			}
			tc.issue.Project, tc.issue.Title, tc.issue.Generation, tc.issue.Rank = "LEGION", tc.issue.Key, 1, "V"
			seedIssue(t, pool, tc.issue)
			result, err := intake.ApplyFact(context.Background(), pool, "api", "close", intake.CloseRoot{Issue: tc.issue.Key, Reason: "moot"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || result.Refusal == nil || result.Refusal.Code != tc.code {
				t.Fatalf("close = %+v, %v; want refused %s", result.Refusal, err, tc.code)
			}
			assertOutboxCount(t, pool, "dispatch_status", 0)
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: tc.stands, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1})
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := func(id string, fact intake.Fact) intake.Result {
				t.Helper()
				result, err := intake.ApplyFact(context.Background(), pool, "api", id, fact, engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
				return result
			}

			apply("done-event", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root",
				Rank: "U", DaemonActor: tc.daemon})
			after := *issueRecord(t, pool, "LEGION-1")
			if !tc.daemon {
				if record.InLegionsWork(after) {
					t.Fatalf("after a person's done, LEGION-1 = %+v, want it out of the workflow", after)
				}
				return
			}
			if !record.InLegionsWork(after) || after.Phase != tc.stands {
				t.Fatalf("after the close's own done event, LEGION-1 = %+v, want it still in the workflow at %s", after, tc.stands)
			}

			result := apply("close", intake.CloseRoot{Issue: "LEGION-1", Reason: "the human decided no change is needed", Written: 2})
			var closes int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'dispatch_message' and payload->>'body' like 'Closed by its architect%'").Scan(&closes); err != nil {
				t.Fatalf("count the close rows: %v", err)
			}
			if tc.refused != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.refused || closes != 0 || !record.InLegionsWork(*issueRecord(t, pool, "LEGION-1")) {
					t.Fatalf("the close = %+v with %d close rows, want refused %s, none queued and the tree still running", result.Refusal, closes, tc.refused)
				}
				return
			}
			if result.Refusal != nil || closes != 1 || record.InLegionsWork(*issueRecord(t, pool, "LEGION-1")) {
				t.Fatalf("the close = %+v with %d close rows, want it taken, one close row with its reason, and the tree out of the workflow", result.Refusal, closes)
			}
		})
	}
}

// Every phase change is one journal line once its fact commits: the issue, its tree, the phases it
// moved between, the trigger, and the status it now holds. Here the design gate is off, so the
// architect's registration opens it and the admitted root moves to planning.
func TestAPhaseChangeIsOneJournalLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateOff, slog.New(slog.NewTextHandler(&logged, nil)))
	if _, err := intake.ApplyFact(context.Background(), pool, "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1}, engine, admissionStub{}); err != nil {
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
	if want := `msg="workflow: phase changed" issue=LEGION-1 tree=LEGION-1 from=admitted to=planning trigger=gate_opened status=in_progress`; fmt.Sprint(got) != "["+want+"]" {
		t.Fatalf("phase lines %q, want %q", got, want)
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: tc.stands, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1})
			engine := testEngine(config.DesignGateRootIssues, nil)
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				row, err := record.NewFencedRow(ctx, tx, record.NewStore(), "LEGION-1",
					record.ReassertStatusWrite("in_progress", "done", 1), time.Now().UTC())
				if err != nil {
					return err
				}
				return record.NewStore().Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatalf("queue the route's set-back: %v", err)
			}
			result, err := intake.ApplyFact(ctx, pool, "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot", Written: 2}, engine, admissionStub{})
			if err != nil {
				t.Fatalf("apply the close: %v", err)
			}
			var setBacks, closes int
			if err := pool.QueryRow(ctx, `select
				count(*) filter (where kind = 'dispatch_status' and payload->>'kind' = $1),
				count(*) filter (where kind = 'dispatch_message' and payload->>'body' like 'Closed by its architect%')
				from outbox where issue = 'LEGION-1'`, string(record.ReassertStatusRow)).Scan(&setBacks, &closes); err != nil {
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
