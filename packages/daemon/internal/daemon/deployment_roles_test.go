// An issue that the release before this one left mid-walk goes on under this release.
//
// The test boots the whole daemon (startDaemonWithin) over the package's broker, the real store,
// the real outbox and the real Dispatch of this package's tests (startScratchDispatchOn), and walks
// the issue through the transports production has, as the step records' walks do (stepRecordsRig,
// step_records_test.go): each role's agent works over the worker stream and the daemon's routes,
// and the review and the merge reach the daemon as GitHub's envelopes on the stream. What is stood
// in for lies outside the walk: GitHub's REST API (stepRecordsGitHub), and the panes, which the
// fake runtime launches and the test plays.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// deploymentChecker is the role of the type testing the settings define, with a prompt file
	// and a model, and deploymentProber the one of the same type that names no model.
	deploymentChecker claim.Role = "checker"
	deploymentProber  claim.Role = "prober"
	// deploymentCheckerModel is the model the settings give checker.
	deploymentCheckerModel = "checker-model"
	// deploymentCheckerPrompt is the text of checker's prompt file.
	deploymentCheckerPrompt = "You are the checker of this deployment: run the issue's acceptance checks against the pull request's head and report pass or fail."
	// deploymentTaskText is the text of the one task of the plan seeded here.
	deploymentTaskText = "Make the change the issue asks for, and leave it ready for its checks."
	// deploymentRating and deploymentReason are the rating the retro gives the plan, and its
	// reason (stepRecordsRig.retro).
	deploymentRating = 4
	deploymentReason = "The plan fit the work."
)

// deploymentRoles writes prompt files for deploymentChecker and deploymentProber under a temporary
// directory of t and returns their config.Role entries.
func deploymentRoles(t *testing.T) []config.Role {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return []config.Role{
		{Name: deploymentChecker, Type: "testing", PromptFile: write("checker.md", deploymentCheckerPrompt), Model: deploymentCheckerModel, GitHubApp: config.RoleAppReview},
		{Name: deploymentProber, Type: "testing", PromptFile: write("prober.md", "You are the prober of this deployment: probe the change and report pass or fail."), GitHubApp: config.RoleAppReview},
	}
}

// Each issue uses its own owner's plan, including deployment roles and the default plan.
// The controls exercise an unmodelled role, deleted plan rows and a removed deployment role.
func TestEachIssueWalksItsOwnStepsWithADeploymentRole(t *testing.T) {
	t.Parallel()
	roles := deploymentRoles(t)
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Roles = roles
	r := newOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 6, config.Project{})
	byDefault, checked, reordered, unmodelled, rowsDeleted, refused := r.issues[0].key, r.issues[1].key, r.issues[2].key,
		r.issues[3].key, r.issues[4].key, r.issues[5].key

	r.on(byDefault)
	r.openGate(phase.Planning)
	r.walkSteps(ownerStepsDefault)
	waitDeploymentSteps(r.stepRecordsRig, "default", false, []deploymentStepWant{
		{kind: "step", step: 1, role: "planner", typ: "planning", model: stepRecordsModel},
		{kind: "step", step: 2, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 3, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "step", step: 4, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "retro", role: "implementer"}, {kind: "merge", role: "merger"},
	})
	r.on(checked)
	r.givePlan("implementer", "checker")
	if err := r.walkImplementerChecker(); err != nil {
		t.Fatal(err)
	}
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: "checker", typ: "testing", model: deploymentCheckerModel},
		{kind: "retro", role: "implementer"}, {kind: "merge", role: "merger"},
	})
	r.on(reordered)
	r.givePlan("implementer", "reviewer", "tester")
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.review("APPROVED", phase.Testing)
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), r.lastStepInto())
	r.retro()
	r.merge()
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "step", step: 3, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "retro", role: "implementer"}, {kind: "merge", role: "merger"},
	})
	t.Run("control 1: a role with no model", func(t *testing.T) {
		r.on(unmodelled)
		r.givePlan("implementer", "prober")
		r.openGate(phase.Implementing)
		r.github.open("legion/"+r.key, r.number)
		r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Step)
		prober := r.worker(deploymentProber)
		if model := lastLaunch(t, r.rt, prober.token).Model; model != "" {
			t.Fatalf("prober's launch names model %q, want none", model)
		}
		prober.take()
		r.finish(prober, "", api.HandoffCompleteRequest{Summary: "every probe holds", Commit: stepRecordsHead, Verdict: "pass"}, r.lastStepInto())
		r.retro()
		r.merge()
		waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
			{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
			{kind: "step", step: 2, role: "prober", typ: "testing", model: stepRecordsModel},
			{kind: "retro", role: "implementer"}, {kind: "merge", role: "merger"},
		})
	})
	t.Run("control 2: the plan rows deleted before the gate opens", func(t *testing.T) {
		r.on(rowsDeleted)
		r.givePlan("implementer", "checker")
		r.deletePlanRows()
		err := r.walkImplementerChecker()
		if want := rowsDeleted + "'s gate opened and its first step is planning"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the plan-less walk returned %v, want %q", err, want)
		}
		r.awaitLaunch(r.token(claim.RolePlanner))
	})
	t.Run("control 3: checker taken out of the settings", func(t *testing.T) {
		r.restartWith(func() {
			r.cfg.Roles = slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == deploymentChecker })
			for token, c := range r.claims {
				if c.issue != rowsDeleted && c.issue != refused {
					delete(r.claims, token)
				}
			}
		})
		r.on(refused)
		status, body := r.registerPlan(r.document("plan.md", planOf("implementer", "checker")), 1)
		if status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") || !strings.Contains(body, string(deploymentChecker)) {
			t.Fatalf("register_plan without checker = %d %s, want 409 PLAN_REFUSED naming checker", status, body)
		}
	})
}

