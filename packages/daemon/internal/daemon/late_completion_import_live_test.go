//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type retainedLaunch struct {
	attempt string
	task    string
	session string
	launch  uint64
}

func (r *lateCompletionLive) retainTheStepPlan(held api.OperatorClaim) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s of %s in the columns the release before left: %v", what, r.key, err)
		}
	}
	branch := claim.IssueBranch(r.key)
	var version int
	if err := r.st.Pool().QueryRow(ctx, `select coalesce(max(version), -1) from issue_plans where issue = $1 and generation = 1`, r.key).
		Scan(&version); err != nil {
		t.Fatalf("read the plan versions of %s: %v", r.key, err)
	}
	if version < 0 {
		exec("the plan of the project's default steps", `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 0, 'default', '', '', now() - interval '1 hour')`, r.key)
		version = 0
	}
	task := stepplan.DefaultTask
	if err := r.st.Pool().QueryRow(ctx, `select coalesce(min(task), '') from plan_tasks where issue = $1 and generation = 1`, r.key).
		Scan(&task); err != nil {
		t.Fatalf("read the plan tasks of %s: %v", r.key, err)
	}
	if task == "" {
		task = stepplan.DefaultTask
		exec("the task its implementer runs", `insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default,
			state, running_kind, position, branch) values ($1, 1, $2, $3, $4, true, 'running', 'step', 1, $5)`,
			r.key, task, version, "The project's default steps.", branch)
	}
	exec("the branch of that task", `insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, true)
		on conflict do nothing`, r.key, branch)
	place := 0
	if err := r.st.Pool().QueryRow(ctx, `select coalesce(min(position), 0) from plan_steps
		where issue = $1 and generation = 1 and task = $2 and role = 'implementer'`, r.key, task).Scan(&place); err != nil {
		t.Fatalf("read the steps of task %s of %s: %v", task, r.key, err)
	}
	if place == 0 {
		exec("the steps of that task", `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
			($1, 1, $2, 1, 'implementer', 'implementation', '', 'implementer'),
			($1, 1, $2, 2, 'tester', 'testing', '', 'tester'),
			($1, 1, $2, 3, 'reviewer', 'review', '', 'reviewer')`, r.key, task)
		place = 1
	}
	exec("the step the task stands on", `update plan_tasks set state = 'running', running_kind = 'step', position = $3,
		branch = $4 where issue = $1 and generation = 1 and task = $2`, r.key, task, place, branch)
	exec("the step the implementer's row runs", `update phases set step_task = $2, step_place = $3,
		entry_raised_at = coalesce(entry_raised_at, now() - interval '1 minute')
		where issue = $1 and role = 'implementer'`, r.key, task, place)

	token := r.token(claim.RoleImplementer)
	var entry int64
	var holder string
	if err := r.st.Pool().QueryRow(ctx, `select entry, claim from phases where issue = $1 and role = 'implementer'`, r.key).
		Scan(&entry, &holder); err != nil {
		t.Fatalf("read the implementer's phases row of %s: %v", r.key, err)
	}
	if entry < 1 || holder != string(token) {
		t.Fatalf("the implementer's phases row of %s stands at entry %d for claim %q, want the entry its own claim %s was given",
			r.key, entry, holder, token)
	}
	var serving, generation int64
	var session string
	if err := r.st.Pool().QueryRow(ctx, `select serving_generation, generation, session from claims where token = $1 and issue = $2`,
		string(token), r.key).Scan(&serving, &generation, &session); err != nil {
		t.Fatalf("read the implementer's claim row of %s: %v", r.key, err)
	}
	if session != held.Session || generation != int64(held.Generation) {
		t.Fatalf("the implementer's claim row of %s holds session %q at generation %d, want the registered session %q at process generation %d",
			r.key, session, generation, held.Session, held.Generation)
	}
	if serving != 1 {
		exec("the generation the implementer's claim serves", `update claims set serving_generation = 1 where token = $1 and issue = $2`,
			string(token), r.key)
	}
	r.note("the plan rows of %s: version %d, task %s running at step %d, its implementer's row at entry %d for claim %s, serving generation %d",
		r.key, version, task, place, entry, holder, serving)
	for _, row := range textRows(t, r.st.Pool(), `select position || ' ' || role || ' ' || type from plan_steps
		where issue = $1 and generation = 1 and task = $2 order by position`, r.key, task) {
		r.note("  step %s", row)
	}
	if _, err := r.st.Pool().Exec(ctx, `select capture_task_workflow_imports()`); err != nil {
		t.Fatalf("capture the retained workflow of %s, as the upgrade's migration captures it: %v", r.key, err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
	if err != nil || stage.ID == "" || stage.Imported {
		t.Fatalf("the capture staged %+v for %s (%v), want an unimported stage of the retained work", stage, r.key, err)
	}
	r.note("the upgrade's capture staged import %s of %s at generation %d, with %d bytes of steps", stage.ID, r.key, stage.Generation, len(stage.Tasks))
}

func (r *lateCompletionLive) importTheRetainedLaunch(held api.OperatorClaim) retainedLaunch {
	t := r.t
	t.Helper()
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: r.taskDispatch(), outbox: &outbox{}, engine: new(workflow.Engine),
		dispatchProject: r.cfg.Project, log: quietLogger()}
	if err := w.prepareTaskWorkflow(context.Background(), r.key); err != nil {
		t.Fatalf("import the retained workflow of %s, as the boot of this release imports it: %v", r.key, err)
	}
	return r.retainedLaunchOf(held)
}

