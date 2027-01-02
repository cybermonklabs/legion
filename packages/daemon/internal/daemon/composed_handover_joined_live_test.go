//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const handoverJoinedCase = "handover-joined"

var handoverIssueFields = []string{
	"key", "project", "title", "description", "priority", "labels", "parent", "primary_artifact_id", "assignee", "due_date",
}

type handoverState struct {
	view   composedOutsideWorkflow
	snap   dispatch.WorkflowSnapshot
	issue  map[string]json.RawMessage
	branch []string
}

type handoverAttempt struct {
	ID, Task, TaskKey, TeamRun, TeamProject, TeamIssue, PlanID, Previous string
	PlanVersion                                                          int
	Launches                                                             []string
	Report                                                               string
	PassStands, Delivered                                                bool
}

// handoverKeptDefect is the defect Dispatch recorded on the original team's delivered work: the
// defect row, the report that found it, and the delivered report it names.
type handoverKeptDefect struct {
	defect    dispatch.WorkflowDefect
	finding   report.Receipt
	delivered report.Receipt
}

//nolint:paralleltest // The composed rig sets its broker and database environment and owns its evidence directory.
func TestComposedHandoverKeepsTheOriginalWorkAndFencesTheFormerHolderLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), handoverJoinedCase) {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	for _, row := range []struct {
		name          string
		restartBefore bool
	}{{"restart-before-custody", true}, {"restart-after-custody", false}} {
		t.Run(row.name, func(t *testing.T) { composedHandoverJoinedRow(t, row.name, row.restartBefore) })
	}
}