func (r *ownerStepsRig) walkImplementerChecker() error {
	r.t.Helper()
	if first := r.firstStep(); first != phase.Implementing {
		return fmt.Errorf("%s's gate opened and its first step is %s, want implementing", r.key, first)
	}
	r.github.open("legion/"+r.key, r.number)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Step)
	checker := r.worker(deploymentChecker)
	spec := lastLaunch(r.t, r.rt, checker.token)
	if spec.Model != deploymentCheckerModel {
		return fmt.Errorf("checker's launch model = %q, want %s", spec.Model, deploymentCheckerModel)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		return err
	}
	if !strings.Contains(prompt, deploymentCheckerPrompt) {
		return fmt.Errorf("checker's launch prompt lacks %q: %s", deploymentCheckerPrompt, prompt)
	}
	task := checker.takeTask()
	for _, want := range []string{r.key, "Make the change the issue asks for.", " Step 1 (implementer) reported:"} {
		if !strings.Contains(task, want) {
			return fmt.Errorf("checker's task lacks %q: %s", want, task)
		}
	}
	r.finish(checker, "", api.HandoffCompleteRequest{Summary: "every check holds", Commit: stepRecordsHead, Verdict: "pass"}, r.lastStepInto())
	r.retro()
	r.merge()
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
		if launches := r.launchesOfRole(role); len(launches) != 0 {
			return fmt.Errorf("%s's %s launched %v, want never", r.key, role, launches)
		}
	}
	return nil
}

