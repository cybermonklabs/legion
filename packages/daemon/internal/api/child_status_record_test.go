package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	statusRoot  = "LEGION-208"
	statusChild = "LEGION-209"
)

func statusHarness(t *testing.T, configure ...func(*Options)) (*harness, []intake.Handler, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	handlers, engine := statusHandlers(records)
	statuses := &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: handlers, Completions: workflowCompletions(h, records, engine), Dispatch: statuses, PrepareRepository: testRepositories.prepare,
		Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}
	for _, change := range configure {
		change(&opts)
	}
	h.serveWith(opts)
	root := statusRoot
	h.recordIssue(record.Issue{Key: statusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot,
		Project: testDispatchProject, Title: statusRoot, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 3})
	h.recordIssue(record.Issue{Key: statusChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &root,
		Project: testDispatchProject, Title: "the child", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 4})
	approved := 1
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: statusRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		return records.PutGate(context.Background(), tx, record.DesignGate{Issue: statusRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree: %v", err)
	}
	h.openTree(t, testDispatchProject, statusRoot)
	statuses.issues = map[string]dispatch.Issue{
		statusRoot:  {Key: statusRoot, ResolvedRepo: "acme/widgets", Title: statusRoot, Status: "in_progress", Rank: "A", Labels: []string{"legion"}, HandedOver: true, LastSeq: 3},
		statusChild: {Key: statusChild, ResolvedRepo: "acme/widgets", Title: "the child", Status: "in_progress", Parent: &root, Rank: "B", LastSeq: 4},
	}
	return h, handlers, statuses
}

func statusHandlers(records record.Store) ([]intake.Handler, *workflow.Engine) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quiet, workflowtest.Core)
	return []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admit.New(records, engine, 2, testDispatchProject, quiet)}, engine
}

func superviseRows(t *testing.T, h *harness, op string, role claim.Role) int {
	t.Helper()
	var rows int
	if err := h.store.Pool().QueryRow(context.Background(),
		`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = $2 and payload->>'role' = $3
			and (payload->>'op' <> 'start' or coalesce(payload->>'task', '') <> '')`,
		statusChild, op, string(role)).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows of %s: %v", op, role, err)
	}
	return rows
}

func recordedChild(t *testing.T, h *harness, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return got
}

func outboxRows(t *testing.T, h *harness, issue string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, err := tx.Query(ctx, `select kind, count(*) from outbox where issue = $1 group by kind`, issue)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var kind string
			var count int
			if err := found.Scan(&kind, &count); err != nil {
				return err
			}
			rows[kind] = count
		}
		return found.Err()
	}); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return rows
}

func requireChildCloseAdvice(t *testing.T, text string) {
	t.Helper()
	const advice = "Its architect stops the child's remaining tasks with stop_task, which holds the child; to close it, ask the project controller (escalate) or a person to set it to done in Dispatch."
	if !strings.Contains(text, advice) {
		t.Errorf("the response does not tell the child's architect to stop its tasks and ask a person to close it: %q", text)
	}
	for _, retired := range []string{"park_child", "release_children", "rerun_child", "set_status", "/children/park", "legion issue status"} {
		if strings.Contains(text, retired) {
			t.Errorf("the response names the retired route or operation %q: %s", retired, text)
		}
	}
}