func composedHandoverJoinedRow(t *testing.T, row string, restartBefore bool) {
	f := newComposedOutside(t, handoverJoinedCase+"-"+row)
	f.launchFailure = &composedLaunchFailure{}
	f.home.boot()
	f.other.boot()
	parent := f.issue(f.home, "Existing parent of the original workflow", "backlog", "")
	child := f.issue(f.home, "Original workflow that its own project planned and ran", "backlog", parent.Key)
	f.handoverAdmit(f.home, child)
	former := f.planTeam(f.home, child.Key)
	incoming := f.team(f.other, "Team of another project that takes the plan and the unheld work")
	foreign := f.team(f.other, "Team of another project that already works on one original task")
	source := f.home.addLabel(former.issue, asPerson, "legion", "kept-by-handover")
	if source.Parent == nil || *source.Parent != parent.Key {
		t.Fatalf("UNKNOWN: the source issue %s has parent %v, want %s", source.Key, source.Parent, parent.Key)
	}

	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, source.Key, "delivered-work", "main")
	deliveredTask := composedOutsideTask("delivered")
	deliveredTask["merges"], deliveredTask["repository"], deliveredTask["pull_request"] = true, composedSourceRepo, pull.number
	lateReviewTask := composedTaskAs("late-review", "reviewer", "delivered")
	lateReviewTask["attests"] = []string{"delivered"}
	markdown := composedPlanMarkdown("prior-check", "working", "foreign-work") +
		composedCheckMarkdown(source.Key, "unheld", "working") + composedCheckMarkdown(source.Key, "foreign-check", "foreign-work") +
		composedPlanMarkdown("failed-launch", "delivered", "late-review")
	tasks := []map[string]any{
		composedTaskAs("prior-check", "reviewer"),
		composedOutsideTask("working", "prior-check"),
		composedOutsideTask("foreign-work", "prior-check"),
		composedCheckingTask("unheld", "working"),
		composedCheckingTask("foreign-check", "foreign-work"),
		composedTaskAs("failed-launch", "reviewer"),
		deliveredTask,
		lateReviewTask,
	}
	artifact := f.publishPlan("original-plan-published", former, source.Key, markdown)
	planID := uuid.NewString()
	plan := func() map[string]any { return composedPlanBody("owner", artifact, 1, tasks...) }
	f.selectAs("original-plan-selected", former, source.Key, planID, plan(), http.StatusOK)

	checked := f.workerFor(f.home, source.Key, claim.RoleReviewer, f.workflow("prior-check-ready", source.Key).slot(t, "prior-check").Key)
	f.assertStart(checked, source.Key, f.workflow("prior-check-start", source.Key).slot(t, "prior-check"))
	failed := f.failedLaunchBeforeHandover(source.Key)
	deliverer, late, defect := f.handoverDefect(listener, pull, source.Key)
	question := "Should the original compatibility seam stay?"
	status, asked := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks",
		map[string]any{"question": question}, asPerson)
	var originalAsk dispatch.WorkflowAsk
	if status != http.StatusCreated || json.Unmarshal(asked, &originalAsk) != nil || originalAsk.ID == "" || originalAsk.State != "open" {
		t.Fatalf("UNKNOWN: the pending question on %s was not created: HTTP %d %s", source.Key, status, asked)
	}

	f.home.d.stop()
	branch := "retained-work"
	f.gitHome.Commit(t, branch, map[string]string{"prior.txt": "standing work\n"}, "Retain the earlier work")
	retained := f.gitHome.Commit(t, branch, map[string]string{"notes.txt": "second retained change\n"}, "Keep a second retained change")
	verdict := f.submitWorkerReport(checked, composedWorkerReportInput{
		Facts:              report.Facts{Summary: "Original standing verdict", Commit: retained, Verdict: "pass", Body: `{}`},
		ExpectClosedStream: true,
	})
	f.completed("prior-verdict", source.Key, checked, verdict)
	f.assertStandingVerdict("prior-verdict-stands", source.Key, verdict)
	foreignSlot := f.workflow("foreign-work-ready", source.Key).slot(t, "foreign-work")
	foreignGrant := f.takeFor("foreign-team-grant", foreign, source.Key, foreignSlot.Key, composedSourceRepo, "implementer",
		foreignSlot.ReadinessRevision, http.StatusOK)
	foreignWorker := f.workerFor(f.other, source.Key, claim.RoleImplementer, foreignSlot.Key)
	if executing, ok := foreignWorker.start.Claim.Issue(); !ok || executing != foreign.issue || foreignWorker.start.Attempt != foreignGrant.Attempt {
		t.Fatalf("the other team's worker runs %s under %s, want attempt %s under %s", foreignWorker.start.Attempt, foreignWorker.start.Claim, foreignGrant.Attempt, foreign.issue)
	}
	f.home.restart()
	workingKey := f.workflow("working-ready", source.Key).slot(t, "working").Key
	working := f.workerFor(f.home, source.Key, claim.RoleImplementer, workingKey)

	before := f.handoverState("before-custody-change", source.Key, branch)
	f.requireDefect("the home daemon's restart", before.snap, defect)
	f.assertStart(working, source.Key, before.view.slot(t, "working"))
	f.assertStart(foreignWorker, source.Key, before.view.slot(t, "foreign-work"))
	if before.view.PlanTask == nil || before.view.PlanTask.Attempt != former.attempt || before.view.PlanTask.TeamRun != former.run {
		t.Fatalf("UNKNOWN: the former holder does not hold the plan before the handover: %+v", before.view.PlanTask)
	}
	reviewKey := before.view.slot(t, "prior-check").Key
	reviews := f.launchCount(source.Key, reviewKey)
	if reviews == 0 {
		t.Fatalf("UNKNOWN: no launch of the completed review %s was observed", reviewKey)
	}

	takeBefore := incoming.takeOf(source.Key, composedSourceRepo, "planner", before.view.PlanTask.ReadinessRevision)
	if status, answer := f.handoverAnswer(f.clients[f.other], "incoming-take-before-release", http.MethodPost,
		composedTakePath(source.Key, composedPlanTask), takeBefore); status != http.StatusConflict {
		t.Fatalf("the incoming team took the plan while the former holder still held it: HTTP %d %s", status, answer)
	}
	if held := f.workflow("custody-after-refused-take", source.Key).PlanTask; held == nil || held.Attempt != former.attempt || held.TeamRun != former.run {
		t.Fatalf("the refused take moved the plan away from the former holder: %+v", held)
	}

	if restartBefore {
		f.home.restart()
	}
	f.releasePlan("former-holder-release", former, source.Key)
	available := f.workflow("released-plan", source.Key)
	if available.PlanTask == nil || available.PlanTask.Attempt != "" {
		t.Fatalf("the former holder's release left a holder on the plan: %+v", available.PlanTask)
	}
	grant := f.takeFor("incoming-plan-grant", incoming, source.Key, composedPlanTask, composedSourceRepo, "planner",
		available.PlanTask.ReadinessRevision, http.StatusOK)
	if !restartBefore {
		f.home.restart()
	}

	after := f.handoverState("after-custody-change", source.Key, branch)
	planGrant, found := handoverAttemptOf(after.snap, grant.Attempt)
	if !found || planGrant.Task != composedPlanTask || planGrant.TeamRun != incoming.run {
		t.Fatalf("UNKNOWN: Dispatch shows no plan attempt %s for the incoming team %s: %+v", grant.Attempt, incoming.run, planGrant)
	}
	if planGrant.Previous != former.attempt {
		t.Fatalf("the new holder's plan grant starts over instead of continuing the former holder's grant: previous attempt %q, want %q",
			planGrant.Previous, former.attempt)
	}
	if after.view.PlanTask == nil || after.view.PlanTask.Attempt != grant.Attempt {
		t.Fatalf("the incoming team does not hold the plan after its take: %+v", after.view.PlanTask)
	}
	f.requireOriginalWork("the custody change", before, after, grant.Attempt, defect)
	if got := f.failedLaunch(after.view, "failed-launch"); got != failed {
		t.Fatalf("the custody change lost the failed launch %+v, Dispatch now shows %+v", failed, got)
	}
	if got := f.launchCount(source.Key, reviewKey); got != reviews {
		t.Fatalf("the custody change started the completed review again: %d launches, want %d", got, reviews)
	}
	if unheld := after.view.slot(t, "unheld"); unheld.Attempt != "" {
		t.Fatalf("the custody change took the unheld check without a take: %+v", unheld)
	}
	for _, w := range []composedWorker{working, foreignWorker} {
		if ticks, _, err := startTicks(w.start.PID); err != nil || ticks != w.start.StartTicks {
			t.Fatalf("the custody change replaced or stopped the worker of %s: ticks %d (%v), want %d", w.start.Task, ticks, err, w.start.StartTicks)
		}
	}
	f.requireOpenQuestion(source.Key, originalAsk, question, after.snap)
	originalKeys := map[string]string{}
	for _, task := range tasks {
		id, _ := task["id"].(string)
		originalKeys[id] = before.view.slot(t, id).Key
	}
	for _, team := range []composedTeam{incoming, foreign} {
		for _, slot := range f.workflow("no-copy-in-"+team.issue, team.issue).Tasks {
			if _, copied := originalKeys[slot.ID]; copied || slices.Contains(slices.Collect(maps.Values(originalKeys)), slot.Key) {
				t.Fatalf("the handover copied the original task %s (%s) into %s", slot.ID, slot.Key, team.issue)
			}
		}
	}

	delayed := plan()
	delayed["generation"] = 2
	former.planWriteFields(delayed)
	if status, answer := f.handoverAnswer(f.clients[f.home], "former-holder-delayed-plan-change", http.MethodPut,
		"/api/v2/issues/"+source.Key+"/plans/"+uuid.NewString(), delayed); status != http.StatusConflict {
		t.Fatalf("the former holder's delayed plan change returned HTTP %d, want HTTP 409: %s", status, answer)
	}
	stale := f.formerPlanTake(source.Key, former)
	if status, answer := f.handoverAnswer(f.clients[f.home], "former-holder-stale-acceptance", http.MethodPost,
		composedTakePath(source.Key, composedPlanTask), stale); status != http.StatusConflict {
		t.Fatalf("Dispatch accepted the former holder's stale plan grant again: HTTP %d %s", status, answer)
	}
	if status, answer := f.handoverAnswer(f.clients[f.home], "former-holder-stale-release", http.MethodPost,
		"/api/v2/issues/"+source.Key+"/tasks/@plan/release/close", map[string]string{"team_run": former.run, "attempt": former.attempt}); status != http.StatusConflict {
		t.Fatalf("Dispatch let the former holder release the plan it no longer holds: HTTP %d %s", status, answer)
	}
	fenced := f.handoverState("after-former-holder-commands", source.Key, branch)
	if fenced.view.Plan == nil || fenced.view.Plan.ID != planID || fenced.view.PlanTask == nil || fenced.view.PlanTask.Attempt != grant.Attempt {
		t.Fatalf("a command of the former holder changed the selected plan or the plan's holder: plan %+v, holder %+v", fenced.view.Plan, fenced.view.PlanTask)
	}
	f.requireOriginalWork("the former holder's commands", before, fenced, grant.Attempt, defect)

	unbound := f.registerRole(f.home, "composed-handover-unbound-"+uuid.NewString(), 1)
	workingHead := f.gitHome.Commit(t, branch, map[string]string{"work.txt": "finished after the handover\n"}, "Finish the original task after the handover")
	workingReport := f.submitWorkerReport(working, composedWorkerReportInput{
		Facts:              report.Facts{Summary: "The original worker finishes its attempt after the handover", Commit: workingHead, Body: `{}`},
		ExpectClosedStream: true,
		OtherSession:       unbound.session, OtherSubject: unbound.subject, OtherKeyDir: unbound.keyDir,
	})
	f.completed("working-report-after-handover", source.Key, working, workingReport)
	foreignHead := f.gitHome.Commit(t, "foreign-work", map[string]string{"foreign.txt": "finished by the other team\n"}, "Finish the other team's original task")
	foreignReport := f.submitWorkerReport(foreignWorker, composedWorkerReportInput{
		Facts:  report.Facts{Summary: "The other team's worker finishes its attempt after the handover", Commit: foreignHead, Body: `{}`},
		Replay: true,
	})
	f.completed("foreign-report-after-handover", source.Key, foreignWorker, foreignReport)
	f.assertStandingVerdict("prior-verdict-after-handover", source.Key, verdict)

	remaining := f.workflow("remaining-work", source.Key).slot(t, "unheld")
	if remaining.Attempt == "" {
		f.takeUnheld("remaining-unheld-grant", incoming, source.Key, remaining, composedSourceRepo, "tester")
	}
	next := f.workerFor(f.other, source.Key, claim.RoleTester, remaining.Key)
	unheld := f.workflow("remaining-work-started", source.Key).slot(t, "unheld")
	f.assertStart(next, source.Key, unheld)
	if executing, ok := next.start.Claim.Issue(); !ok || executing != incoming.issue || unheld.TeamRun != incoming.run {
		t.Fatalf("the remaining check runs under %s for team run %s, want the incoming team %s (%s)", next.start.Claim, unheld.TeamRun, incoming.issue, incoming.run)
	}

	final := f.handoverState("after-completion", source.Key, branch)
	f.requireDefect("the remaining check's start", final.snap, defect)
	if len(final.branch) <= len(before.branch) || !slices.Equal(final.branch[len(final.branch)-len(before.branch):], before.branch) {
		t.Fatalf("the retained branch lost or rewrote its earlier commits: before %q, after %q", before.branch, final.branch)
	}
	if !strings.HasPrefix(final.branch[0], workingHead+" ") {
		t.Fatalf("the retained branch does not end at the original worker's finished commit %s: %q", workingHead, final.branch)
	}
	var placed *report.Placement
	for _, a := range final.snap.Attempts {
		for _, launch := range a.Launches {
			if a.ID == next.start.Attempt && launch.Number == next.start.Launch {
				placed = launch.Placement
			}
		}
	}
	if placed == nil || final.snap.Repository == nil || placed.Repository != *final.snap.Repository || placed.Revision != workingHead {
		t.Fatalf("the new holder's remaining check does not start on the retained work %s in %v: placement %+v", workingHead, final.snap.Repository, placed)
	}
	for _, id := range []string{checked.start.Attempt, working.start.Attempt, foreignWorker.start.Attempt, failed.Attempt, deliverer.start.Attempt, late.start.Attempt} {
		was, _ := handoverAttemptOf(before.snap, id)
		now, found := handoverAttemptOf(final.snap, id)
		was.Report, now.Report, was.PassStands, now.PassStands = "", "", false, false
		if !found || !slices.Equal(was.Launches, now.Launches) || fmt.Sprint(was) != fmt.Sprint(now) {
			t.Fatalf("the original attempt %s changed its identity: before %+v, after %+v", id, was, now)
		}
	}
	for _, kept := range []report.Receipt{verdict, workingReport, foreignReport, defect.delivered, defect.finding} {
		now, found := handoverAttemptOf(final.snap, kept.Run)
		if !found || now.Report != kept.ID+" "+kept.Session+" "+kept.Commit+" "+kept.Verdict {
			t.Fatalf("the result %s of attempt %s is not kept under its author %s: %+v", kept.ID, kept.Run, kept.Session, now)
		}
	}
	current := f.home.issue(source.Key)
	if current.Status == "done" || current.Status == "backlog" || !sameComposedParent(current.Parent, source.Parent) ||
		final.snap.Project != before.snap.Project {
		t.Fatalf("the handover moved the source issue: status %s, parent %v, project %s (before project %s)", current.Status, current.Parent, final.snap.Project, before.snap.Project)
	}
	f.finish([]composedWorkerStart{checked.start, working.start, foreignWorker.start, next.start, deliverer.start, late.start},
		[]report.Receipt{verdict, workingReport, foreignReport, defect.delivered, defect.finding})
}

