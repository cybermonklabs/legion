package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	revisionModel      = "revision-implementation-model"
	revisionFirstModel = "revision-original-model"
)

func newRevisionRig(t *testing.T) *tasksRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{revisionFirstModel, revisionModel}
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	r.worker(claim.RoleArchitect).walksSteps.Store(true)
	r.worker(claim.RoleArchitect).turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, r.worker(claim.RoleArchitect).session)
	return r
}

func giveRevision(t *testing.T, r *tasksRig, artifact, text string, wantVersion int) (int, string) {
	t.Helper()
	if got := r.document("plan.md", text); got != artifact {
		t.Fatalf("version %d wrote another artifact %s, want the same plan %s", wantVersion, got, artifact)
	}
	return r.registerPlan(artifact, wantVersion)
}

func startRevisionPlan(t *testing.T, r *tasksRig, text string, first ...phase.Phase) string {
	t.Helper()
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("version 1: register_plan = %d %s, want 200", status, body)
	}
	want := phase.Implementing
	if len(first) != 0 {
		want = first[0]
	}
	r.openGate(want)
	return artifact
}

func takeRevision(t *testing.T, r *tasksRig, artifact, text string, version int) {
	t.Helper()
	if status, body := giveRevision(t, r, artifact, text, version); status != http.StatusOK {
		t.Fatalf("version %d: register_plan = %d %s, want 200", version, status, body)
	}
}

func revisionPrompt(r *tasksRig, task string, p phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(fmt.Sprintf("task %s in %s", task, p), func(s taskStep) bool {
		return s.task == task && s.phase == string(p)
	})
}

func revisionRun(t *testing.T, r *tasksRig, task string, role claim.Role) record.Run {
	t.Helper()
	run, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the open revision attempt", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		runs, err := record.NewStore().OpenRuns(ctx, tx, []string{r.key})
		if err != nil {
			return record.Run{}, err
		}
		var found record.Run
		for _, run := range runs {
			if run.Ref.Task().String() == task && run.Role == role && run.Ref.Kind() == record.PlaceStep {
				if found.Mark == record.RunOpen {
					return record.Run{}, fmt.Errorf("two open attempts of task %s with role %s: %v and %v", task, role, found.Ref, run.Ref)
				}
				found = run
			}
		}
		return found, nil
	})
	if err != nil || run.Mark != record.RunOpen {
		t.Fatalf("read the open %s attempt of task %s: %+v, %v", role, task, run, err)
	}
	return run
}

func assertRevisionKeepsRun(t *testing.T, r *tasksRig, before record.Run, agent *stepClaimant) {
	t.Helper()
	after := revisionRun(t, r, before.Ref.Task().String(), before.Role)
	if after.Ref != before.Ref || after.Claim != before.Claim || after.Entry.Entry != before.Entry.Entry ||
		!after.StartedAt.Equal(before.StartedAt) || r.d.claim(agent.token).Session != agent.session {
		t.Fatalf("revision interrupted attempt %+v: now %+v and claim session %q", before, after, r.d.claim(agent.token).Session)
	}
}

func revisionRole(name, kind, model string) string {
	return fmt.Sprintf(":::plan_role{#%s type=%q model=%q}\nWork on the issue's next step.\n:::\n\n", name, kind, model)
}

func mergingRevisionPlan(steps ...string) string {
	return planOf(append(steps, "acceptance:owner")...)
}

