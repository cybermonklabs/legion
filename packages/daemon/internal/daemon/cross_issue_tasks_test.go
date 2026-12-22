package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Drive both directions of the dependency with the same task ids in both plans.
func TestQualifiedNeedsAcrossAParentAndChild(t *testing.T) {
	r := newQualifiedNeedsRig(t, nil)
	parent := r.key
	child := releaseQualifiedNeedsChild(r, "Measure the instrument's response")
	// Give the prerequisites and their namesakes local consumers, so each
	// can reach the same pass milestone without merging.
	p := qualifiedTaskBlock("a", "implementer reviewer") +
		qualifiedTaskBlock("c", "implementer reviewer") +
		qualifiedTaskBlock("b", "implementer reviewer", qualifiedTaskRef(parent, "a")) +
		qualifiedTaskBlock("b-tail", "implementer reviewer", qualifiedTaskRef(parent, "b"))
	parentDoc := giveQualifiedNeedsPlan(r, parent, p)
	qEnding := qualifiedTaskBlock("a", "implementer reviewer") +
		qualifiedTaskBlock("a-tail", "implementer reviewer", qualifiedTaskRef(child, "a")) +
		qualifiedTaskBlock("e", "tester", qualifiedTaskRef(child, "b"))
	childDoc := giveQualifiedNeedsPlan(r, child,
		qualifiedTaskBlock("b", "implementer reviewer", qualifiedTaskRef(parent, "a"))+qEnding)
	r.documentOf(parent, "plan.md", p+qualifiedTaskBlock("d", "implementer reviewer", qualifiedTaskRef(child, "b")))
	registerQualifiedPlan(r, parent, parentDoc, 2)

	// Register the cycle while neither side has started, so a refusal cannot be
	// attributed to a plan edit changing a task that already has a running step.
	r.documentOf(child, "plan.md", qualifiedTaskBlock("b", "implementer reviewer", qualifiedTaskRef(parent, "d"))+qEnding)
	requireQualifiedPlanRefusal(r, child, childDoc, 2, "form a cycle", "task d of "+parent, "task b of "+child)
	requireQualifiedPlanVersions(r, child, 1)
	requireNoQualifiedTaskStart(r, parent, "d")
	requireNoQualifiedTaskStart(r, child, "b")

	r.openGate(phase.Implementing)
	_, _ = qualifiedNeedsStep(r, parent, "c", phase.Implementing, 1)
	a, aStep := qualifiedNeedsStep(r, parent, "a", phase.Implementing, 1)
	otherA, otherAStep := qualifiedNeedsStep(r, child, "a", phase.Implementing, 1)
	requireQualifiedTaskWaiting(r, parent, "d")
	requireQualifiedTaskWaiting(r, child, "b")
	passQualifiedNeedsTask(r, otherA, otherAStep)
	otherAHead := r.lasts["a"]
	requireQualifiedTaskWaiting(r, child, "b")
	passQualifiedNeedsTask(r, a, aStep)

	b, bStep := qualifiedNeedsStep(r, child, "b", phase.Implementing, 1)
	requireQualifiedJoin(r, bStep, r.lasts["a"], otherAHead)
	otherB, otherBStep := qualifiedNeedsStep(r, parent, "b", phase.Implementing, 1)
	passQualifiedNeedsTask(r, otherB, otherBStep)
	otherBHead := r.lasts["b"]
	requireQualifiedTaskWaiting(r, parent, "d")
	passQualifiedNeedsTask(r, b, bStep)

	_, dStep := qualifiedNeedsStep(r, parent, "d", phase.Implementing, 1)
	requireQualifiedJoin(r, dStep, r.lasts["b"], otherBHead)
	if label := "task b of " + child; !strings.Contains(dStep.text, label) {
		t.Errorf("task d's brief does not name %q:\n%s", label, dStep.text)
	}
	if state := r.taskStates()["c"]; state != record.TaskRunning {
		t.Errorf("independent task c is %s when d starts, want running", state)
	}
	if issue := recordOf(t, r.st.Pool(), r.records, child); issue.Phase == phase.Verifying || issue.Phase == phase.Done {
		t.Fatalf("child %s was already %s when d started, want work still unfinished", child, issue.Phase)
	}
	_, _ = qualifiedNeedsStep(r, child, "e", phase.Testing, 1)
	if states := r.taskStates(); states["b"] != record.TaskPassed || states["e"] != record.TaskRunning {
		t.Fatalf("child tasks after d started: %v, want b passed and e still running", states)
	}
}

