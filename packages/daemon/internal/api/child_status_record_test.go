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
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	statusRoot  = "LEGION-208"
	statusChild = "LEGION-209"
)

func statusHarness(t *testing.T, configure ...func(*Options)) (*harness, []intake.Handler, *statusRecorder) {
	t.Helper()
	return statusHarnessOver(t, nil, configure...)
}

func statusHarnessOver(t *testing.T, over func(*statusRecorder) dispatch.Client, configure ...func(*Options)) (*harness, []intake.Handler, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	handlers, engine := statusHandlers(records)
	statuses := &statusRecorder{}
	var served dispatch.Client = statuses
	if over != nil {
		served = over(statuses)
	}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: handlers, Completions: workflowCompletions(h, records, engine), Dispatch: served, PrepareRepository: testRepositories.prepare,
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

func statusEcho(seq int64, status string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: statusChild, Seq: seq, Type: "issue.updated", Status: status, Title: "the child", Parent: statusRoot, Rank: "B",
		ResolvedRepo: "acme/widgets", DaemonActor: true, ClaimKnown: true}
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

func assertEchoChangesNothing(t *testing.T, h *harness, handlers []intake.Handler, echo intake.DispatchIssue) {
	t.Helper()
	before, rows := recordedChild(t, h, statusChild), outboxRows(t, h, statusChild)
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", "echo", echo, handlers...); err != nil {
		t.Fatalf("apply the echo of the route's own write: %v", err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	if after := recordedChild(t, h, statusChild); !reflect.DeepEqual(after, before) {
		t.Fatalf("the child after its own write's echo = %#v, want it as the route left it, %#v", after, before)
	}
	if after := outboxRows(t, h, statusChild); !reflect.DeepEqual(after, rows) {
		t.Fatalf("the child's outbox rows after its own write's echo = %v, want the %v the route left", after, rows)
	}
}

func TestTheRemovedChildRouteAnswersWithTheStatusWrite(t *testing.T) {
	t.Parallel()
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

func TestTheOwningArchitectsBacklogThenRerunChildRestartsTheChild(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	backlog := intake.DispatchIssue{Key: statusChild, Seq: 5, Type: "issue.updated", Status: "backlog", Title: "the child", Parent: statusRoot, Rank: "B",
		ResolvedRepo: "acme/widgets", ActorSession: architect.session}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", "owner-backlog", backlog, handlers...); err != nil {
		t.Fatalf("apply the root architect's backlog of the child: %v", err)
	}
	shown := statuses.issues[statusChild]
	shown.Status, shown.LastSeq = "backlog", 5
	statuses.issues[statusChild] = shown
	out := recordedChild(t, h, statusChild)
	if out == nil || out.Phase != phase.Done || out.Status != "backlog" || out.LastDispatchSeq != 5 || out.Generation != 1 {
		t.Fatalf("the child after its owning architect's backlog = %#v, want it out of the workflow (phase done, status backlog) at the write's sequence 5", out)
	}
	planners := superviseRows(t, h, "start", claim.RolePlanner)

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("rerun = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	if want := []statusWrite{{issue: statusChild, status: "todo", seq: 5}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %#v, want %#v: the architect's own backlog is no write of the daemon", statuses.writes, want)
	}
	rerun := recordedChild(t, h, statusChild)
	if rerun == nil || rerun.Phase != phase.Planning || rerun.Status != "in_progress" || rerun.LastDispatchSeq != 6 || rerun.Generation != 2 {
		t.Fatalf("the child's record once rerun_child answered = %#v, want its next run (generation 2) planning, in_progress as planning's status, at its write's sequence 6", rerun)
	}
	if got := superviseRows(t, h, "start", claim.RolePlanner); got != planners+1 {
		t.Fatalf("planner start rows = %d, want the rerun to start the planner once more than the %d before it", got, planners)
	}

	assertEchoChangesNothing(t, h, handlers, statusEcho(6, "todo"))
}

func TestControllerStatusParksTheRecordWithoutWaitingForItsDispatchEvent(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	grant := controllerGrant(t, h)

	recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{GrantID: grant.GrantID, Issue: statusChild, Status: "backlog", ExpectedSequence: 4}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("set_status = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if len(statuses.writes) != 1 || statuses.writes[0] != (statusWrite{issue: statusChild, status: "backlog", seq: 4}) {
		t.Fatalf("Dispatch writes = %#v, want the child's backlog", statuses.writes)
	}
	parked := recordedChild(t, h, statusChild)
	if parked == nil || parked.Phase != phase.Done || parked.Status != "backlog" || parked.LastDispatchSeq != 5 {
		t.Fatalf("the child's record once set_status answered = %#v, want it parked at its write's sequence 5", parked)
	}
	if got := superviseRows(t, h, "end_session", claim.RolePlanner); got != 1 {
		t.Fatalf("planner suspend rows = %d, want the move to stop the planner once", got)
	}

	assertEchoChangesNothing(t, h, handlers, statusEcho(5, "backlog"))
}

func TestTheRootRequiredRefusalNamesTheStatusWrite(t *testing.T) {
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
			if !strings.Contains(text, "dispatch issue-update") || !strings.Contains(text, "--status done") {
				t.Errorf("ROOT_REQUIRED from %s says %q, want it to name the architect's status write (dispatch issue-update … --status done)", tc.name, text)
			}
			if strings.Contains(strings.ToLower(text), "park") {
				t.Errorf("ROOT_REQUIRED from %s says %q, which names a removed operation or the old word for the move", tc.name, text)
			}
		})
	}
}

func TestAnArchitectCannotRerunAChildAfterItsOwnPersonStop(t *testing.T) {
	t.Parallel()
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	shown := statuses.issues[statusChild]
	shown.Status, shown.LastSeq = "backlog", shown.LastSeq+1
	statuses.issues[statusChild] = shown
	fact := statusEcho(shown.LastSeq, shown.Status)
	fact.DaemonActor, fact.ClaimKnown, fact.PersonActor = false, false, "smoke"
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "person-stop-child", fact, handlers...); err != nil {
		t.Fatal(err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	before := recordedChild(t, h, statusChild)
	if before.Phase != phase.Done || before.Status != "backlog" {
		t.Fatalf("the person's backlog left %s at %s/%s, want done/backlog", statusChild, before.Phase, before.Status)
	}
	req := map[string]any{"grantId": architect.grant(t), "issue": statusChild}
	res := h.request(http.MethodPost, "/legion/v1/children/rerun", req, nil)
	after := recordedChild(t, h, statusChild)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "CHILD_STOPPED") || len(statuses.writes) != 0 || after.Phase != phase.Done {
		t.Fatalf("rerun after person backlog: HTTP %d %s, %d Dispatch writes, phase %s -> %s, stopped_by=%q; want 409 CHILD_STOPPED, zero writes, and no re-entry",
			res.Code, res.Body, len(statuses.writes), before.Phase, after.Phase, before.StoppedBy)
	}
}