func (f *composedOutside) handoverState(label, issue, branch string) handoverState {
	f.t.Helper()
	answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var state handoverState
	if err := json.Unmarshal(answer, &state.view); err != nil || state.view.Issue != issue || state.view.Tasks == nil {
		f.t.Fatalf("UNKNOWN: Dispatch did not enumerate the workflow of %s: %s (%v)", issue, answer, err)
	}
	if err := json.Unmarshal(answer, &state.snap); err != nil {
		f.t.Fatalf("UNKNOWN: decode the workflow of %s: %v", issue, err)
	}
	status, body := dispatchAnswerAs(f.t, f.board.base, http.MethodGet, "/api/v1/issues/"+issue, nil, asPerson)
	var fields map[string]json.RawMessage
	if status != http.StatusOK || json.Unmarshal(body, &fields) != nil {
		f.t.Fatalf("UNKNOWN: read %s as the person: HTTP %d %s", issue, status, body)
	}
	state.issue = map[string]json.RawMessage{}
	for _, name := range handoverIssueFields {
		state.issue[name] = fields[name]
	}
	log, err := exec.Command("git", "--git-dir", f.gitHome.Dir(), "log", "--format=%H %an <%ae> %cn <%ce> %s", "refs/heads/"+branch).Output()
	if err != nil {
		f.t.Fatalf("UNKNOWN: read the retained branch %s: %v", branch, err)
	}
	state.branch = strings.Split(strings.TrimSpace(string(log)), "\n")
	composedCapture(f.t, f.name+"-"+label+"-state.json", map[string]any{"issue": state.issue, "branch": state.branch})
	return state
}