func TestRegisterPlanVersionsRunTheApprovedChangeCheck(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	v1 := tasksPlan{order: []string{"a", "g", "k", "z"}, needs: map[string][]string{"g": {"a"}, "k": {"a"}, "z": {"g", "k"}},
		steps: map[string]string{"a": "implementer tester", "g": "implementer reviewer", "k": "tester", "z": "implementer reviewer acceptance:owner"}}
	artifact := startRevisionPlan(t, r, r.planText(v1))
	implementer, a := revisionPrompt(r, "a", phase.Implementing)
	first := revisionRun(t, r, "a", claim.RoleImplementer)
	launch := lastLaunch(t, r.rt, implementer.token)
	v2 := tasksPlan{order: []string{"a", "f", "g", "z"}, needs: map[string][]string{"g": {"a"}, "z": {"f", "g"}},
		steps: map[string]string{"a": "implementer tester", "f": "implementer reviewer", "g": "implementer tester", "z": "implementer reviewer acceptance:owner"}}
	takeRevision(t, r, artifact, r.planText(v2), 2)
	f, fFirst := revisionPrompt(r, "f", phase.Implementing)
	states := r.taskStates()
	if states["f"] != record.TaskRunning || states["g"] != record.TaskWaiting {
		t.Fatalf("version 2: F must run while G still waits, tasks = %v", states)
	}
	if _, exists := states["k"]; exists {
		t.Fatalf("version 2: K was not removed, tasks = %v", states)
	}
	v2.steps["a"] = "revision-implementer reviewer tester"
	role := revisionRole("revision-implementer", "implementation", revisionModel)
	takeRevision(t, r, artifact, role+r.planText(v2), 3)
	assertRevisionKeepsRun(t, r, first, implementer)
	if current := lastLaunch(t, r.rt, implementer.token); current.BootToken != launch.BootToken || current.Model != launch.Model {
		t.Fatalf("version 3 relaunched A's implementer or changed its model: before %q, after %q", launch.Model, current.Model)
	}
	r.implement(implementer, a)
	reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
	r.requestChanges(reviewer, review)
	second, again := revisionPrompt(r, "a", phase.Step)
	if spec := lastLaunch(t, r.rt, second.token); spec.Role != "revision-implementer" || spec.Model != revisionModel {
		t.Fatalf("version 3: A's next implementation runs as %s on %q, want revision-implementer on %s", spec.Role, spec.Model, revisionModel)
	}
	r.implementFiles(second, again, map[string]string{"a.txt": "A's implementation after the failed review.\n"})
	reviewer, review = revisionPrompt(r, "a", phase.Reviewing)
	oldReview := revisionRun(t, r, "a", claim.RoleReviewer)

	v2.steps["a"] = "revision-implementer tester"
	fourth := role + r.planText(v2)
	takeRevision(t, r, artifact, fourth, 4)
	tester, test := revisionPrompt(r, "a", phase.Testing)
	assertRemovedRevisionAttempt(t, r, artifact, oldReview, reviewer, review)
	r.test(tester, test)
	r.implement(f, fFirst)
	f, fReview := revisionPrompt(r, "f", phase.Reviewing)
	r.review(f, fReview)
	g, gFirst := revisionPrompt(r, "g", phase.Implementing)
	r.implement(g, gFirst)
	g, gTest := revisionPrompt(r, "g", phase.Testing)
	r.test(g, gTest)
	var kStarts int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and task = 'k'`, r.key).Scan(&kStarts); err != nil || kStarts != 0 {
		t.Fatalf("version 2: read K's starts = %d, %v; want no starts", kStarts, err)
	}

	ref := func(task string) string { return "dispatch://" + r.key + "/artifact/plan-md#b-" + task }
	fifth := fourth + fmt.Sprintf(`:::plan_task{#p steps="implementer acceptance:owner" merges="true"}
Work P.
:::

:::plan_task{#q steps="implementer acceptance:owner" merges="true"}
Work Q.
:::

:::plan_task{#tp steps="tester acceptance:owner" needs=%q attests=%q}
Attest P.
:::

:::plan_task{#tq steps="tester acceptance:owner" needs=%q attests=%q}
Attest Q.
:::
`, ref("p")+" "+ref("q"), ref("p"), ref("p")+" "+ref("q"), ref("q"))
	status, body := giveRevision(t, r, artifact, fifth, 5)
	var refusal api.PlanRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("version 5: decode register_plan = %d %s: %v", status, body, err)
	}
	if status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 {
		t.Fatalf("version 5: register_plan = %d %s, want only the wait-cycle refusal", status, body)
	}
	reason := strings.ToLower(refusal.Reasons[0].Reason)
	if !strings.Contains(reason, "cycle") {
		t.Fatalf("version 5 named no wait cycle: %s", body)
	}
	words := strings.FieldsFunc(reason, func(r rune) bool { return r < 'a' || r > 'z' })
	for _, task := range []string{"p", "q", "tp", "tq"} {
		if !slices.Contains(words, task) {
			t.Fatalf("version 5's wait cycle does not name %s: %s", task, body)
		}
	}
	for _, task := range []string{"p", "q", "tp", "tq"} {
		if _, exists := r.taskStates()[task]; exists {
			t.Fatalf("refused version 5 left task %s recorded", task)
		}
	}
}

func assertRemovedRevisionAttempt(t *testing.T, r *tasksRig, artifact string, before record.Run, agent *stepClaimant, step taskStep) {
	t.Helper()
	if c := r.d.claim(agent.token); c.Session != agent.session {
		t.Fatalf("removing A's review lost the reviewer's session: claim has %q, want %q", c.Session, agent.session)
	}
	messages := func() []listenerPublish {
		var matched []listenerPublish
		for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(agent.token)) {
			if strings.Contains(published.Message, "removed") && strings.Contains(published.Message, "ended") {
				matched = append(matched, published)
			}
		}
		return matched
	}
	testwait.Eventually(t, "the notice ending A's removed review", func() bool { return len(messages()) > 0 })
	req := api.HandoffCompleteRequest{Summary: "late review of the removed attempt", Commit: r.repo.Head(t, step.branch), Report: r.report(agent.session, "review")}
	if status, body := r.complete(agent, req); status >= 200 && status < 300 {
		t.Fatalf("a late report for removed attempt %v was taken: %d %s", before.Ref, status, body)
	}
	var mark string
	if err := r.st.Pool().QueryRow(t.Context(), `select run from step_starts where issue = $1 and generation = $2
		and task = $3 and kind = 'step' and place = $4 and starts = $5`, r.key, before.Ref.Generation(), before.Ref.Task().String(),
		before.Ref.Position(), before.Ref.Starts()).Scan(&mark); err != nil || mark != "ended" {
		t.Fatalf("the removed attempt %v stands %q, %v; want ended", before.Ref, mark, err)
	}
	if got := messages(); len(got) != 1 || got[0].DedupeKey == "" {
		t.Fatalf("removing A's step from %s sent %+v; want one reasoned notice with a retry key", artifact, got)
	}
	agent.endTurn()
}

func TestRegisterPlanRevisesFutureStepsAndNextAttempt(t *testing.T) {
	t.Parallel()
	t.Run("append a future reviewer while the implementer runs", func(t *testing.T) {
		r := newTasksRig(t, false)
		artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer", "tester"))
		worker, step := revisionPrompt(r, "a", phase.Implementing)
		active := revisionRun(t, r, "a", claim.RoleImplementer)
		takeRevision(t, r, artifact, mergingRevisionPlan("implementer", "reviewer", "tester"), 2)
		assertRevisionKeepsRun(t, r, active, worker)
		r.implement(worker, step)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		r.review(reviewer, review)
		tester, test := revisionPrompt(r, "a", phase.Testing)
		r.test(tester, test)
	})
	t.Run("the replacement key takes effect after a return", func(t *testing.T) {
		r := newTasksRig(t, false)
		artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer:old", "reviewer"))
		worker, step := revisionPrompt(r, "a", phase.Implementing)
		active := revisionRun(t, r, "a", claim.RoleImplementer)
		const nextText = "Write the revised implementation."
		text := strings.Replace(mergingRevisionPlan("implementer:new", "reviewer", "tester"), "Make the change the issue asks for.", nextText, 1)
		takeRevision(t, r, artifact, text, 2)
		assertRevisionKeepsRun(t, r, active, worker)
		r.implement(worker, step)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		if !strings.Contains(review.text, nextText) {
			t.Fatalf("the first review lacks the new text: %q", review.text)
		}
		r.requestChanges(reviewer, review)
		next, reopened := revisionPrompt(r, "a", phase.Implementing)
		if next.token == worker.token || !strings.Contains(reopened.text, nextText) {
			t.Fatalf("next attempt kept the old agent or text: the claim is %s, the task is %q", next.token, reopened.text)
		}
	})
	t.Run("the tie keeps the running step rather than the completed step", func(t *testing.T) {
		r := newTasksRig(t, false)
		artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer", "planner", "reviewer"))
		implementer, work := revisionPrompt(r, "a", phase.Implementing)
		r.implement(implementer, work)
		planner, _ := revisionPrompt(r, "a", phase.Planning)
		active := revisionRun(t, r, "a", claim.RolePlanner)
		takeRevision(t, r, artifact, mergingRevisionPlan("planner", "implementer", "reviewer"), 2)
		assertRevisionKeepsRun(t, r, active, planner)
	})
	t.Run("a new need and a changed future step while the implementer runs", func(t *testing.T) {
		r := newTasksRig(t, false)
		p := tasksPlan{
			order: []string{"a", "b", "z"},
			needs: map[string][]string{"z": {"a", "b"}},
			steps: map[string]string{"a": "implementer tester:at", "b": "implementer tester:bt", "z": "tester acceptance:owner"},
		}
		artifact := startRevisionPlan(t, r, r.planText(p))
		worker, step := revisionPrompt(r, "a", phase.Implementing)
		active := revisionRun(t, r, "a", claim.RoleImplementer)
		b, bStep := revisionPrompt(r, "b", phase.Implementing)
		p.needs["a"] = []string{"b"}
		p.steps["a"] = "implementer reviewer:ar"
		takeRevision(t, r, artifact, r.planText(p), 2)
		assertRevisionKeepsRun(t, r, active, worker)
		r.implement(b, bStep)
		bTester, bTest := revisionPrompt(r, "b", phase.Testing)
		r.test(bTester, bTest)
		r.implement(worker, step)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		r.review(reviewer, review)
	})
}

func TestALostSessionAfterARevisionRelaunchesWithTheAttemptsRole(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	impl, probe := claim.RoleImplementer, claim.Role("probe")
	text := func(model, taskText string) string {
		return revisionRole(string(probe), "testing", model) + strings.Replace(mergingRevisionPlan("implementer", string(probe)), "Make the change the issue asks for.", taskText, 1)
	}
	artifact := startRevisionPlan(t, r, text(revisionFirstModel, "Test the original plan."))
	implementer, work := revisionPrompt(r, "a", phase.Implementing)
	if lastLaunch(t, r.rt, implementer.token).Role != impl {
		t.Fatal("the first step did not launch the implementer")
	}
	r.implement(implementer, work)
	worker, _ := revisionPrompt(r, "a", phase.Step)
	before := revisionRun(t, r, "a", probe)
	if got := lastLaunch(t, r.rt, worker.token); got.Model != revisionFirstModel || got.Role != probe {
		t.Fatalf("old attempt launched as %s on %s", got.Role, got.Model)
	}
	const revised = "Test the revised plan."
	takeRevision(t, r, artifact, text(revisionModel, revised), 2)
	assertRevisionKeepsRun(t, r, before, worker)
	r.loseSession(worker)
	fresh, prompt := revisionPrompt(r, "a", phase.Step)
	if spec := lastLaunch(t, r.rt, fresh.token); spec.Model != revisionFirstModel || spec.Role != probe ||
		fresh.session == worker.session || !strings.Contains(prompt.text, revised) {
		t.Fatalf("lost-session launch = role %s model %q session %s, prompt %q; want old role/model and new session/text", spec.Role, spec.Model, fresh.session, prompt.text)
	}
	if after := revisionRun(t, r, "a", probe); before.Ref != after.Ref {
		t.Fatalf("a lost session created another attempt: %v became %v", before.Ref, after.Ref)
	}
}

func TestRegisterPlanEndsOnlyARemovedRunningStep(t *testing.T) {
	t.Parallel()
	t.Run("remove the open review", func(t *testing.T) {
		r := newTasksRig(t, false)
		artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer", "reviewer", "tester"))
		implementer, work := revisionPrompt(r, "a", phase.Implementing)
		r.implement(implementer, work)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		before := revisionRun(t, r, "a", claim.RoleReviewer)
		takeRevision(t, r, artifact, mergingRevisionPlan("implementer", "tester"), 2)
		_, _ = revisionPrompt(r, "a", phase.Testing)
		assertRemovedRevisionAttempt(t, r, artifact, before, reviewer, review)
	})
	t.Run("keep the other member of the join", func(t *testing.T) {
		r := newTasksRig(t, false)
		artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer", "reviewer+tester"))
		implementer, work := revisionPrompt(r, "a", phase.Implementing)
		r.implement(implementer, work)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		tester, test := revisionPrompt(r, "a", phase.Testing)
		removed := revisionRun(t, r, "a", claim.RoleReviewer)
		kept := revisionRun(t, r, "a", claim.RoleTester)
		takeRevision(t, r, artifact, mergingRevisionPlan("implementer", "tester"), 2)
		assertRevisionKeepsRun(t, r, kept, tester)
		assertRemovedRevisionAttempt(t, r, artifact, removed, reviewer, review)
		r.test(tester, test)
	})
	t.Run("remove a review that is still waiting for its agent", func(t *testing.T) {
		r := newTasksRig(t, false)
		p := tasksPlan{
			order: []string{"a", "b", "z"},
			needs: map[string][]string{"z": {"a", "b"}},
			steps: map[string]string{"a": "implementer reviewer:shared", "b": "implementer reviewer:shared tester", "z": "tester acceptance:owner"},
		}
		artifact := startRevisionPlan(t, r, r.planText(p))
		a, aStep := revisionPrompt(r, "a", phase.Implementing)
		b, bStep := revisionPrompt(r, "b", phase.Implementing)
		r.implement(a, aStep)
		reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
		active := revisionRun(t, r, "a", claim.RoleReviewer)
		r.implement(b, bStep)
		testwait.Eventually(t, "B's review waiting for A to release the reviewer", func() bool {
			return r.taskRows()["b"].wait == record.StepWaitAgent
		})
		p.steps["b"] = "implementer tester"
		takeRevision(t, r, artifact, r.planText(p), 2)
		tester, test := revisionPrompt(r, "b", phase.Testing)
		assertRevisionKeepsRun(t, r, active, reviewer)
		var reviews int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and task = 'b' and role = 'reviewer'`,
			r.key).Scan(&reviews); err != nil || reviews != 0 {
			t.Fatalf("removing a waiting review created a run of B's reviewer: %d rows, %v", reviews, err)
		}
		r.review(reviewer, review)
		r.test(tester, test)
	})
}

func TestRegisterPlanRevisionSurvivesBacklogPauseAndTodo(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	p := tasksPlan{
		order: []string{"a", "b", "z"},
		needs: map[string][]string{"z": {"a", "b"}},
		steps: map[string]string{"a": "planner implementer reviewer", "b": "planner implementer reviewer", "z": "tester acceptance:owner"},
	}
	firstText := r.planText(p)
	artifact := startRevisionPlan(t, r, firstText, phase.Planning)
	for _, task := range []string{"a", "b"} {
		planner, _ := revisionPrompt(r, task, phase.Planning)
		req := api.HandoffCompleteRequest{Summary: "planned " + task, Report: r.report(planner.session, "plan")}
		if status, body := r.complete(planner, req); status != http.StatusOK {
			t.Fatalf("complete planner of task %s: %d %s", task, status, body)
		}
		planner.endTurn()
	}
	a, work := revisionPrompt(r, "a", phase.Implementing)
	b, _ := revisionPrompt(r, "b", phase.Implementing)
	working := revisionRun(t, r, "a", claim.RoleImplementer)
	quiet := revisionRun(t, r, "b", claim.RoleImplementer)
	owner := r.worker(claim.RoleArchitect)
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop",
		map[string]string{"grantId": owner.grant(), "issue": r.key, "task": "a"}, false)
	if status >= 200 && status < 300 {
		t.Fatalf("the former stop_task route took the owner's call: %d %s", status, body)
	}
	assertRevisionKeepsRun(t, r, working, a)
	assertRevisionKeepsRun(t, r, quiet, b)
	const revisedText = "Review the implementation against the revised task."
	second := strings.Replace(firstText, "Write a.txt, the work of task a.", revisedText, 1)
	takeRevision(t, r, artifact, second, 2)
	assertRevisionKeepsRun(t, r, working, a)
	assertRevisionKeepsRun(t, r, quiet, b)
	r.implement(a, work)
	reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
	if !strings.Contains(review.text, revisedText) {
		t.Fatalf("review did not receive the text from version 2: %q", review.text)
	}
	reviewing := revisionRun(t, r, "a", claim.RoleReviewer)
	third := strings.Replace(second, `#a steps="planner implementer reviewer"`, `#a steps="planner implementer:next reviewer"`, 1)
	if third == second {
		t.Fatal("the fixture failed to change A's implementer")
	}
	takeRevision(t, r, artifact, third, 3)
	assertRevisionKeepsRun(t, r, reviewing, reviewer)
	assertRevisionKeepsRun(t, r, quiet, b)
	status, body = r.d.request(http.MethodPost, "/legion/v1/project/pause",
		api.ProjectPauseRequest{GrantID: owner.grant(), Reason: "an architect cannot pause the project"}, false)
	if status != http.StatusForbidden || !strings.Contains(string(body), "CONTROLLER_REQUIRED") {
		t.Fatalf("the architect's pause = %d %s, want 403 CONTROLLER_REQUIRED", status, body)
	}
	assertRevisionKeepsRun(t, r, reviewing, reviewer)
	assertRevisionKeepsRun(t, r, quiet, b)

	before := r.repo.Head(t, review.branch)
	if before == "" || before != r.lasts["a"] {
		t.Fatalf("before the pause A's pushed work is %s, but GitHub holds %s", r.lasts["a"], before)
	}
	reviewer.endTurn()
	b.endTurn()
	personStatus := func(status string) {
		t.Helper()
		var changed createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": status}, http.StatusOK, &changed)
		testwait.Eventually(t, "the person's "+status+" event", func() bool {
			return readIssue(t, r.st.Pool(), r.key).LastDispatchSeq >= changed.LastSeq
		})
	}
	personStatus("backlog")
	testwait.Eventually(t, "the backlog pause and release of A's admission slot", func() bool {
		issue := readIssue(t, r.st.Pool(), r.key)
		var held bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, r.key).Scan(&held); err != nil {
			t.Fatalf("read the backlog issue's slot: %v", err)
		}
		return issue.DispatchStatus == "backlog" && !held
	})
	if got := r.repo.Head(t, review.branch); got != before {
		t.Fatalf("the backlog move wrote %s on A's branch at %s", got, before)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	for token, c := range r.claims {
		r.ended[token] = true
		c.closeConn()
	}
	r.boot()
	personStatus("todo")
	_, resumed := revisionPrompt(r, "a", phase.Reviewing)
	_, sibling := revisionPrompt(r, "b", phase.Implementing)
	if !strings.Contains(resumed.text, revisedText) || resumed.place != 3 || sibling.place != 2 ||
		r.took("a", phase.Planning) != 1 || r.took("a", phase.Implementing) != 1 {
		t.Fatalf("todo did not resume both tasks where they paused: resumed %v", r.walkedLines())
	}
}