func requireQualifiedJoin(r *tasksRig, dependent taskStep, want, wrong string) {
	r.t.Helper()
	joined := r.repo.Head(r.t, dependent.branch)
	if want == "" || wrong == "" || want == wrong {
		r.t.Fatalf("task %s needs two distinct revisions for the ancestry check: want %q, wrong %q", dependent.task, want, wrong)
	}
	if !r.ancestor(want, joined) || r.ancestor(wrong, joined) {
		r.t.Fatalf("task %s joined %s, want it to contain %s and not contain %s", dependent.task, joined, want, wrong)
	}
}

func TestRegisteredParentNeedsOnlyTheSelectedChildTask(t *testing.T) {
	for _, first := range []string{"a", "b"} {
		t.Run(first+" passes first", func(t *testing.T) {
			r := newQualifiedNeedsRig(t, nil)
			parent := r.key
			child := releaseQualifiedNeedsChild(r, "Measure the instrument's response")
			giveQualifiedNeedsPlan(r, child, qualifiedTaskBlock("b", "implementer reviewer")+
				qualifiedTaskBlock("e", "tester", qualifiedTaskRef(child, "b")))
			giveQualifiedNeedsPlan(r, parent, qualifiedTaskBlock("a", "implementer reviewer")+
				qualifiedTaskBlock("d", "implementer reviewer", qualifiedTaskRef(parent, "a"), qualifiedTaskRef(child, "b")))

			r.openGate(phase.Implementing)
			a, aStep := qualifiedNeedsStep(r, parent, "a", phase.Implementing, 1)
			b, bStep := qualifiedNeedsStep(r, child, "b", phase.Implementing, 1)
			requireQualifiedTaskWaiting(r, parent, "d")
			if first == "a" {
				passQualifiedNeedsTask(r, a, aStep)
				requireQualifiedTaskWaiting(r, parent, "d")
				passQualifiedNeedsTask(r, b, bStep)
			} else {
				passQualifiedNeedsTask(r, b, bStep)
				requireQualifiedTaskWaiting(r, parent, "d")
				passQualifiedNeedsTask(r, a, aStep)
			}

			_, dStep := qualifiedNeedsStep(r, parent, "d", phase.Implementing, 1)
			if label := "task b of " + child; !strings.Contains(dStep.text, label) {
				t.Errorf("task d's brief does not name %q:\n%s", label, dStep.text)
			}
			r.startsFrom("d", "a", "b")
			if issue := recordOf(t, r.st.Pool(), r.records, child); issue.Phase == phase.Verifying || issue.Phase == phase.Done {
				t.Fatalf("child %s was already %s when d started, want work still unfinished", child, issue.Phase)
			}
			_, _ = qualifiedNeedsStep(r, child, "e", phase.Testing, 1)
			if states := r.taskStates(); states["b"] != record.TaskPassed || states["e"] != record.TaskRunning {
				t.Fatalf("child tasks when d started and e received its test: %v, want b passed (not attested) and e still running", states)
			}
		})
	}
}

func TestRegisteredChildCanNeedParentAndSiblingTasks(t *testing.T) {
	t.Run("parent and sibling", registeredChildNeedsParentAndSibling)
	t.Run("cycle", refusesQualifiedNeedsCycle)
}