func (f *composedOutside) requireOriginalWork(stage string, before, after handoverState, planGrant string, defect handoverKeptDefect) {
	f.t.Helper()
	f.requireDefect(stage, after.snap, defect)
	if after.view.Plan == nil || before.view.Plan == nil || after.view.Plan.ID != before.view.Plan.ID || after.view.Plan.Version != before.view.Plan.Version {
		f.t.Fatalf("%s changed the selected plan: before %+v, after %+v", stage, before.view.Plan, after.view.Plan)
	}
	if was, now := handoverJSON(before.snap.Plan.Tasks), handoverJSON(after.snap.Plan.Tasks); was != now {
		f.t.Fatalf("%s changed the requirements of the original tasks: before %s, after %s", stage, was, now)
	}
	if len(after.view.Tasks) != len(before.view.Tasks) {
		f.t.Fatalf("%s changed the original task list: before %+v, after %+v", stage, before.view.Tasks, after.view.Tasks)
	}
	for _, was := range before.view.Tasks {
		now := after.view.slot(f.t, was.ID)
		if now.Key != was.Key || now.Attempt != was.Attempt || now.TeamRun != was.TeamRun {
			f.t.Fatalf("%s changed the original task %s: before %+v, after %+v", stage, was.ID, was, now)
		}
	}
	for _, was := range before.snap.Tasks {
		for _, now := range after.snap.Tasks {
			if now.ID == was.ID && now.TakeRepository != was.TakeRepository {
				f.t.Fatalf("%s changed the repository of task %s from %q to %q", stage, was.ID, was.TakeRepository, now.TakeRepository)
			}
		}
	}
	var added []string
	for _, a := range after.snap.Attempts {
		was, found := handoverAttemptOf(before.snap, a.ID)
		now, _ := handoverAttemptOf(after.snap, a.ID)
		switch {
		case !found && a.ID == planGrant:
		case !found:
			added = append(added, a.ID+" ("+a.Task+")")
		case fmt.Sprint(was) != fmt.Sprint(now):
			f.t.Fatalf("%s changed the original attempt %s: before %+v, after %+v", stage, a.ID, was, now)
		}
	}
	if len(added) != 0 || len(after.snap.Attempts) != len(before.snap.Attempts)+1 {
		f.t.Fatalf("%s created attempts beyond the new plan grant %s: %v (%d attempts before, %d after)", stage, planGrant, added,
			len(before.snap.Attempts), len(after.snap.Attempts))
	}
	if passes := handoverPasses(after.snap); !slices.Equal(passes, handoverPasses(before.snap)) {
		f.t.Fatalf("%s changed the standing passes: before %v, after %v", stage, handoverPasses(before.snap), passes)
	}
	for name, was := range before.issue {
		if !bytes.Equal(was, after.issue[name]) {
			f.t.Fatalf("%s changed the source issue's %s from %s to %s", stage, name, was, after.issue[name])
		}
	}
	approval := func(basis dispatch.WorkflowApprovalBasis) string {
		return handoverJSON([]any{basis.Required, basis.Approved, basis.Cited})
	}
	if was, now := approval(before.snap.Approval), approval(after.snap.Approval); was != now {
		f.t.Fatalf("%s changed the approved versions: before %s, after %s", stage, was, now)
	}
	links := func(snap dispatch.WorkflowSnapshot) string {
		return handoverJSON([]any{snap.Project, snap.Repository, snap.Parent, snap.Children})
	}
	if was, now := links(before.snap), links(after.snap); was != now {
		f.t.Fatalf("%s changed the source issue's project, repository or links: before %s, after %s", stage, was, now)
	}
	if !slices.Equal(after.branch, before.branch) {
		f.t.Fatalf("%s changed the retained branch or its authors: before %q, after %q", stage, before.branch, after.branch)
	}
}