func (r *lateCompletionLive) retainedLaunchOf(held api.OperatorClaim) retainedLaunch {
	t := r.t
	t.Helper()
	ctx := context.Background()
	stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
	if err != nil || !stage.Imported || len(stage.Payload) == 0 {
		t.Fatalf("the staged import of %s = %+v (%v), want it imported with the payload Dispatch received", r.key, stage, err)
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		t.Fatalf("decode the import payload of %s: %v", r.key, err)
	}
	token := r.token(claim.RoleImplementer)
	var served *dispatch.TaskImportAttempt
	for i := range input.Attempts {
		if slices.ContainsFunc(input.Attempts[i].Launches, func(l dispatch.TaskImportLaunch) bool {
			return !l.Retired && l.Session == held.Session && l.Number == held.Generation && l.Agent == string(token)
		}) {
			served = &input.Attempts[i]
			break
		}
	}
	if served == nil || !served.Current {
		t.Fatalf("the import of %s gave no current attempt a launch of %s in its registered session %q at process generation %d: %+v",
			r.key, token, held.Session, held.Generation, input.Attempts)
	}
	var launched, process int64
	var ended *time.Time
	if err := r.st.Pool().QueryRow(ctx, `select launch, process_generation, ended_at from task_agent_launches
		where issue = $1 and attempt = $2::uuid and claim_token = $3 and session = $4`,
		r.key, served.ID, string(token), held.Session).Scan(&launched, &process, &ended); err != nil {
		t.Fatalf("read the launch the import wrote for %s on attempt %s: %v", token, served.ID, err)
	}
	if launched != int64(held.Generation) || process != int64(held.Generation) || ended != nil {
		t.Fatalf("the import wrote launch %d of process generation %d (ended %v) for %s, want the live process generation %d",
			launched, process, ended, token, held.Generation)
	}
	view := r.workflowView()
	attempt, found := taskAttemptOf(view, served.ID)
	if !found || !attempt.Current || !slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Session == held.Session && l.Number == held.Generation && l.Agent == string(token) && !l.Retired
	}) {
		t.Fatalf("Dispatch holds %+v for attempt %s of %s, want the current attempt whose launch is the implementer's registered session %q at process generation %d",
			attempt, served.ID, r.key, held.Session, held.Generation)
	}
	if view.Plan == nil || len(view.Plan.Tasks) != 3 {
		t.Fatalf("Dispatch holds plan %+v for %s, want the three steps the release before left", view.Plan, r.key)
	}
	r.note("Dispatch received the import of %s: plan %s of %d tasks, attempt %s current on task %s, its launch %d in session %s, agent %s; the daemon wrote that launch with no end",
		r.key, view.Plan.ID, len(view.Plan.Tasks), attempt.ID, attempt.Task, held.Generation, held.Session, token)
	return retainedLaunch{attempt: served.ID, task: served.Task, session: held.Session, launch: held.Generation}
}

func (r *lateCompletionLive) taskDispatch() *dispatch.HTTPClient {
	r.t.Helper()
	if r.taskClient == nil {
		r.taskClient = typedPlanDispatchClient(r.t, r.cfg)
	}
	return r.taskClient
}