func registeredChildNeedsParentAndSibling(t *testing.T) {
	r := newQualifiedNeedsRig(t, nil)
	parent := r.key
	child := releaseQualifiedNeedsChild(r, "Calibrate the instrument channel")
	sibling := releaseQualifiedNeedsChild(r, "Prepare the inventory manifest")

	giveQualifiedNeedsPlan(r, parent, qualifiedTaskBlock("d", "implementer reviewer")+
		qualifiedTaskBlock("finish", "implementer reviewer", qualifiedTaskRef(parent, "d")))
	giveQualifiedNeedsPlan(r, sibling, qualifiedTaskBlock("source", "implementer reviewer")+
		qualifiedTaskBlock("tail", "implementer reviewer", qualifiedTaskRef(sibling, "source")))

	giveQualifiedNeedsPlan(r, child, qualifiedTaskBlock("b", "implementer reviewer",
		qualifiedTaskRef(parent, "d"), qualifiedTaskRef(sibling, "source")))

	r.openGate(phase.Implementing)
	d, dStep := qualifiedNeedsStep(r, parent, "d", phase.Implementing, 1)
	source, sourceStep := qualifiedNeedsStep(r, sibling, "source", phase.Implementing, 1)
	passQualifiedNeedsTask(r, source, sourceStep)
	requireQualifiedTaskWaiting(r, child, "b")
	passQualifiedNeedsTask(r, d, dStep)

	_, bStep := qualifiedNeedsStep(r, child, "b", phase.Implementing, 1)
	for _, label := range []string{"task d of " + parent, "task source of " + sibling} {
		if !strings.Contains(bStep.text, label) {
			t.Errorf("child task b's brief does not name %q:\n%s", label, bStep.text)
		}
	}
	// The pod fake clones the same repository for each issue.
	joined := r.repo.Head(t, bStep.branch)
	for _, prerequisite := range []string{"d", "source"} {
		head := r.lasts[prerequisite]
		if head == "" || !r.ancestor(head, joined) {
			t.Fatalf("child task b's branch at %s does not contain task %s's revision %q", joined, prerequisite, head)
		}
	}
	if r.ancestor(r.lasts["source"], r.repo.Head(t, "main")) {
		t.Fatal("the sibling's source revision reached main while its task tail was still unfinished")
	}
}

func refusesQualifiedNeedsCycle(t *testing.T) {
	r := newQualifiedNeedsRig(t, nil)
	parent := r.key
	child := releaseQualifiedNeedsChild(r, "Calibrate the instrument channel")
	parentDoc := giveQualifiedNeedsPlan(r, parent, qualifiedTaskBlock("d", "implementer reviewer"))
	giveQualifiedNeedsPlan(r, child, qualifiedTaskBlock("b", "implementer reviewer", qualifiedTaskRef(parent, "d")))

	r.documentOf(parent, "plan.md", qualifiedTaskBlock("d", "implementer reviewer", qualifiedTaskRef(child, "b")))
	requireQualifiedPlanRefusal(r, parent, parentDoc, 2, "form a cycle", "task d of "+parent, "task b of "+child)
	if versions := qualifiedPlanVersions(r, parent); !slices.Equal(versions, []int{1}) {
		t.Fatalf("cyclic plan left parent plan versions %v, want only the previously selected version 1", versions)
	}
	requireNoQualifiedTaskStart(r, parent, "d")
	requireNoQualifiedTaskStart(r, child, "b")
}