// An issue the release before this one left at testing goes on under this release. The store holds
// every migration of the release before, every one below this release's deployment_roles, applied
// by hand (storeOfTheEarlierRelease), and the record of one issue at testing, written with plain SQL
// in the columns of the release before: its task a at step 2 of the owner's plan `implementer
// tester reviewer`, the implementer's step done and the tester's claim a launch the earlier daemon
// began (seedEarlierReleaseIssue). This release's migrations then run on it, as a deploy runs them,
// and the whole daemon boots on it. The tester's pass moves the task to step 3 at reviewing, the
// issue goes on to its merge, its retro rates the plan 4 with its reason, and the read of its steps
// names the retro with that rating and that reason. The merge moves the issue to verifying, and
// the read of its checks the merge queues closes it, since its close waits for nothing; the test
// waits for done there, since the way back, the transaction in the header of the deployment_roles
// migration as an operator copies it out, writes the phase check of the release before, which
// holds no verifying. The way back then succeeds on that store with the daemon stopped.
//
// The fault: this release's walk keys its rows by place (Walk.row matches row.FromPlace against
// Walk.placeIn), so an issue whose stored step position is lost stops at its next report. The
// control drops plan_tasks.position in walkOfTask (Place: record.TaskPlace{Kind: task.Place.Kind}),
// leaving placeIn unable to match the task's place; the tester's pass then moves nothing and the
// walk fails waiting for reviewing.
func TestAnIssueOfTheEarlierReleaseGoesOnUnderThisRelease(t *testing.T) {
	t.Parallel()
	r := newEarlierReleaseRig(t)
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	if kind, position := r.taskPlace(); kind != "step" || position != 3 {
		t.Fatalf("after the tester's pass %s's task a stands at %s %d, want step 3", r.key, kind, position)
	}
	r.review("APPROVED", phase.Retro)
	r.retro()
	r.merge()
	r.waitPhase(phase.Done)
	waitDeploymentSteps(r.stepRecordsRig, "a", false, []deploymentStepWant{
		{kind: "step", step: 2, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "step", step: 3, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	r.d.stop()
	if _, err := r.st.Pool().Exec(context.Background(), wayBackOf(t, deploymentRolesMigration), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("the way back of the deployment's roles on the store whose issue of the release before ran to done: %v", err)
	}
	var recorded int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from schema_version where version = $1`,
		r.migrationVersion).Scan(&recorded); err != nil {
		t.Fatalf("read the version row of the deployment's roles after the way back: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("after the way back the store records the version %d %d times, want none", r.migrationVersion, recorded)
	}
}

// A key retains its name across a plan edit from checker:k to tester:k. Its tester step runs
// on that retained claim, re-roled to tester, while an independent implementation keeps working.
// The canonical tester claim runs no step.
func TestARetainedNameOfADeploymentRoleStartsTheTesterOnItsKeysClaim(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Roles = deploymentRoles(t)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	ctx := context.Background()
	checkerStep := string(deploymentChecker) + ":k"
	p := tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
		steps: map[string]string{"a": "implementer " + checkerStep, "b": "implementer:b", "c": "reviewer"}}
	artifact := r.document("plan.md", r.planText(p))
	r.registeredRunning(artifact, 1)
	p.steps["a"] = "implementer tester:k"
	if replaced := r.upload("plan.md", r.planText(p), r.live(artifact).Token); replaced.id != artifact || replaced.version != 2 {
		t.Fatalf("the owner's replacement of plan.md stored %+v, want version 2 of %s", replaced, artifact)
	}
	r.registeredRunning(artifact, 2)

	claimRoles := func() map[claim.Token]claim.Role {
		t.Helper()
		rows, err := r.st.Pool().Query(ctx, `select token, role from claims where issue = $1`, r.key)
		if err != nil {
			t.Fatalf("read the claims of %s: %v", r.key, err)
		}
		defer rows.Close()
		held := map[claim.Token]claim.Role{}
		for rows.Next() {
			var token, role string
			if err := rows.Scan(&token, &role); err != nil {
				t.Fatal(err)
			}
			held[claim.Token(token)] = claim.Role(role)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return held
	}
	checker, implementer, tester := r.token(deploymentChecker), r.token(claim.RoleImplementer), r.token(claim.RoleTester)
	rows, err := r.st.Pool().Query(ctx, `select s.task, s.role, coalesce(s.agent_key, ''), coalesce(s.agent, '') from plan_steps s
		join issues i on i.key = s.issue and i.generation = s.generation where s.issue = $1 order by s.task, s.position`, r.key)
	if err != nil {
		t.Fatalf("read the plan steps of %s: %v", r.key, err)
	}
	var steps []string
	for rows.Next() {
		var task, role, key, agent string
		if err := rows.Scan(&task, &role, &key, &agent); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, fmt.Sprintf("%s:%s:%s=%s", task, role, key, agent))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a:implementer:=implementer", "a:tester:k=" + string(deploymentChecker),
		"b:implementer:b=implementer-2", "c:reviewer:=reviewer"}; !slices.Equal(steps, want) {
		t.Fatalf("premise: the plan steps of %s's version 2 = %v, want %v: k keeps the checker's name on the tester's step", r.key, steps, want)
	}
	for token, role := range claimRoles() {
		if token == checker || role == deploymentChecker {
			t.Fatalf("premise: %s already holds the checker's claim %s (%s)", r.key, token, role)
		}
	}

	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	aStep, _ := taskStepOf(starts["a"].prompt)
	r.workStep(starts["a"].agent, aStep)
	var started string
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the start of "+r.key+"'s tester step", func() bool {
		if err := r.st.Pool().QueryRow(ctx, `select coalesce((select claim from step_starts where issue = $1 and task = 'a'
			and kind = 'step' and place = 2 order by starts desc limit 1), '')`, r.key).Scan(&started); err != nil {
			t.Fatalf("read the start of %s's tester step: %v", r.key, err)
		}
		return started != ""
	})
	if claim.Token(started) != checker {
		t.Fatalf("k's tester step of %s started on %s, want its retained claim %s, not %s", r.key, started, checker, tester)
	}
	agent, step := r.nextStep("a's tester to start while b's implementer keeps working")
	if agent.token != checker || agent.role != claim.RoleTester || step.task != "a" || step.place != 2 || step.phase != string(phase.Testing) {
		t.Fatalf("a's tester step reached %s (%s) on %+v, want step 2 on key k's claim %s as tester", agent.token, agent.role, step, checker)
	}
	if sibling := r.taskRows()["b"]; sibling.state != record.TaskRunning || sibling.wait != record.StepWaitNone || !sibling.open {
		t.Fatalf("while a's tester works, b stands %+v; want its independent step still running with no wait", sibling)
	}
	r.workStep(agent, step)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a's tester to pass its task", func() bool {
		return r.taskRows()["a"].state.StepsPassed()
	})
	if sibling := r.taskRows()["b"]; sibling.state != record.TaskRunning || sibling.wait != record.StepWaitNone || !sibling.open {
		t.Fatalf("after a's tester passed, b stands %+v; want its own step still running", sibling)
	}
	held := claimRoles()
	b := starts["b"].agent
	if _, ok := held[tester]; ok || held[implementer] != claim.RoleImplementer || held[checker] != claim.RoleTester ||
		b.token == checker || b.token == implementer || held[b.token] != claim.RoleImplementer {
		t.Fatalf("the claims of %s = %v, want distinct implementers %s/%s and keyed tester %s, and no canonical tester %s",
			r.key, held, implementer, b.token, checker, tester)
	}
	bStep, _ := taskStepOf(starts["b"].prompt)
	r.workStep(b, bStep)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "b's independent implementer to pass its task", func() bool {
		return r.taskRows()["b"].state.StepsPassed()
	})
	if spawns, resumes := r.launchCount(checker, "Spawn"), r.launchCount(checker, "Resume"); spawns+resumes != 1 {
		t.Fatalf("the runtime launched key k's retained claim %s %d times, want once as tester", checker, spawns+resumes)
	}
}

// deploymentStepWant is one record of a task's read: its kind, its place, its role and type, and,
// for a record of kind step, the model that answered it. Each is attempt 1, ended passed.
type deploymentStepWant struct {
	kind             string
	step             int
	role, typ, model string
}

// deploymentStepsRead is the read of an issue's steps, as Dispatch answers GET
// /api/v1/issues/{key}/steps, the read `dispatch steps` makes, with the rating a retro's record
// carries and its reason.
type deploymentStepsRead struct {
	Tasks []struct {
		Task  string               `json:"task"`
		Steps []deploymentStepRead `json:"steps"`
	} `json:"tasks"`
}

// deploymentStepRead is one record of the read: stepRecordRead's fields, with the rating a retro
// gives the plan and its reason.
type deploymentStepRead struct {
	stepRecordRead
	Rating       *int    `json:"rating"`
	RatingReason *string `json:"rating_reason"`
}

// waitDeploymentSteps waits for the read of r's issue to hold each record of want, of task, and,
// with exact, no other record; the retro carries deploymentRating and deploymentReason. It fails
// with deploymentStepsHold's last answer.
func waitDeploymentSteps(r *stepRecordsRig, task string, exact bool, want []deploymentStepWant) {
	r.t.Helper()
	var last error
	if !testwait.Holds(stepRecordsWait, time.Second, func() bool {
		var read deploymentStepsRead
		if last = r.personRead("/api/v1/issues/"+r.key+"/steps", &read); last != nil {
			return false
		}
		last = deploymentStepsHold(read, task, want, exact)
		return last == nil
	}) {
		r.t.Fatalf("the steps of %s never held task %s's walk: %v", r.key, task, last)
	}
}

// deploymentStepsHold says whether read holds each record of want, each of task, attempt 1, ended
// passed, with an agent, each of kind step with its type, its session and the model that answered
// it, and the retro with deploymentRating and deploymentReason; with exact, it holds no other
// record. The error names the first record that is missing or wrong.
func deploymentStepsHold(read deploymentStepsRead, task string, want []deploymentStepWant, exact bool) error {
	var records []deploymentStepRead
	for _, listed := range read.Tasks {
		records = append(records, listed.Steps...)
	}
	for _, w := range want {
		name := fmt.Sprintf("%s %d %s", w.kind, w.step, w.role)
		at := slices.IndexFunc(records, func(got deploymentStepRead) bool {
			return got.Kind == w.kind && got.Step == w.step && got.Attempt == 1
		})
		if at < 0 {
			return fmt.Errorf("the read holds no record of %s", name)
		}
		got := records[at]
		switch {
		case got.Task != task || got.Role != w.role || got.Type != w.typ || got.Agent == "":
			return fmt.Errorf("%s is task %q, role %q, type %q, agent %q; want task %s, role %s, type %q and an agent", name, got.Task, got.Role, got.Type, got.Agent, task, w.role, w.typ)
		case got.StartedAt == nil || got.EndedAt == nil || got.Result != "passed":
			return fmt.Errorf("%s started %v, ended %v with result %q; want a start, an end and passed", name, got.StartedAt, got.EndedAt, got.Result)
		case w.kind == "step" && (got.Session == "" || got.Model != w.model):
			return fmt.Errorf("%s names session %q and model %q, want its agent's session and the model %s", name, got.Session, got.Model, w.model)
		case w.kind == "retro" && (got.Rating == nil || *got.Rating != deploymentRating || got.RatingReason == nil || *got.RatingReason != deploymentReason):
			return fmt.Errorf("the retro names the rating %v and the reason %v, want %d and %q", deref(got.Rating), deref(got.RatingReason), deploymentRating, deploymentReason)
		}
	}
	if exact && len(records) != len(want) {
		return fmt.Errorf("the read holds %d records, want %d", len(records), len(want))
	}
	return nil
}

// deref is what p points at, or nil, as a value a message prints.
func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// deploymentRolesMigration ends the name of this release's migration of the deployment's roles,
// the first one of the release. It is found by its name rather than its number, so the store of the
// release before is the same whatever number a later merge gives it.
const deploymentRolesMigration = "_deployment_roles.up.sql"

// earlierReleaseRig is the walk's rig on the store the release before this one leaves, with its one
// issue at testing, and the version of the migration whose way back the test runs.
type earlierReleaseRig struct {
	*stepRecordsRig
	migrationVersion int
}

// newEarlierReleaseRig is the store the release before leaves (storeOfTheEarlierRelease), seeded with
// one issue at testing (seedEarlierReleaseIssue), migrated to this release's schema, with the daemon
// booted on it at the real Dispatch of this package's tests and the issue's architect and tester
// resumed in the sessions the earlier daemon recorded.
func newEarlierReleaseRig(t *testing.T) *earlierReleaseRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn, version := storeOfTheEarlierRelease(t)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	proof.cfg.Project = "ER" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 4
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &earlierReleaseRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: startScratchDispatchOn(t, scratchDispatchOptions{}),
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, migrationVersion: version}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Release before"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	const title = "An issue of the release before goes on"
	created, spec := r.approvedIssue(title)
	status := workflow.PhaseStatus(phase.Testing)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, number: int(number), retroBefore: true})
	r.on(created.Key)
	r.github.open("legion/"+r.key, r.number)
	sessions := r.seedEarlierReleaseIssue(title, status, created.Rank, created.LastSeq, spec)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store the release before left to this release's schema: %v", err)
	}
	r.boot()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester} {
		r.resume(role, sessions[role])
	}
	return r
}

// storeOfTheEarlierRelease is a database of this test's own carrying every embedded migration whose
// version is below this release's first (deploymentRolesMigration), applied by hand in version
// order (applyMigrationsByHand): the schema the release before leaves. It answers the store, its URL
// and the version of this release's first migration.
func storeOfTheEarlierRelease(t *testing.T) (*store.Store, string, int) {
	t.Helper()
	dsn := testdb.Database(t, "legion_earlier_release")
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the release before leaves: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	first := 0
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, deploymentRolesMigration) {
			first = migration.Version
		}
	}
	if first == 0 {
		t.Fatalf("no embedded migration ends %s, the first one of this release", deploymentRolesMigration)
	}
	var before []migrations.Migration
	for _, migration := range all {
		if migration.Version < first {
			before = append(before, migration)
		}
	}
	applyMigrationsByHand(t, st, before)
	return st, dsn, first
}

// earlierReleaseSession is a session the earlier daemon recorded on a claim: its id and its file.
type earlierReleaseSession struct {
	id, file string
}

// seedEarlierReleaseIssue writes the walk's issue as the release before leaves it at testing, with
// plain SQL in its columns: the root handed to Legion, its tree under the workflow, its design gate
// open on spec, its primary document, which the person approved at version 1 (approvedIssue), so
// the read of Dispatch before the merger's start finds the approval (designGateStandsInDispatch),
// its slot, its open pull request of the task a, the owner's plan `implementer tester reviewer` at
// version 1 with its task a running at step 2 (plan_tasks.running_kind step, position 2), the count
// of starts of steps 1 and 2, the implementer's phases row of its done step 1, the tester's row
// raised at entry 1 for step 2, and the claims of the architect and the tester, each a launch the
// earlier daemon began in the session it recorded, which the boot resumes. It answers those
// sessions.
func (r *earlierReleaseRig) seedEarlierReleaseIssue(title, status, rank string, seq int64, spec string) map[claim.Role]earlierReleaseSession {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the columns of the release before: %v", what, err)
		}
	}
	key := r.key
	implementer, tester := string(r.token(claim.RoleImplementer)), string(r.token(claim.RoleTester))
	exec("the root "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $1, $2, $3, 'testing', 1, $4, $5, $6, true, $4, $7, 'main', $7)`,
		key, r.cfg.Project, title, status, rank, seq, liveRepo)
	exec("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, key)
	exec("the design gate of "+key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 1, 1, true, 'spec')`, key, spec)
	exec("the slot of "+key, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, key)
	exec("the pull request of "+key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		key, liveRepo, r.number, claim.IssueBranch(key), stepRecordsHead)
	exec("the plan of "+key, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', $2, $3, now() - interval '5 hours')`, key, "plan-"+key, string(r.token(claim.RoleArchitect)))
	exec("the task a of "+key, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ($1, 1, 'a', 1, $2, 'running', 'step', 2)`, key, deploymentTaskText)
	exec("the steps of task a of "+key, `insert into plan_steps (issue, generation, task, position, role, type)
		values ($1, 1, 'a', 1, 'implementer', 'implementation'), ($1, 1, 'a', 2, 'tester', 'testing'), ($1, 1, 'a', 3, 'reviewer', 'review')`, key)
	exec("the implementer's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict, summary,
		last_handoff, completed_at, step_task, step_place) values ($1, 'implementer', $2, $3, 0, 0, '', 'implemented', $4,
		now() - interval '2 hours', 'a', 1)`, key, implementer, stepRecordsHead, "implement-record-"+key)
	// The tester's entry carries the resume task the earlier daemon stored for it, in the shape the
	// workflow composes a resume of testing (workflow's Engine.ResumeTask): the engine reads this
	// release's columns, which the store the release before left does not hold yet, so the text is
	// written here.
	testerTask := fmt.Sprintf("Continue %s. Issue: %s. Phase: %s. Working copy: branch %s. Resume the existing phase work.",
		title, key, phase.Testing, claim.IssueBranch(key))
	exec("the tester's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		last_handoff, entry, entry_task, entry_raised_at, step_task, step_place) values ($1, 'tester', $2, '', 0, '', '', '', 1, $3,
		now() - interval '1 hour', 'a', 2)`, key, tester, testerTask)
	sessions := map[claim.Role]earlierReleaseSession{}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester} {
		token := r.token(role)
		kept := earlierReleaseSession{id: "ses_" + string(role) + "_" + strings.ToLower(key), file: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
		sessions[role] = kept
		exec("the "+string(role)+"'s claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
			tree_epoch, plugin_contract) values ($1, $2, $3, $3, $4, 1, $5, $6, 'launching', 0, 0, 0, 0, $7, 1, 1, $8)`,
			string(token), r.project, key, string(role), kept.id, kept.file, supervise.HashBootToken("interrupted-"+string(token)),
			api.OwnerPlanContract)
		writePrompt(t, r.cfg, token)
	}
	return sessions
}