func (f *composedOutside) requireOpenQuestion(issue string, original dispatch.WorkflowAsk, question string, snap dispatch.WorkflowSnapshot) {
	f.t.Helper()
	if !slices.ContainsFunc(snap.Asks, func(ask dispatch.WorkflowAsk) bool {
		return ask.ID == original.ID && ask.State == "open" && ask.Answer == nil && ask.Resolution == nil
	}) {
		f.t.Fatalf("the pending question %s is no longer open on %s: %+v", original.ID, issue, snap.Asks)
	}
	opened := 0
	for _, event := range scratchEventsOf(f.t, f.board.base, issue) {
		if event.Type == "ask.opened" && strings.Contains(string(event.Payload), question) {
			opened++
		}
	}
	if opened != 1 {
		f.t.Fatalf("the pending question on %s has %d opening records, want its one original record", issue, opened)
	}
}

func (f *composedOutside) formerPlanTake(issue string, former composedTeam) map[string]any {
	f.t.Helper()
	conn, err := pgxpool.New(f.t.Context(), f.home.pool.Config().ConnString())
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close()
	var request string
	var revision int64
	if err := conn.QueryRow(f.t.Context(), `select request_id::text, readiness_revision from task_take_requests
		where issue = $1 and task_key = $2 and team_run = $3::uuid and attempt = $4::uuid`,
		issue, composedPlanTask, former.run, former.attempt).Scan(&request, &revision); err != nil {
		f.t.Fatalf("UNKNOWN: the former holder kept no record of its plan grant %s: %v", former.attempt, err)
	}
	return map[string]any{"team_run": former.run, "request_id": request, "readiness_revision": revision}
}