func TestRegisterPlanRefusesAQualifiedNeedIntoAnotherProject(t *testing.T) {
	var planted atomic.Pointer[qualifiedNeedsVersion]
	r := newQualifiedNeedsRig(t, &planted)
	child := releaseQualifiedNeedsChild(r, "Calibrate the instrument channel")
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": "OTHER", "name": "Other project"}, http.StatusCreated, nil)
	var foreignIssue createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "OTHER", "title": "Inspect the exterior casing",
	}, http.StatusCreated, &foreignIssue)
	if foreignIssue.Key == "" {
		t.Fatal("Dispatch created no issue in the other project")
	}
	foreign := qualifiedTaskRef(foreignIssue.Key, "build")
	r.documentOf(foreignIssue.Key, "plan.md", qualifiedTaskBlock("build", "implementer reviewer"))
	childDoc := r.documentOf(child, "plan.md", qualifiedTaskBlock("b", "implementer reviewer"))
	planted.Store(qualifiedNeedsVersionOf(t, child, childDoc, 1, "b", foreign))
	requireQualifiedPlanRefusal(r, child, childDoc, 1, foreign, "project OTHER.")
	if versions := qualifiedPlanVersions(r, child); len(versions) != 0 {
		t.Fatalf("foreign need recorded child plan versions %v, want none", versions)
	}
	requireNoQualifiedTaskStart(r, child, "b")

	planted.Store(nil)
	registerQualifiedPlan(r, child, childDoc, 1)
}

func TestRegisterPlanRefusesMissingAndNonExecutableQualifiedNeeds(t *testing.T) {
	var planted atomic.Pointer[qualifiedNeedsVersion]
	r := newQualifiedNeedsRig(t, &planted)
	parent := r.key
	child := releaseQualifiedNeedsChild(r, "Prepare the inventory manifest")
	p := qualifiedTaskBlock("a", "implementer reviewer")
	parentDoc := giveQualifiedNeedsPlan(r, parent, p)
	r.documentOf(parent, "plan.md", p+fmt.Sprintf(":::plan_task{#plan-note parent=%q}\nMeasure before selecting the design.\n:::\n", qualifiedTaskRef(parent, "a")))
	registerQualifiedPlan(r, parent, parentDoc, 2)
	childDoc := giveQualifiedNeedsPlan(r, child, qualifiedTaskBlock("b", "implementer reviewer"))

	element := qualifiedTaskRef(parent, "plan-note")
	r.documentOf(child, "plan.md", qualifiedTaskBlock("b", "implementer reviewer", element))
	requireQualifiedPlanRefusal(r, child, childDoc, 2, element, "no task plan-note")
	requireQualifiedPlanVersions(r, child, 1)
	requireNoQualifiedTaskStart(r, child, "b")

	// Dispatch checks target existence on write. Supply a version with a
	// missing target at the read boundary to drive Legion's own refusal.
	missing := qualifiedTaskRef(parent, "missing")
	planted.Store(qualifiedNeedsVersionOf(t, child, childDoc, 2, "b", missing))
	requireQualifiedPlanRefusal(r, child, childDoc, 2, missing, "no task missing")
	requireQualifiedPlanVersions(r, child, 1)
	requireNoQualifiedTaskStart(r, child, "b")
}