func TestTheRemovedChildRouteExplainsHowTheChildCloses(t *testing.T) {
	t.Parallel()
	h, _, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	grant := architect.grant(t)
	count := func(table string) int {
		t.Helper()
		var rows int
		if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from "+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	child, outbox, facts := recordedChild(t, h, statusChild), count("outbox"), count("processed_events")

	for _, tc := range []struct {
		name string
		body any
	}{
		{name: "an architect's request for its running child", body: map[string]any{"grantId": grant, "issue": statusChild}},
		{name: "no body"},
		{name: "a body that does not decode", body: `{"grantId":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := refused(t, h.request(http.MethodPost, "/legion/v1/children/park", tc.body, nil), http.StatusGone, "ROUTE_REMOVED")
			if want := "This route is removed. " + record.EndChildRule; text != want {
				t.Errorf("the response = %q, want the removal notice and the end-child instructions", text)
			}
			requireChildCloseAdvice(t, text)
		})
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
	}
	if after := recordedChild(t, h, statusChild); !reflect.DeepEqual(after, child) {
		t.Fatalf("the child after the refusals = %#v, want it as before, %#v", after, child)
	}
	if after := count("outbox"); after != outbox {
		t.Fatalf("outbox rows after the refusals = %d, want the %d before them", after, outbox)
	}
	if after := count("processed_events"); after != facts {
		t.Fatalf("applied facts after the refusals = %d, want the %d before them", after, facts)
	}
}

func TestOwningArchitectBacklogAndDispatchTodoRestartTheChild(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	planners := superviseRows(t, h, "start", claim.RolePlanner)

	dispatchStatusMove(t, h, handlers, statuses, statusChild, "todo")
	waiting := recordedChild(t, h, statusChild)
	if waiting == nil || waiting.Phase != phase.Admitted || waiting.Status != "todo" || waiting.Generation != 2 || waiting.LastDispatchSeq != 6 {
		t.Fatalf("the child's Dispatch event left %#v, want generation 2 waiting for admission at sequence 6", waiting)
	}
	testrank.Drain(t, h.store.Pool(), handlers...)
	restarted := recordedChild(t, h, statusChild)
	if restarted == nil || restarted.Phase != phase.Planning || restarted.Status != "in_progress" || restarted.LastDispatchSeq != 6 || restarted.Generation != 2 {
		t.Fatalf("the child after its todo = %#v, want generation 2 planning at sequence 6", restarted)
	}
	if got := superviseRows(t, h, "start", claim.RolePlanner); got != planners+1 {
		t.Fatalf("planner start rows = %d, want one more than the %d before the todo", got, planners)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("the daemon wrote status synchronously: %#v", statuses.writes)
	}
}

func TestVerificationParkKeepsItsWaitForAControllerWrite(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		for _, byController := range []bool{true, false} {
			actor := "person"
			if byController {
				actor = "controller"
			}
			t.Run(status+" by "+actor, func(t *testing.T) {
				h, handlers, statuses := statusHarness(t)
				setIssue(t, h, statusChild, func(row *record.Issue) {
					row.Phase, row.Status, row.DispatchStatus = phase.Verifying, "testing", "testing"
				})
				if byController {
					statuses.moved(statusChild, status)
					event := intake.ObservedIssue(statuses.issues[statusChild])
					event.Observed, event.Type, event.StatusChanged = false, "issue.updated", true
					event.ActorSession, event.Requester = "session-controller", claim.RoleController
					event.StatusMoveSeq = event.Seq
					if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "controller-park", event, handlers...); err != nil {
						t.Fatalf("apply the controller's park: %v", err)
					}
					settleOwedPasses(t, h.store.Pool(), handlers...)
				} else {
					dispatchStatusMove(t, h, handlers, statuses, statusChild, status)
				}
				var setBacks int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status'
					and payload->>'kind' = $2 and payload->>'status' = 'testing'`, statusChild, string(record.ReassertStatusRow)).Scan(&setBacks); err != nil {
					t.Fatalf("count the set-backs of %s: %v", statusChild, err)
				}
				want := phase.Done
				if byController {
					want = phase.Verifying
				}
				if got := recordedChild(t, h, statusChild); got == nil || got.Phase != want || got.Status != status || got.ClosedOnChecksAt != nil || setBacks != 0 {
					t.Fatalf("the child after %s's %s = %#v with %d set-backs, want %s without a checks close or set-back", actor, status, got, setBacks, want)
				}
			})
		}
	}
}

func TestTheRootRequiredRefusalExplainsHowTheChildCloses(t *testing.T) {
	t.Parallel()
	h, handlers, _ := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	for _, tc := range []struct {
		name string
		text func(t *testing.T) string
	}{
		{"the API", func(t *testing.T) string {
			return refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": statusChild, "reason": "moot",
			}, nil), http.StatusForbidden, "ROOT_REQUIRED")
		}},
		{"the workflow", func(t *testing.T) string {
			result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "api", "close-a-child", intake.CloseRoot{Issue: statusChild, Reason: "moot"}, handlers...)
			if err != nil || result.Refusal == nil || result.Refusal.Code != "ROOT_REQUIRED" {
				t.Fatalf("the close fact of %s = %+v, %v; want ROOT_REQUIRED", statusChild, result.Refusal, err)
			}
			return result.Refusal.Message
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text(t)
			if !strings.Contains(text, record.EndChildRule) {
				t.Errorf("ROOT_REQUIRED from %s omits the end-child instructions: %q", tc.name, text)
			}
			requireChildCloseAdvice(t, text)
		})
	}
}