// resume is the pane of role's claim on the walk's issue coming up in the launch the boot made of
// it: the launch resumes the session the earlier daemon recorded, and the pane says hello with the
// launch's boot token, registers in that session and says ready, as the plugin of the deployed
// release does.
func (r *earlierReleaseRig) resume(role claim.Role, kept earlierReleaseSession) {
	t := r.t
	t.Helper()
	token := r.token(role)
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	if launch.ResumeSessionFile != kept.file {
		t.Fatalf("the boot launched %s with the session file %q, want a resume of %s, the one the earlier daemon recorded", token, launch.ResumeSessionFile, kept.file)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: r.key, tree: r.key, role: role, session: kept.id, model: stepRecordsModel,
		setModel: stepRecordsModel, bootToken: launch.BootToken, sh: dialShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: kept.id, OmpSessionFile: kept.file, AgentID: kept.id, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s in its session %s = %d %s, want 200", token, kept.id, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: kept.id, Secret: c.secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	r.claims[token] = c
}

// taskPlace is where the walk's issue's task a stands, as its plan_tasks row holds it: the kind of
// the act it runs and its position.
func (r *earlierReleaseRig) taskPlace() (string, int) {
	r.t.Helper()
	var kind string
	var position int
	if err := r.st.Pool().QueryRow(context.Background(), `select running_kind, position from plan_tasks
		where issue = $1 and generation = 1 and task = 'a'`, r.key).Scan(&kind, &position); err != nil {
		r.t.Fatalf("read where %s's task a stands: %v", r.key, err)
	}
	return kind, position
}

// wayBackStart opens the way back in a migration's header and wayBackEnd ends it: what stands
// between them is what psql reads on its standard input.
const (
	wayBackStart = "psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'"
	wayBackEnd   = "SQL"
)

// wayBackOf is the way back in the header of the embedded migration whose name ends suffix, as an
// operator copies it out of the file: the lines between the psql line and the heredoc's end, each
// without the comment marker and the header's own indent. A header with no such block, or a block
// that never ends, stops the test, since running nothing would pass.
func wayBackOf(t *testing.T, suffix string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if !strings.HasSuffix(migration.Name, suffix) {
			continue
		}
		var block []string
		opened := false
		for _, line := range strings.Split(migration.SQL, "\n") {
			comment, isComment := strings.CutPrefix(line, "--")
			if !isComment {
				break
			}
			switch text := strings.TrimSpace(comment); {
			case !opened && text == wayBackStart:
				opened = true
			case opened && text == wayBackEnd:
				if len(block) == 0 {
					t.Fatalf("the way back in the header of %s holds no statement", migration.Name)
				}
				return strings.Join(block, "\n")
			case opened:
				block = append(block, strings.TrimPrefix(comment, "   "))
			}
		}
		t.Fatalf("the header of %s holds no way back that opens with %q and ends with %q", migration.Name, wayBackStart, wayBackEnd)
	}
	t.Fatalf("no embedded migration ends %s", suffix)
	return ""
}
