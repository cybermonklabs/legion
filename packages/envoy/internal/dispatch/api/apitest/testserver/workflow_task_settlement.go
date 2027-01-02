//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type TaskSettlementFixture struct {
	TaskWorkflowRig
	Settler *delivery.CheckStatesSettlerForTest
	Team    string
}

// newTaskSettlementFixture holds settlementRepo for the rig's issue (holdSettlementRepository)
// before it selects tasks and stores the pull's open head, whose repository GitHub's read verified:
// a review names a pull only at such a head (ReviewInputPull).
func NewTaskSettlementFixture(t *testing.T, tasks ...map[string]any) TaskSettlementFixture {
	t.Helper()
	rig := NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	if len(tasks) != 0 {
		rig.SetPlan(t, tasks...)
	}
	apitest.WriteHead(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
	return TaskSettlementFixture{rig, delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, CheckStatesTestSchedule, core.CheckStatesHooksForTest{}), uuid.NewString()}
}

// holdSettlementRepository serves GitHub's reads of settlementRepo and of its pull settlementPull
// with the fixtures' ids (serveTaskPullIdentity) and then writes settlementRepo as the issue's
// project's default repository, so the project records GitHub's id of the repository the issue
// resolves to, as production does at project setup (recordProjectRepository): only then is a pull
// of it credited to the issue (attributionHeld) and a report naming it read with its ids.
func (rig TaskWorkflowRig) HoldSettlementRepository(t *testing.T) {
	t.Helper()
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull)
	SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)
}

func (f TaskSettlementFixture) ConfirmAt(t *testing.T, attempt string, worker TourCaller, head string) string {
	t.Helper()
	response, binding := f.LaunchAt(t, attempt, worker, head)
	apitest.WantStatus(t, "confirm the task's exact pull request and revision", response, http.StatusOK)
	return binding
}

func (f TaskSettlementFixture) LaunchAt(t *testing.T, attempt string, worker TourCaller, head string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	return f.launchOn(t, attempt, worker, apitest.SettlementRepo, apitest.SettlementPull, head)
}

func (f TaskSettlementFixture) launchOn(t *testing.T, attempt string, worker TourCaller, repo string, pull int, head string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	binding := uuid.NewString()
	return f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": repo, "pull_request": pull, "revision": head, "readiness_revision": f.LaunchRevision(t, attempt),
	}), binding
}

// StartOn launches the agent of task on a head of a pull request. It answers the attempt and how the agent reports a pass there.
func (f TaskSettlementFixture) StartOn(t *testing.T, task, repo string, pull int, head string) (string, func() report.Receipt) {
	t.Helper()
	attempt, worker := f.Take(t, task, f.Team), f.Worker(t, "session-"+task)
	response, binding := f.launchOn(t, attempt, worker, repo, pull, head)
	apitest.WantStatus(t, "launch "+task, response, http.StatusOK)
	return attempt, func() report.Receipt {
		return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: task + " is done", Verdict: "pass", Commit: head, Body: "{}"})
	}
}

func (f TaskSettlementFixture) PublishAt(t *testing.T, head string, basis *string, states ...delivery.CheckStateAtForTest) []model.Event {
	t.Helper()
	set := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{apitest.SettlementPull}, States: states})
	for _, state := range states {
		(*delivery.HeadStatesChecksForTest(&set)) = append((*delivery.HeadStatesChecksForTest(&set)), (*delivery.CheckStateAtCheckForTest(&state)))
	}
	ctx := t.Context()
	var before int
	if err := f.Database.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, f.Issue.Key).Scan(&before); err != nil {
		t.Fatal(err)
	}
	settled, err := delivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0, *delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{
		Artifact: &f.Issue.Document, BasisOwed: basis, PullScopeOwed: f.ScopeMarks(t), Heads: []delivery.HeadStatesForTest{set},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if delivery.CheckStatesSettledPartsForTest(&settled) != 1 {
		t.Fatalf("task settlement committed %d parts, want one transaction", delivery.CheckStatesSettledPartsForTest(&settled))
	}
	rows, err := f.Database.Pool.Query(ctx, `
		select id, issue_key, type from events
		where issue_key = $1 and seq > $2 and actor->>'kind' = 'system'
			and (actor->>'id' = $3 or (actor->>'id' = 'dispatch-task-workflow' and type = 'comment.created'))
		order by seq`, f.Issue.Key, before, model.CheckStatesActor.ID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		err := row.Scan(&event.ID, &event.IssueKey, &event.Type)
		return event, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != delivery.CheckStatesSettledEventsForTest(&settled) {
		t.Fatalf("task settlement published %d events but stored %d after sequence %d: %+v", delivery.CheckStatesSettledEventsForTest(&settled), len(events), before, events)
	}
	return events
}

// TakeLegacyCIFix reads and takes failed work using the request shape of an older daemon.
func (f TaskSettlementFixture) TakeLegacyCIFix(t *testing.T, task, source string) string {
	t.Helper()
	legacy := func(method, path string, body any) *httptest.ResponseRecorder {
		req := f.RequestFor(t, method, path, f.Daemon, body)
		req.Header.Del(report.TaskReturnModeHeader)
		return f.Serve(req)
	}
	view := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read legacy Take readiness",
		legacy(http.MethodGet, "/workflow", nil), http.StatusOK))
	for _, slot := range view.Tasks {
		if slot.ID != task {
			continue
		}
		if !slot.Ready || slot.Attempt != source {
			t.Fatalf("legacy workflow offers %+v, want failed %s ready for Take", slot, source)
		}
		body := report.TaskTake{TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
			DependencyInputs: slot.DependencyInputs}
		grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the CI fix as an older daemon",
			legacy(http.MethodPost, "/tasks/"+task+"/take", body), http.StatusOK))
		if grant.Task != slot.Key || grant.TeamRun != f.Team || grant.Attempt == "" || grant.Attempt == source {
			t.Fatalf("legacy Take returned %+v, want a replacement for %s in team %s", grant, source, f.Team)
		}
		return grant.Attempt
	}
	t.Fatalf("the legacy workflow has no task %q", task)
	return ""
}