func (f *composedOutside) handoverAnswer(client *http.Client, label, method, path string, input any) (int, []byte) {
	f.t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		f.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(f.t.Context(), method, f.origin+path, bytes.NewReader(encoded))
	if err != nil {
		f.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	evidence := map[string]any{"method": method, "path": path, "status": response.StatusCode, "body": string(answer)}
	if json.Valid(answer) {
		evidence["body"] = json.RawMessage(answer)
	}
	composedCapture(f.t, f.name+"-"+label+".json", evidence, f.origin, "http://dispatch.example", f.board.base, "http://dispatch.example")
	return response.StatusCode, answer
}

func (f *composedOutside) launchCount(issue, task string) int {
	count := 0
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		for _, launch := range f.workerRuntimes[rig].launchesFor(issue) {
			if launch.task == task {
				count++
			}
		}
	}
	return count
}

func handoverAttemptOf(snap dispatch.WorkflowSnapshot, id string) (handoverAttempt, bool) {
	for _, a := range snap.Attempts {
		if a.ID != id {
			continue
		}
		kept := handoverAttempt{ID: a.ID, Task: a.Task, TaskKey: a.TaskKey, TeamRun: a.TeamRun, TeamProject: a.TeamProject,
			TeamIssue: a.TeamIssue, PlanID: a.PlanID, Previous: a.Previous, PlanVersion: a.PlanVersion, PassStands: a.PassStands,
			Delivered: a.Delivered}
		for _, launch := range a.Launches {
			kept.Launches = append(kept.Launches, fmt.Sprintf("%d %s %s", launch.Number, launch.Session, launch.BindingID))
		}
		if a.Report != nil {
			kept.Report = a.Report.ID + " " + a.Report.Session + " " + a.Report.Commit + " " + a.Report.Verdict
		}
		return kept, true
	}
	return handoverAttempt{}, false
}

