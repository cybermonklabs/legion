package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// servedPlanNeed is one item of plan_needs, plan_needed_by or a child's plan_needs as an issue
// read answers it.
type servedPlanNeed struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

type servedBlockerDependent struct {
	Key       string `json:"key"`
	LinkedAt  string `json:"linked_at"`
	Via       string `json:"via"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

type servedIssuePlanNeeds struct {
	PlanNeeds    *[]servedPlanNeed `json:"plan_needs"`
	PlanNeededBy *[]servedPlanNeed `json:"plan_needed_by"`
	Children     []struct {
		Key       string           `json:"key"`
		PlanNeeds []servedPlanNeed `json:"plan_needs"`
	} `json:"children"`
	BlockerEvidence *struct {
		Dependents []servedBlockerDependent `json:"dependents"`
	} `json:"blocker_evidence"`
}

// storedQualifiedNeed makes a target and a waiter whose selected task-form plan holds a qualified
// need: its task work needs the target's task work. It selects that plan while qualified-reference
// creation is on, then turns creation off, as a build serving the fallback has it, so every read
// after it reads a need this build could not have created.
func storedQualifiedNeed(t *testing.T, tour *routeTour) (waiter, target dependencyPlanIssue, need servedPlanNeed) {
	t.Helper()
	target = newDependencyPlanIssue(t, tour, "work")
	waiter = newDependencyPlanIssue(t, tour, "work")
	restore := pmdoc.CreateStagedForTest()
	t.Cleanup(restore)
	wantStatus(t, "select the waiter's plan holding the qualified need", tour.serve(waiter.selection(t, uuid.NewString(), 2,
		graphTask("work", target.need("work")))), http.StatusOK)
	restore()
	plan, err := workflowstore.NewestPlan(t.Context(), tour.database.Pool, waiter.issue.Key)
	if err != nil || plan == nil {
		t.Fatalf("read the selected plan of %s: %+v, %v", waiter.issue.Key, plan, err)
	}
	for _, task := range plan.Tasks {
		for _, held := range task.QualifiedNeeds {
			if held.Issue == target.issue.Key {
				return waiter, target, servedPlanNeed{Issue: target.issue.Key, Task: task.TaskKey(), Reference: held.Reference}
			}
		}
	}
	t.Fatalf("the selected plan of %s holds no qualified need into %s: %+v", waiter.issue.Key, target.issue.Key, plan.Tasks)
	return waiter, target, servedPlanNeed{}
}

func readPlanNeeds(t *testing.T, tour *routeTour, target, login string) servedIssuePlanNeeds {
	t.Helper()
	return decodeBody[servedIssuePlanNeeds](t, wantStatus(t, "GET "+target+" as "+login,
		dispatchRequest(t, tour.handler, http.MethodGet, target, nil, login), http.StatusOK))
}

func wantPlanNeeds(t *testing.T, what string, got *[]servedPlanNeed, want ...servedPlanNeed) {
	t.Helper()
	if want == nil {
		want = []servedPlanNeed{}
	}
	if got == nil || !slices.Equal(*got, want) {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func planNeedDependents(evidence servedIssuePlanNeeds) []servedBlockerDependent {
	if evidence.BlockerEvidence == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(evidence.BlockerEvidence.Dependents), func(dependent servedBlockerDependent) bool {
		return dependent.Via != "plan_needs"
	})
}

// A build that serves while qualified-reference creation is off still reads every stored qualified
// plan need: each issue read that names issue links names the need beside them, on the waiter and on
// the target, and hides it from a caller who cannot see the issue at its far end, as it hides that
// issue.
//
//nolint:paralleltest // The fixture installs and removes a process-wide document writer schema.
func TestIssueReadsNameStoredQualifiedPlanNeeds(t *testing.T) {
	tour := newRouteTour(t)
	waiter, target, need := storedQualifiedNeed(t, tour)
	neededBy := servedPlanNeed{Issue: waiter.issue.Key, Task: need.Task, Reference: need.Reference}
	parent := tour.issue(t)
	wantStatus(t, "attach the waiter to a parent", waiter.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)

	t.Run("issue GET on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+waiter.issue.Key, "alice")
		wantPlanNeeds(t, "GET /api/v1/issues/"+waiter.issue.Key+" plan_needs", read.PlanNeeds, need)
	})
	t.Run("include=plan_needs on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+waiter.issue.Key+"?exclude=artifacts&include=plan_needs", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+waiter.issue.Key+"?include=plan_needs plan_needs", read.PlanNeeds, need)
	})
	t.Run("issue GET on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+target.issue.Key, "alice")
		wantPlanNeeds(t, "GET /api/v1/issues/"+target.issue.Key+" plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("include=blocks on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.issue.Key+"?exclude=artifacts&include=blocks", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+target.issue.Key+"?include=blocks plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("issue GET on the parent lists its child's plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+parent.Key, "alice")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.issue.Key || !slices.Equal(read.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET /api/v1/issues/%s children = %+v, want %s with plan_needs [%+v]", parent.Key, read.Children, waiter.issue.Key, need)
		}
	})
	t.Run("blocker_evidence dependents on the target names the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.issue.Key+"?exclude=artifacts&include=blocker_evidence", "alice")
		dependents := planNeedDependents(read)
		if len(dependents) != 1 || dependents[0].Key != waiter.issue.Key || dependents[0].Task != need.Task ||
			dependents[0].Reference != need.Reference || dependents[0].LinkedAt == "" {
			t.Fatalf("blocker_evidence of %s = %+v, want one dependent %s via plan_needs, task %s, reference %s, with linked_at",
				target.issue.Key, read.BlockerEvidence, waiter.issue.Key, need.Task, need.Reference)
		}
	})
	t.Run("a caller who cannot see the target is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(target.issue.Key))
		for _, path := range []string{"/api/v1/issues/" + waiter.issue.Key, "/api/v2/issues/" + waiter.issue.Key + "?exclude=artifacts&include=plan_needs"} {
			wantPlanNeeds(t, "GET "+path+" plan_needs as alice, who sees "+target.issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeeds, need)
			wantPlanNeeds(t, "GET "+path+" plan_needs as bob, who cannot see "+target.issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeeds)
		}
	})
	t.Run("a caller who cannot see the waiter is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.issue.Key, Task: need.Task, Reference: need.Reference}
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiter.issue.Key))
		for _, path := range []string{"/api/v1/issues/" + target.issue.Key, "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocks"} {
			wantPlanNeeds(t, "GET "+path+" plan_needed_by as alice, who sees "+waiter.issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeededBy, neededBy)
			wantPlanNeeds(t, "GET "+path+" plan_needed_by as bob, who cannot see "+waiter.issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeededBy)
		}
		evidence := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocker_evidence"
		if seen := planNeedDependents(readPlanNeeds(t, tour, evidence, "alice")); len(seen) != 1 || seen[0].Key != waiter.issue.Key {
			t.Fatalf("GET %s as alice, who sees %s: plan-need dependents %+v, want %s", evidence, waiter.issue.Key, seen, waiter.issue.Key)
		}
		if hidden := planNeedDependents(readPlanNeeds(t, tour, evidence, "bob")); len(hidden) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: plan-need dependents %+v, want none", evidence, waiter.issue.Key, hidden)
		}
	})
}