func TestARunningTaskFailingANewRefusalIsRefusedWithTheFixNamed(t *testing.T) {
	t.Parallel()
	const changedText = "Apply the revision without restarting the current review."
	for _, tc := range []struct {
		name, invalid, reason string
	}{
		{
			name:    "attester shares the implementation key",
			invalid: mergingRevisionPlan("implementer:writer", "reviewer:writer"),
			reason:  "Use a different key or leave the key empty.",
		},
		{
			name:    "merging task lacks a final owner acceptance",
			invalid: planOf("implementer:writer", "reviewer:after"),
			reason:  "its last step must be acceptance:owner.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			artifact := startRevisionPlan(t, r, mergingRevisionPlan("implementer:writer", "reviewer:before"))
			implementer, work := revisionPrompt(r, "a", phase.Implementing)
			r.implement(implementer, work)
			reviewer, review := revisionPrompt(r, "a", phase.Reviewing)
			active := revisionRun(t, r, "a", claim.RoleReviewer)
			changeText := func(markdown string) string {
				return strings.Replace(markdown, "Make the change the issue asks for.", changedText, 1)
			}
			status, body := giveRevision(t, r, artifact, changeText(tc.invalid), 2)
			var refusal api.PlanRefusal
			if err := json.Unmarshal([]byte(body), &refusal); err != nil || status != http.StatusConflict ||
				refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool {
				return reason.Task == "a" && strings.Contains(reason.Reason, tc.reason)
			}) {
				t.Fatalf("invalid revision answered %d %s, want 409 PLAN_REFUSED naming A and %q", status, body, tc.reason)
			}
			var selected int
			if err := r.st.Pool().QueryRow(t.Context(), `select max(version) from issue_plans where issue = $1 and generation = $2`,
				r.key, active.Ref.Generation()).Scan(&selected); err != nil || selected != 1 {
				t.Fatalf("after refusal, selected plan version = %d, %v; want unchanged version 1", selected, err)
			}
			assertRevisionKeepsRun(t, r, active, reviewer)

			// Dispatch versions are immutable, so give the same change with the fix
			// as the next document version.
			takeRevision(t, r, artifact, changeText(mergingRevisionPlan("implementer:writer", "reviewer:after")), 3)
			assertRevisionKeepsRun(t, r, active, reviewer)
			r.requestChanges(reviewer, review)
			implementer, work = revisionPrompt(r, "a", phase.Implementing)
			r.implement(implementer, work)
			next, retry := revisionPrompt(r, "a", phase.Reviewing)
			if next.token == reviewer.token || !strings.Contains(retry.text, changedText) {
				t.Fatalf("the next review ran on %s with task %q, want the new agent and text", next.token, retry.text)
			}
		})
	}
}