func handoverPasses(snap dispatch.WorkflowSnapshot) []string {
	var passes []string
	for _, a := range snap.Attempts {
		if a.PassStands {
			passes = append(passes, a.ID)
		}
	}
	slices.Sort(passes)
	return passes
}

func handoverJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "unencodable: " + err.Error()
	}
	return string(encoded)
}

func (f *composedOutside) handoverAdmit(r *personHandoverRig, issue scratchIssue) {
	f.t.Helper()
	review := r.approve(issue.PrimaryArtifactID)
	composedCapture(f.t, f.name+"-approved-spec-"+issue.Key+".json", review)
	r.addLabel(issue.Key, asPerson, "legion")
	r.admit(issue.Key)
	r.ready(issue.Key)
	if err := registerGateFact(f.t.Context(), r.apply, r.baseURL, r.scratch.token, issue.Key, record.DesignStepSpec, issue.PrimaryArtifactID, review.Version); err != nil {
		f.t.Fatalf("register the approved spec of %s: %v", issue.Key, err)
	}
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the design gate of "+issue.Key+" to open", r.d.stateMeets(func(s api.State) bool {
		gate := s.Issues[issue.Key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil && *gate.ApprovedVersion == review.Version
	}))
}

// handoverDefect has the original team deliver one change through a protected merge, then has a
// review of that merged change fail, so Dispatch records a defect of the delivered attempt before
// any custody change. It returns once the original team has also started the retro its delivery
// calls for, so no later start of the original team changes the census the custody change compares.
func (f *composedOutside) handoverDefect(listener *statesListener, pull composedPull, issue string) (composedWorker, composedWorker, handoverKeptDefect) {
	f.t.Helper()
	deliverer := f.workerFor(f.home, issue, claim.RoleImplementer, f.workflow("delivered-ready", issue).slot(f.t, "delivered").Key)
	f.assertStart(deliverer, issue, f.workflow("delivered-start", issue).slot(f.t, "delivered"))
	delivered := f.report(deliverer, report.Facts{Summary: "The original team's change is ready to merge", Commit: pull.head, Body: `{}`,
		PullRequest: pull.result()})
	f.completed("delivered-report", issue, deliverer, delivered)
	late := f.workerFor(f.home, issue, claim.RoleReviewer, f.workflow("late-review-ready", issue).slot(f.t, "late-review").Key)
	f.assertStart(late, issue, f.workflow("late-review-start", issue).slot(f.t, "late-review"))
	f.landDeliveryPull(listener, "delivered-protected", pull, true)
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		work, found := handoverAttemptOf(f.handoverSnapshot("delivered-merged", issue), deliverer.start.Attempt)
		return found && work.Delivered
	}) {
		f.t.Fatalf("UNKNOWN: Dispatch never counted the protected merge of %s#%d as the delivery of attempt %s",
			composedSourceRepo, pull.number, deliverer.start.Attempt)
	}
	finding := f.report(late, report.Facts{Summary: "The merged change breaks the original contract", Verdict: "fail",
		Commit: pull.head, Body: `{}`})
	kept := handoverKeptDefect{
		defect:  dispatch.WorkflowDefect{Attempt: deliverer.start.Attempt, Receipt: finding.ID},
		finding: finding, delivered: delivered,
	}
	var recorded dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		recorded = f.handoverSnapshot("defect-recorded", issue)
		return len(recorded.Defects) != 0
	}) {
		f.t.Fatalf("UNKNOWN: the failed review %s of the delivered attempt %s recorded no defect: %s",
			finding.ID, deliverer.start.Attempt, handoverJSON(recorded.Defects))
	}
	f.requireDefect("the failed review of the merged change", recorded, kept)
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return slices.ContainsFunc(f.handoverSnapshot("delivered-retro", issue).Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.Definition.Role == string(claim.RoleRetro) && len(a.Launches) != 0
		})
	}) {
		f.t.Fatalf("UNKNOWN: the original team started no retro of its delivered attempt %s", deliverer.start.Attempt)
	}
	return deliverer, late, kept
}