func TestConcurrentSelectionCannotLeaveAQualifiedNeedWithoutItsTask(t *testing.T) {
	r := newQualifiedNeedsRig(t, nil)
	parent := r.key
	child := releaseQualifiedNeedsChild(r, "Prepare the inventory manifest")
	keep := qualifiedTaskBlock("keep", "implementer reviewer")
	parentDoc := giveQualifiedNeedsPlan(r, parent, qualifiedTaskBlock("a", "implementer reviewer")+keep)
	need := qualifiedTaskRef(parent, "a")
	childDoc := r.documentOf(child, "plan.md", qualifiedTaskBlock("b", "implementer reviewer", need))
	r.documentOf(parent, "plan.md", keep)

	type answer struct {
		status int
		body   string
	}
	// Release two real register_plan requests at once: either may win, but
	// together they cannot select a plan that depends on absent work.
	start := make(chan struct{})
	register := func(grant, issue, document string, version int) <-chan answer {
		out := make(chan answer, 1)
		go func() {
			var reply answer
			defer func() { out <- reply }()
			<-start
			status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register",
				api.PlanRegisterRequest{GrantID: grant, Issue: issue, ArtifactID: document, Version: version}, false)
			reply = answer{status, string(body)}
		}()
		return out
	}
	architect := r.worker(claim.RoleArchitect)
	parentGrant, childGrant := architect.grant(), architect.grant()
	parentResult := register(parentGrant, parent, parentDoc, 2)
	childResult := register(childGrant, child, childDoc, 1)
	close(start)
	p, q := <-parentResult, <-childResult
	switch {
	case p.status == http.StatusOK:
		assertQualifiedPlanRefusal(t, q.status, q.body, need, "no task a")
		requireQualifiedPlanVersions(r, parent, 1, 2)
		requireQualifiedPlanVersions(r, child)
	case q.status == http.StatusOK:
		assertQualifiedPlanRefusal(t, p.status, p.body, "task a of "+parent, "task b of "+child)
		requireQualifiedPlanVersions(r, parent, 1)
		requireQualifiedPlanVersions(r, child, 1)
	default:
		t.Fatalf("one registration must succeed: parent = %d %s, child = %d %s", p.status, p.body, q.status, q.body)
	}
	requireNoQualifiedTaskStart(r, parent, "a")
	requireNoQualifiedTaskStart(r, child, "b")
}

func qualifiedNeedsVersionOf(t *testing.T, issue, document string, version int, task, need string) *qualifiedNeedsVersion {
	t.Helper()
	const steps = "implementer reviewer"
	markdown := qualifiedTaskBlock(task, steps, need)
	encoded, err := json.Marshal(map[string]any{
		"markdown": markdown, "number": version,
		"blocks": []map[string]any{{
			"id": task, "block_id": issue + "/plan-md#" + task + "@1", "type": "plan_task", "from": 0, "to": len(markdown),
			"attributes": []map[string]string{
				{"name": "steps", "value": steps},
				{"name": "needs", "value": need},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &qualifiedNeedsVersion{path: fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", document, version), body: encoded}
}

type qualifiedNeedsVersion struct {
	path string
	body []byte
}

func newQualifiedNeedsRig(t *testing.T, planted *atomic.Pointer[qualifiedNeedsVersion]) *tasksRig {
	t.Helper()
	natsURL := workflowNATS(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: []string{
		"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1",
	}})
	proof := newLiveProofWith(t, natsURL, false, true)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	if planted != nil {
		upstream, err := url.Parse(board.base)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(upstream)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			version := planted.Load()
			if version != nil && req.Method == http.MethodGet && req.URL.Path == version.path && req.URL.Query().Get("blocks") == "true" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(version.body)
				return
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		r.cfg.DispatchURL = server.URL
		board.acceptProofsAt(server.URL)
	}
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return r
}

func qualifiedTaskRef(issue, task string) string {
	return "dispatch://" + issue + "/artifact/plan-md#b-" + task
}

func qualifiedTaskBlock(task, steps string, needs ...string) string {
	attr := ""
	if len(needs) > 0 {
		attr = fmt.Sprintf(" needs=%q", strings.Join(needs, " "))
	}
	return fmt.Sprintf(":::plan_task{#%s steps=%q%s}\nWrite %s.txt.\n:::\n\n", task, steps, attr, task)
}

func releaseQualifiedNeedsChild(r *tasksRig, title string) string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": title, "parent": r.key,
	}, http.StatusCreated, &child)
	if child.Key == "" {
		r.t.Fatal("Dispatch created no child")
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child.Key},
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("release %s into %s's tree = %d %s, want 200", child.Key, r.key, status, body)
	}
	testwait.Eventually(r.t, "the child to be recorded under the still-closed gate", func() bool {
		return r.d.state().Issues[child.Key].Phase == phase.Admitted
	})
	r.issues = append(r.issues, walkIssue{key: child.Key, title: title})
	return child.Key
}

func giveQualifiedNeedsPlan(r *tasksRig, issue, text string) string {
	r.t.Helper()
	artifact := r.documentOf(issue, "plan.md", text)
	registerQualifiedPlan(r, issue, artifact, 1)
	return artifact
}

func registerQualifiedPlan(r *tasksRig, issue, artifact string, version int) {
	r.t.Helper()
	if status, body := r.registerPlanOf(issue, artifact, version); status != http.StatusOK {
		r.t.Fatalf("register %s's plan version %d = %d %s, want 200", issue, version, status, body)
	}
}

func requireQualifiedPlanRefusal(r *tasksRig, issue, artifact string, version int, texts ...string) {
	r.t.Helper()
	status, body := r.registerPlanOf(issue, artifact, version)
	assertQualifiedPlanRefusal(r.t, status, body, texts...)
}

func assertQualifiedPlanRefusal(t *testing.T, status int, body string, texts ...string) {
	t.Helper()
	var refusal api.PlanRefusal
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "PLAN_REFUSED" ||
		!slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool {
			for _, text := range texts {
				if !strings.Contains(reason.Reason, text) {
					return false
				}
			}
			return true
		}) {
		t.Errorf("register_plan = %d %s, want PLAN_REFUSED naming %q", status, body, texts)
	}
}

