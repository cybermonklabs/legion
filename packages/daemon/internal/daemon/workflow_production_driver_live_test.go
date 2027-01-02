//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func workflowProductionEnabled() bool {
	return os.Getenv("WORKFLOW_PRODUCTION_CASE") != ""
}

//nolint:paralleltest // A driver invocation owns this process and its scratch services.
func TestWorkflowProductionDriver(t *testing.T) {
	name := os.Getenv("WORKFLOW_PRODUCTION_CASE")
	if name == "" {
		t.Skip("the workflow production launcher selects the case")
	}
	fixtures := map[string]func(*testing.T){
		"unplanned_takeover":          composedUnplannedTakeover,
		"planned_handover":            func(t *testing.T) { composedHandoverRow(t, "separate-team", true) },
		"subset":                      composedSubset,
		"backlog_source":              composedOutsideBacklogSource,
		"backlog_executing_immediate": composedOutsideBacklogImmediate,
		"backlog_executing_delayed":   composedOutsideBacklog,
		"launch_identity":             composedLaunchIdentity,
		"management_fence":            composedHandoverManagementFence,
	}
	fixture, ok := fixtures[name]
	if !ok {
		t.Fatal("unknown workflow production fixture")
	}
	fixture(t)
}

func productionGrant(w composedWorkerStart) map[string]any {
	return map[string]any{"task": w.Task, "attempt": w.Attempt, "team_run": w.TeamRun}
}

func productionLaunch(w composedWorkerStart) map[string]any {
	out := productionGrant(w)
	out["number"], out["binding_id"] = w.Launch, w.BindingID
	return out
}

func productionReport(w composedWorkerStart, r report.Receipt) map[string]any {
	return map[string]any{"id": r.ID, "attempt": r.Run, "launch": r.Launch, "binding_id": w.BindingID, "count": 1}
}

func (f *composedOutside) productionFixture(name string, row map[string]any) {
	f.t.Helper()
	if !f.production || os.Getenv("LEGION_E2E_COMPOSED_PRODUCTION_CONTROL") != "" {
		return
	}
	if name != os.Getenv("WORKFLOW_PRODUCTION_CASE") {
		f.t.Fatal("fixture wrote a different row than the requested case")
	}
	path := os.Getenv("WORKFLOW_PRODUCTION_ROW")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		f.t.Fatal("could not create the fixture receipt")
	}
	writeErr := json.NewEncoder(file).Encode(row)
	if closeErr := file.Close(); writeErr != nil || closeErr != nil {
		f.t.Fatal("could not write the fixture receipt")
	}
}

func (f *composedOutside) productionCommon(source scratchIssue, team composedTeam, before, after composedOutsideWorkflow, start composedWorkerStart, headBefore, headAfter string) map[string]any {
	f.t.Helper()
	if before.Issue != source.Key || after.Issue != source.Key || after.Plan == nil ||
		!sameComposedParent(source.Parent, f.home.issue(source.Key).Parent) {
		f.t.Fatal("canonical work or issue parent changed during the take")
	}
	if before.Plan != nil && (before.Plan.ID != after.Plan.ID || !slices.Equal(before.Plan.Tasks, after.Plan.Tasks)) {
		f.t.Fatal("the take changed the existing selected plan or its canonical work")
	}
	for _, slot := range before.Tasks {
		if !slices.ContainsFunc(after.Tasks, func(other composedOutsideSlot) bool { return slot.ID == other.ID && slot.Key == other.Key }) {
			f.t.Fatal("the take removed a canonical work ID")
		}
	}
	if start.Issue != source.Key || start.TeamIssue != team.issue || start.TeamRun != team.run || headBefore == "" || headBefore != headAfter {
		f.t.Fatal("the take did not preserve the input head and executing team")
	}
	var starts int
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		for _, launch := range f.workerRuntimes[rig].launchesFor(source.Key) {
			if launch.task == start.Task {
				starts++
				if rig != team.rig || launch.attempt != start.Attempt || launch.teamRun != team.run {
					f.t.Fatal("another team launched the original task")
				}
			}
		}
	}
	if starts != 1 {
		f.t.Fatal("expected exactly one launch of the original task")
	}
	var attempt dispatch.WorkflowAttempt
	bound := f.productionTeamWorkflow(team.rig, source.Key)
	for _, raw := range bound.Attempts {
		if json.Unmarshal(raw, &attempt) != nil {
			f.t.Fatal("could not read the original workflow attempt")
		}
		if attempt.ID == start.Attempt {
			break
		}
		attempt = dispatch.WorkflowAttempt{}
	}
	if attempt.TeamRun != start.TeamRun || attempt.TeamIssue != start.TeamIssue ||
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.BindingID == start.BindingID && launch.Number == start.Launch && launch.Session == start.Session
		}) {
		f.t.Fatal("the workflow does not retain the original launch under the team that took it")
	}
	return map[string]any{
		"source": source.Key, "executing_issue": team.issue, "spec_approval": f.productionSpecApproval(source),
		"take": productionGrant(start), "launch": productionLaunch(start), "plan_after": after.Plan.ID,
		"input_head_before": headBefore, "input_head_after": headAfter,
		"current_take_observed": true, "canonical_work_preserved": true,
		"parentage_unchanged": true, "no_duplicate_team": true,
		"before": productionWorkflowObservation(f.t, before), "after": productionWorkflowObservation(f.t, after),
	}
}