// requireDefect checks that the issue has exactly the one recorded defect, on the same delivered
// attempt, with the same finding report as its evidence.
func (f *composedOutside) requireDefect(stage string, snap dispatch.WorkflowSnapshot, want handoverKeptDefect) {
	f.t.Helper()
	if got, wanted := handoverJSON(snap.Defects), handoverJSON([]dispatch.WorkflowDefect{want.defect}); got != wanted {
		f.t.Fatalf("after %s the original work's defects are %s, want exactly %s", stage, got, wanted)
	}
	var work, finding *dispatch.WorkflowAttempt
	for i := range snap.Attempts {
		switch snap.Attempts[i].ID {
		case want.defect.Attempt:
			work = &snap.Attempts[i]
		case want.finding.Run:
			finding = &snap.Attempts[i]
		}
	}
	if work == nil || !work.Delivered || work.Report == nil || work.Report.ID != want.delivered.ID ||
		work.Report.Commit != want.delivered.Commit || work.Report.PullRequest == nil ||
		work.Report.PullRequest.Number != want.delivered.PullRequest.Number {
		f.t.Fatalf("after %s the defect no longer names the delivered attempt %s with its report %s: %s",
			stage, want.defect.Attempt, want.delivered.ID, handoverJSON(work))
	}
	if finding == nil || finding.Report == nil || finding.Report.ID != want.finding.ID || finding.Report.Session != want.finding.Session ||
		finding.Report.Commit != want.finding.Commit || finding.Report.Verdict != "fail" || finding.Report.Summary != want.finding.Summary {
		f.t.Fatalf("after %s the evidence of the defect, report %s of attempt %s by %s, is not kept: %s",
			stage, want.finding.ID, want.finding.Run, want.finding.Session, handoverJSON(finding))
	}
}

func (f *composedOutside) handoverSnapshot(label, issue string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var snap dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answer, &snap); err != nil || snap.Issue != issue {
		f.t.Fatalf("UNKNOWN: decode the workflow of %s: %s (%v)", issue, answer, err)
	}
	return snap
}