func (r *lateCompletionLive) workflowView() dispatch.WorkflowSnapshot {
	r.t.Helper()
	return readTypedPlan(r.t, r.taskDispatch(), r.key)
}

func (r *lateCompletionLive) stagedReports() []store.StagedTaskWorkflowReport {
	r.t.Helper()
	pending, err := store.ReadTaskWorkflowReports(context.Background(), r.st.Pool(), r.key)
	if err != nil {
		r.t.Fatalf("read the reports of %s that still owe a Dispatch receipt: %v", r.key, err)
	}
	return pending
}

func (r *lateCompletionLive) keptReports() int {
	r.t.Helper()
	var kept int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from task_workflow_import_reports where issue = $1`, r.key).
		Scan(&kept); err != nil {
		r.t.Fatalf("count the staged reports of %s: %v", r.key, err)
	}
	return kept
}

func (r *lateCompletionLive) reportOfAttempt(attempt string) *report.Receipt {
	r.t.Helper()
	held, found := taskAttemptOf(r.workflowView(), attempt)
	if !found {
		return nil
	}
	return held.Report
}

func (r *lateCompletionLive) awaitReport(what string, l retainedLaunch, facts report.Facts) report.Receipt {
	t := r.t
	t.Helper()
	var receipt *report.Receipt
	r.await("Dispatch to hold "+what, 2*time.Minute, func() bool {
		receipt = r.reportOfAttempt(l.attempt)
		return receipt != nil && len(r.stagedReports()) == 0
	})
	if !receipt.ForLaunch(r.key, l.attempt, l.launch, l.session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("Dispatch holds %+v as %s, want the report of launch %d of attempt %s in session %s, with the facts the completion carried: %+v",
			*receipt, what, l.launch, l.attempt, l.session, facts)
	}
	r.note("read back %s from Dispatch: receipt %s (%s) of launch %d in session %s, at commit %s, its body the report the completion carried",
		what, receipt.ID, receipt.Status, receipt.Launch, receipt.Session, receipt.Commit)
	return *receipt
}

func (r *lateCompletionLive) sameReport(whose string, l retainedLaunch, want report.Receipt) {
	t := r.t
	t.Helper()
	got := r.reportOfAttempt(l.attempt)
	if got == nil || got.ID != want.ID || got.Launch != want.Launch || got.Session != want.Session || !got.Facts.SameAs(want.Facts) {
		t.Fatalf("Dispatch holds %+v as the %s report of attempt %s, want receipt %s of launch %d in session %s unchanged: a refused completion writes no report",
			got, whose, l.attempt, want.ID, want.Launch, want.Session)
	}
	if kept := r.keptReports(); kept != 1 {
		t.Fatalf("%s repeat left %d staged reports of %s, want the one its imported launch wrote", whose, kept, r.key)
	}
	r.note("read back: the %s report of %s is still receipt %s of launch %d, and one staged report stands", whose, r.key, want.ID, want.Launch)
}

func (r *lateCompletionLive) answerInTurn(what string, mark time.Time, token claim.Token) loggedRecord {
	t := r.t
	t.Helper()
	r.await("the daemon's line for "+what, time.Minute, func() bool { return len(r.answersSince(mark, token)) > 0 })
	lines := r.answersSince(mark, token)
	if len(lines) != 1 {
		described := make([]string, 0, len(lines))
		for _, line := range lines {
			described = append(described, answeredLine(line))
		}
		t.Fatalf("the daemon answered %d requests for %s, want one:\n%s", len(lines), what, strings.Join(described, "\n"))
	}
	return lines[0]
}

func (r *lateCompletionLive) legacyTesterCompletes(held api.OperatorClaim) {
	t := r.t
	t.Helper()
	tester := r.token(claim.RoleTester)
	mark := time.Now()
	r.testerCall.release()
	result := r.testerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.testerCall), result.isError, result.text)
	line := r.settledAnswer("the tester's completion", mark, tester)
	r.note("daemon: %s", answeredLine(line))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) {
		t.Fatalf("the tester's completion of testing was answered %v %v, and its tool answered %q; want 200",
			line.Attrs["status"], line.Attrs["code"], result.text)
	}
	r.testRecord = r.recorded(held.Session, "test", line)
	got := r.waitPhase(phase.Reviewing)
	r.note("read back: %s is in %s; the tester's phases row holds record %s", r.key, got.Phase, heldRecord(got, claim.RoleTester))
}