func (f *composedOutside) productionTeamWorkflow(rig *personHandoverRig, issue string) composedOutsideWorkflow {
	f.t.Helper()
	var view composedOutsideWorkflow
	body := f.callWith(f.clients[rig], "executing-daemon-workflow", http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if json.Unmarshal(body, &view) != nil || view.Issue != issue {
		f.t.Fatal("could not read the original workflow as the executing daemon")
	}
	return view
}

func productionWorkflowObservation(t *testing.T, view composedOutsideWorkflow) map[string]any {
	t.Helper()
	tasks := make([]string, 0, len(view.Tasks)+1)
	if view.PlanTask != nil {
		tasks = append(tasks, view.PlanTask.Key)
	}
	for _, task := range view.Tasks {
		tasks = append(tasks, task.Key)
	}
	attempts := make([]map[string]any, 0, len(view.Attempts))
	for _, raw := range view.Attempts {
		var attempt dispatch.WorkflowAttempt
		if json.Unmarshal(raw, &attempt) != nil {
			t.Fatal("could not read workflow custody for the receipt")
		}
		if attempt.TaskKey == "" {
			continue
		}
		attempts = append(attempts, map[string]any{
			"task": attempt.TaskKey, "attempt": attempt.ID, "team_run": attempt.TeamRun, "current": attempt.Current,
		})
	}
	merges := make([]string, 0, len(view.PullRequests))
	for _, pull := range view.PullRequests {
		if pull.Merge != "" {
			merges = append(merges, pull.Merge)
		}
	}
	passes := 0
	for _, set := range view.Checks {
		for _, check := range set.Checks {
			if set.Current && check.Cursor > 0 && check.State == "yes" {
				passes++
			}
		}
	}
	var plan any
	if view.Plan != nil {
		plan = view.Plan.ID
	}
	return map[string]any{
		"plan": plan, "tasks": tasks, "attempts": attempts, "merge_heads": merges, "verification_passes": passes,
	}
}

func (f *composedOutside) productionSpecApproval(source scratchIssue) string {
	f.t.Helper()
	var id string
	status, body := dispatchAnswerAs(f.t, f.board.base, http.MethodGet, "/api/v1/artifacts/"+source.PrimaryArtifactID+"/reviews", nil, asPerson)
	var reviews []struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reviews) != nil {
		f.t.Fatal("could not read the original spec approval")
	}
	for _, review := range reviews {
		if review.State == "approved" {
			id = review.ID
			break
		}
	}
	if id == "" {
		f.t.Fatal("the original spec has no recorded approval")
	}
	return id
}

func (f *composedOutside) productionMove(rig *personHandoverRig, issue string) (scratchIssue, composedTestPersonMove) {
	f.t.Helper()
	if !f.production {
		return premergeComposedBacklogMove(rig, issue), composedTestPersonMove{}
	}
	board, person := startComposedProductionDispatch(f.t, scratchDispatchOptions{
		root: liveCLICheckout(f.t), binary: f.board.binary, database: f.board.database,
		natsURL: f.board.natsURL, log: io.Discard,
		env: append(slices.Clone(f.board.env), "DISPATCH_ADMINS="+composedTestPersonLogin),
	})
	defer board.stop()
	return person.moveBacklog(board, issue, bearing(board.token))
}

