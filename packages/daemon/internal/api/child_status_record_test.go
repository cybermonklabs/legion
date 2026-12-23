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

// statusRoot and statusChild are the live tree and the running child these tests move.
const (
	statusRoot  = "LEGION-208"
	statusChild = "LEGION-209"
)

// statusHarness runs the mirror, workflow and admission over a live tree with one child.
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

// statusHandlers is the handler chain statusHarness serves (daemon/workflow.go): the blockers
// mirror, the workflow engine and admission, all over records, with an admission cap of 2, the
// engine and admission logging nowhere; and the engine, which the server's completion runner reuses.
func statusHandlers(records record.Store) ([]intake.Handler, *workflow.Engine) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quiet, workflowtest.Core)
	return []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admit.New(records, engine, 2, testDispatchProject, quiet)}, engine
}

// superviseRows counts the child's queued supervise rows of op for role. A phase worker's start
// is one row, which carries the task and waits for the issue's admission slot
// (workflow.StartOrOwe); a start with no task at all is a role admission brings back beside it,
// which these tests do not count, as every other assertion about a start in this tree does not.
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

// An older plugin still offers its agents an operation that called a child route this daemon no
// longer serves. The route stays registered only to refuse that call: 410 ROUTE_REMOVED, with a
// reason that says which status to write on the child in Dispatch, followed by the rules of that
// write (record.EndChildRule), so the older plugin's tool shows its agent what to do instead. The
// refusal reads no body, so a call with no body or with a body that does not decode gets the same
// answer. It changes nothing: no Dispatch write, no change to the child's record, no outbox row
// and no fact applied.
func TestTheRemovedChildRouteAnswersWithTheStatusWrite(t *testing.T) {
	h, _, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	grant := architect.grant(t)
	const reason = "This route is removed. Write backlog, icebox or done on the child in Dispatch (dispatch issue-update --issue <KEY> --status <status>). " +
		"Add --reason when the status is done. The daemon takes the move from the Dispatch event of that write. " + record.EndChildRule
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
			refusedSaying(t, h.request(http.MethodPost, "/legion/v1/children/park", tc.body, nil), http.StatusGone, "ROUTE_REMOVED", reason)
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

// The rules for ending a child, and the sentence on a status the daemon has not taken yet, are
// each one text in two languages. The daemon's refusals and notices over children carry
// record.EndChildRule and record.StatusNotTakenYet, and the legion tool's description
// (`packages/pi-legion/src/tools.ts`) carries the same words. This golden is where the two meet,
// as stale-entry.json is for HANDOFF_STALE_ENTRY: `packages/pi-legion/src/tools.test.ts` holds the
// description to the file. So a word changed on the Go side fails here until the fixture is
// written again (`go test ./internal/api/ -update`), and then fails there until the tool's text
// says it too.
func TestTheEndChildRuleGolden(t *testing.T) {
	golden(t, "end-child-rule.json", map[string]string{"rule": record.EndChildRule, "notTakenYet": record.StatusNotTakenYet})
}

func TestOwningArchitectBacklogAndDispatchTodoRestartTheChild(t *testing.T) {
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	planners := superviseRows(t, h, "start", claim.RolePlanner)

	dispatchStatusMove(t, h, handlers, statuses, statusChild, "todo")
	waiting := recordedChild(t, h, statusChild)
	if waiting == nil || waiting.Phase != phase.Admitted || waiting.Status != "todo" || waiting.Generation != 2 || waiting.LastDispatchSeq != 6 {
		t.Fatalf("the child's Dispatch event left %#v, want generation 2 waiting for admission at sequence 6", waiting)
	}
	// This fixture has no Dispatch rank reader to place the child in the admission line.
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

// close_root ends only a tree root. Its refusal of a child tells the architect how a child leaves
// the workflow instead: by the status write of the architect that owns it, in Dispatch
// (record.EndChildRule), and never by an operation the daemon no longer serves (dispatch://INFRA-3178
// R6). Each check that refuses it says so: the route's check of the issue the request names
// (rootArchitectOf), and the workflow's check of the record the close fact reads (workflow's
// closeRootRefusal, which closeRoot calls). Each row holds only that much of the wording.
func TestTheRootRequiredRefusalNamesTheStatusWrite(t *testing.T) {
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
			if !strings.Contains(text, "dispatch issue-update") || !strings.Contains(text, "--status done") {
				t.Errorf("ROOT_REQUIRED from %s says %q, want it to name the architect's status write (dispatch issue-update … --status done)", tc.name, text)
			}
			for _, retired := range []string{"park_child", "release_children", "rerun_child", "set_status", "/children/park", "legion issue status"} {
				if strings.Contains(text, retired) {
					t.Errorf("ROOT_REQUIRED from %s names the retired route or operation %q: %s", tc.name, retired, text)
				}
			}
		})
	}
}