func (f TaskSettlementFixture) ScopeMarks(t *testing.T) []string {
	t.Helper()
	var marks []string
	if err := f.Database.Pool.QueryRow(t.Context(), `select array(
		select generation::text from check_state_pull_scope_owed where issue_key = $1)`, f.Issue.Key).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

func (f TaskSettlementFixture) Workflow(t *testing.T) workflowstore.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the task workflow after settlement", f.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
}

func (f TaskSettlementFixture) WorkflowWithPlan(t *testing.T) (workflowstore.TaskWorkflow, string) {
	t.Helper()
	response := apitest.WantStatus(t, "read the selected plan and task workflow", f.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK)
	wire := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, response)
	if wire.Plan == nil || wire.Plan.ID == "" {
		t.Fatalf("the workflow response names no selected plan: %s", response.Body)
	}
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, response), wire.Plan.ID
}

func (f TaskSettlementFixture) ReportFor(t *testing.T, attempt, binding string, worker TourCaller, facts report.Facts) report.Receipt {
	t.Helper()
	result := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the bound attempt's report", f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if result.ID == "" || result.Run != attempt || result.Status != report.Accepted {
		t.Fatalf("report receipt %+v, want an accepted receipt for %s", result, attempt)
	}
	return result
}

func (f TaskSettlementFixture) RequireStoredDecision(t *testing.T, receipt, want string) {
	t.Helper()
	var decision string
	var serial int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select task_decision, check_serial from workflow_run_reports where issue_key = $1 and id = $2`,
		f.Issue.Key, receipt).Scan(&decision, &serial); err != nil || decision != want || serial <= 0 {
		t.Fatalf("receipt %s has stored decision %q at cursor %d, want %q at a positive cursor: %v", receipt, decision, serial, want, err)
	}
}

func (f TaskSettlementFixture) SelectSettlementAttestationPlan(t *testing.T, build, tester map[string]any) func() {
	t.Helper()
	const initial = ":::plan_task{#build}\nBuild the change.\n:::\n\n" +
		":::plan_task{#test}\nTest the change.\n:::\n\n" +
		":::plan_task{#consume}\nUse the verified test outcome.\n:::\n"
	consumer := map[string]any{"id": "consume", "role": "implementer", "merges": false, "needs": []string{"test"}}
	plan := CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", initial)
	planID := uuid.NewString()
	selectPlan := func(version int, testingTask map[string]any) model.PlanRecord {
		t.Helper()
		AwaitSettled(t, f.Database, plan.ID)
		selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the exact task plan version",
			f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version,
				"tasks": []map[string]any{build, testingTask, consumer},
			}), http.StatusOK))
		if selected.ID != planID || selected.ArtifactID == nil || *selected.ArtifactID != plan.ID ||
			selected.Version == nil || *selected.Version != version || len(selected.Tasks) != 3 ||
			selected.Tasks[0].ID != "build" || selected.Tasks[1].ID != "test" ||
			selected.Tasks[0].BlockID == "" || selected.Tasks[1].BlockID == "" {
			t.Fatalf("plan version %d was not selected with the exact task identities: %+v", version, selected)
		}
		return selected
	}
	first := selectPlan(1, tester)
	if !slices.Equal(first.Tasks[1].Attests, []string{"build"}) {
		t.Fatalf("initial plan did not select the attestation edge: %+v", first.Tasks[1])
	}
	return func() {
		t.Helper()
		changed := strings.Replace(initial, "Test the change.", "Test the revised instructions.", 1)
		draft := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md", changed)
		if draft.Artifact.ID != plan.ID || draft.Version.Number != 2 {
			t.Fatalf("edited document did not become version 2 of the selected plan: %+v", draft)
		}
		second := selectPlan(2, map[string]any{"id": "test", "role": "tester", "needs": []string{"build"}})
		testingTask := second.Tasks[1]
		if second.Tasks[0].BlockID != first.Tasks[0].BlockID || testingTask.BlockID != first.Tasks[1].BlockID ||
			len(testingTask.Attests) != 0 || testingTask.Needs == nil || !slices.Equal(*testingTask.Needs, []string{"build"}) {
			t.Fatalf("amendment did not change the edge of the same task blocks: first %+v, second %+v", first.Tasks, second.Tasks)
		}
	}
}

// ExpireFindingTakeover moves intent past the listener take-over window in the state the relay
// leaves it there: its first try an hour ago, and the retry the relay recorded for that try's "no
// live session" answer inside the window (recordIntentRetry), so the stamp is not an unconfirmed send.
func ExpireFindingTakeover(t *testing.T, f TaskSettlementFixture, intent string) {
	t.Helper()
	var expired bool
	if err := f.Database.Pool.QueryRow(t.Context(), `update delivery_intents set first_tried_at = now() - interval '1 hour',
			attempt_count = attempt_count + 1, last_error = $2 || ' ' || regexp_replace(target, '^session:', '')
		where id = $1 and state = 'pending' and first_tried_at is null returning first_tried_at < now() - interval '1 minute'`,
		intent, contracts.NoLiveSession).Scan(&expired); err != nil || !expired {
		t.Fatalf("UNKNOWN: the exact intent did not move past the listener takeover window: %t (%v)", expired, err)
	}
}