func (f *composedOutside) productionSubsetVerification(parent, source scratchIssue, parentPlan, head string) map[string]any {
	t := f.t
	t.Helper()
	const sourceCheck, parentCheck = "source-delivery", "enclosing-workflow"
	verification := func(check string) string {
		return ":::check{#" + check + " when=\"default_branch\"}\nVerify the original contribution on the delivered revision.\n:::\n"
	}
	f.home.approve(f.home.uploadDocument(source.Key, "verification.md", verification(sourceCheck)))
	f.home.approve(f.home.uploadDocument(parent.Key, "verification.md", verification(parentCheck)))
	parentTeam := composedTeam{rig: f.home, issue: parent.Key}
	f.refuseOpenChild(parentTeam, source.Key)
	for _, work := range []struct {
		task string
		role claim.Role
	}{{"contribution-check", claim.RoleTester}, {"remaining", claim.RoleImplementer}, {"remaining-check", claim.RoleTester}} {
		slot := f.workflow("remaining-source-work", source.Key).slot(t, work.task)
		if !slot.Ready || slot.Attempt != "" {
			t.Fatal("remaining canonical source work is not ready for its own attempt")
		}
		team := f.team(f.other, "Complete remaining original work before enclosing verification")
		f.requireDaemonTaskTake("remaining-source-take", team, source.Key, slot)
		worker := f.workerFor(f.other, source.Key, work.role, slot.Key)
		f.assertStart(worker, source.Key, f.workflow("remaining-source-start", source.Key).slot(t, work.task))
		facts := report.Facts{Summary: "Complete the remaining fixture task", Commit: head, Body: `{}`}
		if work.role == claim.RoleTester {
			facts.Verdict = "pass"
		}
		receipt := f.report(worker, facts)
		f.completed("remaining-source-report", source.Key, worker, receipt)
	}
	listener := f.deliveryListener()
	const branch = "contributed-work"
	if f.gitHome.Head(t, branch) != head {
		t.Fatal("the pull branch does not hold the outside report's commit")
	}
	pull := f.openDeliveryPullAt(listener, source.Key, branch, "main", head)
	landed := f.landDeliveryPull(listener, "workflow-production", pull, true)
	sourceResult := f.productionCheckPass(source.Key, sourceCheck, landed.Merge)
	sourceClosed := f.verifyClose(composedTeam{rig: f.home, issue: source.Key})
	pending := f.readClose("enclosing-revision-pending", parent.Key)
	if pending.State != "open" || pending.Disposition != nil || len(pending.Blockers) != 1 ||
		pending.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(pending.Blockers[0].Keys, []string{parentCheck}) {
		t.Fatal("the enclosing issue did not wait for its own check on the delivered revision")
	}
	if composedProductionControl("unrelated-check-pass") {
		unrelated := f.issue(f.home, "A passing check on another issue", "backlog", "")
		f.home.approve(f.home.uploadDocument(unrelated.Key, "verification.md", verification(parentCheck)))
		f.productionCheckPass(unrelated.Key, parentCheck, landed.Merge)
		state := f.readClose("enclosing-after-unrelated-pass", parent.Key)
		result := f.closeRequest("wrong-issue-close", parentTeam, state, uuid.NewString(), http.StatusConflict)
		if result.Code != nil && *result.Code == "CLOSE_CHECK_PENDING" {
			t.Fatal("unrelated-check-pass: the enclosing issue has no verified close at the delivered revision")
		}
		t.Fatal("the unrelated pass changed the enclosing close gate")
	}
	parentResult := f.productionCheckPass(parent.Key, parentCheck, landed.Merge)
	closed := f.verifyClose(parentTeam)
	f.readSubsetChild("after-enclosing-verification", parent.Key, source.Key, parentPlan)
	return map[string]any{
		"issue": parent.Key, "pending_before": true,
		"delivered_head": landed.Merge, "result_head": parentResult.Commit, "result_id": parentResult.ID,
		"source_result_id": sourceResult.ID, "source_close_event_id": productionEventID(t, sourceClosed),
		"merge_event_id": productionEventID(t, landed.Evidence), "close_event_id": productionEventID(t, closed),
	}
}

type productionCheckResult struct {
	ID            string `json:"id"`
	CheckIssueKey string `json:"check_issue_key"`
	Commit        string `json:"commit_sha"`
	Verdict       string `json:"verdict"`
}

func (f *composedOutside) productionCheckPass(issue, check, merge string) productionCheckResult {
	t := f.t
	t.Helper()
	status, body := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": check, "verdict": "pass", "commit": merge,
		"observed":         "The original contribution is the second parent of the delivered merge.",
		"negative_control": "Record the pass on a different issue. This issue must remain open.",
	}, asPerson)
	var answer struct {
		Result productionCheckResult `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(body, &answer) != nil || answer.Result.ID == "" ||
		answer.Result.CheckIssueKey != issue || answer.Result.Commit != merge ||
		answer.Result.Verdict != "pass" || f.gitHome.Head(t, "main") != merge {
		t.Fatal("Dispatch did not store the issue's pass at the actual delivered revision")
	}
	return answer.Result
}

func seedWorkflowProductionNumbers(t *testing.T, database, home, other string) {
	t.Helper()
	names := []string{"unplanned_takeover", "planned_handover", "subset", "backlog_source", "backlog_executing_immediate", "backlog_executing_delayed"}
	index := slices.Index(names, os.Getenv("WORKFLOW_PRODUCTION_CASE"))
	if index < 0 {
		return
	}
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatal("could not open the fixture numbering database")
	}
	defer conn.Close(t.Context())
	if tag, err := conn.Exec(t.Context(), `update projects set next_number = $1 where key in ($2, $3) and next_number = 1`,
		(index+1)*100, home, other); err != nil || tag.RowsAffected() != 2 {
		t.Fatal("could not reserve separate issue numbers for this fixture")
	}
}

func productionEventID(t *testing.T, text string) int64 {
	t.Helper()
	var id int64
	if _, err := fmt.Sscan(text, &id); err != nil || id <= 0 {
		t.Fatal("the delivery event has no persisted ID")
	}
	return id
}
