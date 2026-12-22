package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestRegisterPlanKeepsWaitingTaskWithWork(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	p := tasksPlan{
		order:   []string{"a", "b", "c", "d"},
		needs:   map[string][]string{"c": {"a"}, "d": {"a", "b", "c"}},
		attests: map[string][]string{"d": {"a", "c"}},
		steps:   map[string]string{"a": "implementer", "b": "implementer reviewer", "c": "implementer", "d": "tester"},
	}
	artifact := r.document("plan.md", r.planText(p))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register first plan: %d %s", status, body)
	}
	give := func(wantVersion int) (int, string) {
		t.Helper()
		var written struct {
			Artifact struct{ ID string }  `json:"artifact"`
			Version  struct{ Number int } `json:"version"`
		}
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]string{
			"name": "plan.md", "content": r.planText(p),
		}, http.StatusCreated, &written)
		if written.Artifact.ID != artifact || written.Version.Number != wantVersion {
			t.Fatalf("upload plan version %d: got %+v for artifact %s", wantVersion, written, artifact)
		}
		return r.registerPlan(artifact, wantVersion)
	}

	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	start := starts["b"]
	step, _ := taskStepOf(start.prompt)
	r.workStep(start.agent, step)
	if reviewer, next := r.nextStep("b's reviewer"); next.task != "b" || next.phase != string(phase.Reviewing) {
		t.Fatalf("next step = %+v, want review of b", next)
	} else {
		status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
			"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "b",
		}, false)
		if status != http.StatusOK {
			t.Fatalf("stop b: %d %s", status, body)
		}
		reviewer.endTurn()
	}

	// The next version restarts b, but b must wait because a has not passed.
	p.needs["b"] = []string{"a"}
	if status, body := give(2); status != http.StatusOK {
		t.Fatalf("give b an unfinished prerequisite: %d %s", status, body)
	}
	generation := r.d.state().Issues[r.key].Generation
	before := r.storedPlan(r.key, generation)
	b, _ := before.TaskOf("b")
	c, _ := before.TaskOf("c")
	if before == nil || before.Version.Version != 2 || b.State != record.TaskWaiting || b.Branch == "" || c.State != record.TaskWaiting || c.Branch != "" {
		t.Fatalf("want version 2 with b waiting with a branch and c waiting without one; got b=%+v c=%+v", b, c)
	}
	pulls := r.repo.PullRequests()
	number := r.openPullOf(b.Branch)
	head := r.repo.Head(t, b.Branch)
	if number == 0 || head == "" || head != r.lasts["b"] {
		t.Fatalf("b has branch %s at %q and open pull request %d; want pushed work and an open pull request", b.Branch, head, number)
	}

	p.order = []string{"a", "c", "d"}
	p.needs["d"] = []string{"a", "c"}
	status, body := give(3)
	var refusal api.PlanRefusal
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "PLAN_REFUSED" {
		t.Fatalf("remove waiting b with work: got %d %s, want 409 PLAN_REFUSED", status, body)
	}
	if !slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool {
		return reason.Task == "b" && strings.Contains(reason.Reason, b.Branch) && strings.Contains(reason.Reason, fmt.Sprintf("pull request #%d", number))
	}) {
		t.Fatalf("refusal does not identify b's branch %s and pull request #%d: %s", b.Branch, number, body)
	}
	if got := r.storedPlan(r.key, generation); !reflect.DeepEqual(got, before) {
		t.Fatalf("refusal changed the selected plan or its task and step rows: got %+v, want %+v", got, before)
	}
	if !slices.Equal(r.repo.PullRequests(), pulls) || r.repo.Head(t, b.Branch) != head {
		t.Fatal("refusal changed b's branch or pull request")
	}

	p.order = []string{"a", "b", "d"}
	p.needs["d"] = []string{"a", "b"}
	p.attests["d"] = []string{"a"}
	if status, body := give(4); status != http.StatusOK {
		t.Fatalf("remove never-started c: %d %s", status, body)
	}
	after := r.storedPlan(r.key, generation)
	if kept, ok := after.TaskOf("b"); !ok || kept.Branch != b.Branch || r.openPullOf(b.Branch) != number {
		t.Fatalf("the accepted version did not retain b's branch and pull request: %+v", kept)
	}
	if _, present := after.TaskOf("c"); after.Version.Version != 4 || present {
		t.Fatalf("accepted version = %+v, want version 4 with no c", after)
	}
}