func requireQualifiedPlanVersions(r *tasksRig, issue string, want ...int) {
	r.t.Helper()
	if got := qualifiedPlanVersions(r, issue); !slices.Equal(got, want) {
		r.t.Fatalf("%s has plan versions %v, want %v", issue, got, want)
	}
}

func qualifiedPlanVersions(r *tasksRig, issue string) []int {
	r.t.Helper()
	var versions []int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select coalesce(array_agg(version order by version), '{}')
		from issue_plans where issue = $1`, issue).Scan(&versions); err != nil {
		r.t.Fatal(err)
	}
	return versions
}

func qualifiedNeedsStep(r *tasksRig, issue, task string, at phase.Phase, place int) (*stepClaimant, taskStep) {
	r.t.Helper()
	r.on(issue)
	worker, step := r.stepWhere(issue+"'s "+task+" "+string(at)+" step", func(step taskStep) bool {
		// The rig's prompt queue spans issues. The same task id and step
		// can be ready in both issues at once.
		owner, ok := claim.BranchIssue(step.branch)
		return ok && owner == issue && step.task == task && step.phase == string(at) && step.place == place
	})
	if worker.issue != issue {
		r.t.Fatalf("task %s was given to a worker of %s, want %s", task, worker.issue, issue)
	}
	return worker, step
}

func passQualifiedNeedsTask(r *tasksRig, implementer *stepClaimant, step taskStep) {
	r.t.Helper()
	r.on(implementer.issue)
	r.implement(implementer, step)
	reviewer, review := qualifiedNeedsStep(r, implementer.issue, step.task, phase.Reviewing, 2)
	r.review(reviewer, review)
	testwait.Eventually(r.t, "task "+step.task+" to pass its own steps", func() bool {
		return r.taskStates()[step.task].StepsPassed()
	})
}

func requireQualifiedTaskWaiting(r *tasksRig, issue, task string) {
	r.t.Helper()
	r.on(issue)
	if state := r.taskStates()[task]; state != record.TaskWaiting {
		r.t.Fatalf("task %s of %s stands %q with a need still unfinished, want waiting", task, issue, state)
	}
	requireNoQualifiedTaskStart(r, issue, task)
}

func requireNoQualifiedTaskStart(r *tasksRig, issue, task string) {
	r.t.Helper()
	var started bool
	if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from step_starts where issue = $1 and task = $2)`,
		issue, task).Scan(&started); err != nil {
		r.t.Fatal(err)
	}
	if started {
		r.t.Fatalf("task %s of %s has a recorded start, want none", task, issue)
	}
}