func TestALaterVersionKeepsALegacyDoneTaskWithoutOwnerAcceptance(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	legacy := tasksPlan{
		order: []string{"a", "b", "z"},
		needs: map[string][]string{"z": {"b"}},
		steps: map[string]string{
			"a": "implementer reviewer",
			"b": "implementer reviewer",
			"z": "tester acceptance:owner",
		},
	}
	first := strings.Replace(r.planText(legacy), "{#a ", `{#a merges="true" `, 1)
	artifact := r.document("plan.md", first)
	generation := readIssue(t, r.st.Pool(), r.key).Generation
	owner := r.worker(claim.RoleArchitect).token
	records := record.NewStore()
	version := record.PlanVersion{Issue: r.key, Generation: generation, Version: 1, ArtifactID: artifact,
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now()}
	tasks := make([]record.PlanTask, 0, len(legacy.order))
	var steps []record.PlanStep
	for _, id := range legacy.order {
		task := record.PlanTask{Issue: r.key, Generation: generation, Task: id, PlanVersion: 1,
			BlockText: fmt.Sprintf("Write %s.txt, the work of task %s.", id, id),
			Needs:     legacy.needs[id], State: record.TaskWaiting}
		if id == "a" {
			task.State, task.Place, task.Merges = record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge}, true
		}
		tasks = append(tasks, task)
		line, err := stepplan.ParseSteps(legacy.steps[id])
		if err != nil {
			t.Fatal(err)
		}
		for i, step := range line {
			steps = append(steps, record.PlanStep{Issue: r.key, Generation: generation, Task: id,
				Position: i + 1, Role: step.Role, Type: record.BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key})
		}
	}
	// A finished under the earlier release. Loading its selected rows does not ask
	// today's registration route to take a new plan that omits owner acceptance.
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, r.key, generation)
		if err != nil {
			return err
		}
		a, found := stored.TaskOf("a")
		if !found {
			return fmt.Errorf("the legacy plan did not store finished task A")
		}
		_, err = records.AssignTaskBranch(ctx, tx, a.ID)
		return err
	}); err != nil {
		t.Fatalf("seed the legacy plan: %v", err)
	}
	r.openGate(phase.Implementing)
	worker, _ := revisionPrompt(r, "b", phase.Implementing)
	active := revisionRun(t, r, "b", claim.RoleImplementer)
	readPlan := func() *record.StoredPlan {
		t.Helper()
		stored, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the selected legacy plan", func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
			return records.Plan(ctx, tx, r.key, generation)
		})
		if err != nil || stored == nil {
			t.Fatalf("read the selected legacy plan: %v", err)
		}
		return stored
	}
	before := readPlan()
	a, ok := before.TaskOf("a")
	if !ok || a.State != record.TaskDone || !a.Merges || !slices.Equal(stepplan.Words(record.NamedSteps(before.Steps["a"])), []string{"implementer", "reviewer"}) {
		t.Fatalf("legacy fixture must hold a done merging task without acceptance: task %+v, steps %+v", a, before.Steps["a"])
	}

	const revised = "Continue B using the revised task text."
	second := strings.Replace(first, "Write b.txt, the work of task b.", revised, 1)
	takeRevision(t, r, artifact, second, 2)
	after := readPlan()
	b, ok := after.TaskOf("b")
	if after.Version.Version != 2 || !ok || b.BlockText != revised {
		t.Fatalf("the revision did not select version 2 and B's new text: version %+v, task %+v", after.Version, b)
	}
	kept, ok := after.TaskOf("a")
	if !ok || kept.State != record.TaskDone || kept.Place != a.Place || kept.Branch != a.Branch ||
		kept.BlockText != a.BlockText || !kept.Merges || !slices.Equal(after.Steps["a"], before.Steps["a"]) {
		t.Fatalf("carrying the done task changed it: before %+v, after %+v, steps %+v", a, kept, after.Steps["a"])
	}
	assertRevisionKeepsRun(t, r, active, worker)

	// Even adding the now-required acceptance step is an edit to a done task.
	third := strings.Replace(second, `#a merges="true" steps="implementer reviewer"`,
		`#a merges="true" steps="implementer reviewer acceptance:owner"`, 1)
	if third == second {
		t.Fatal("the control did not change the done task")
	}
	status, body := giveRevision(t, r, artifact, third, 3)
	var refusal api.Failure
	if err := json.Unmarshal([]byte(body), &refusal); err != nil || status != http.StatusConflict || refusal.Code != "TASK_DONE" {
		t.Fatalf("editing the done task answered %d %s, want 409 TASK_DONE", status, body)
	}
	if selected := readPlan().Version.Version; selected != 2 {
		t.Fatalf("the refused edit selected version %d, want to keep version 2", selected)
	}
}

