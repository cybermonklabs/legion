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
	// Dispatch refuses the write itself. Supply the bad version at the read boundary to test the daemon's own refusal.
	markdown := qualifiedTaskBlock("b", "implementer reviewer", foreign)
	encoded, err := json.Marshal(map[string]any{
		"markdown": markdown, "number": 1,
		"blocks": []map[string]any{{
			"id": "b", "block_id": child + "/plan-md#b@1", "type": "plan_task", "from": 0, "to": len(markdown),
			"attributes": []map[string]string{
				{"name": "steps", "value": "implementer reviewer"},
				{"name": "needs", "value": foreign},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	planted.Store(&qualifiedNeedsVersion{path: "/api/v1/artifacts/" + childDoc + "/versions/1", body: encoded})
	requireQualifiedPlanRefusal(r, child, childDoc, 1, foreign, "project OTHER.")
	if versions := qualifiedPlanVersions(r, child); len(versions) != 0 {
		t.Fatalf("foreign need recorded child plan versions %v, want none", versions)
	}
	requireNoQualifiedTaskStart(r, child, "b")

	planted.Store(nil)
	registerQualifiedPlan(r, child, childDoc, 1)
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
		r.t.Errorf("register %s's plan version %d = %d %s, want PLAN_REFUSED naming %q", issue, version, status, body, texts)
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
	worker, step := r.stepWhere(task+"'s "+string(at)+" step", func(step taskStep) bool {
		return step.task == task && step.phase == string(at) && step.place == place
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