func TestProjectResumeWithIdleReleaseOffLeavesBacklogPaused(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{}
	})
	ready, parked := r.issue(1), r.issue(2)
	backlogged := r.root(parked, phase.Done)
	backlogged.Status, backlogged.DispatchStatus = "backlog", "backlog"
	r.seed(backlogged)
	r.boot()
	if n := r.count(`select count(*) from issues where key = $1 and dispatch_status = 'backlog'`, parked); n != 1 {
		t.Fatalf("the fixture did not boot with backlogged work: found %d rows for %s", n, parked)
	}
	r.pauseProject()
	r.board.show(ready, "todo")
	r.applyFact("dispatch", "ready-during-pause", intake.DispatchIssue{
		Key: ready, Seq: 1, Type: "task", Status: "todo", Title: ready, Rank: "U", HandedOver: true, ResolvedRepo: liveRepo,
	})
	if admission := r.state().Admission; !slices.Contains(admission.Waiting, ready) ||
		slices.Contains(admission.Active, ready) || slices.Contains(admission.Active, parked) {
		t.Fatalf("the paused admission is %+v; want runnable %s waiting and backlogged %s inactive", admission, ready, parked)
	}
	r.resumeProject()
	testwait.Eventually(t, "the resume to admit the runnable issue without another action", func() bool {
		state := r.state()
		return slices.Contains(state.Admission.Active, ready)
	})
	if admission := r.state().Admission; slices.Contains(admission.Active, parked) || slices.Contains(admission.Waiting, parked) {
		t.Fatalf("resuming the project also resumed backlogged issue %s: %+v", parked, admission)
	}
	if n := r.count(`select count(*) from issues where key = $1 and dispatch_status = 'backlog'`, parked); n != 1 {
		t.Fatalf("project resume changed the recorded backlog status of %s", parked)
	}
	if calls := r.rt.launchesOf(r.token(parked, claim.RoleArchitect)); len(calls) != 0 {
		t.Fatalf("resuming the project launched backlogged issue %s: %+v", parked, calls)
	}
}
