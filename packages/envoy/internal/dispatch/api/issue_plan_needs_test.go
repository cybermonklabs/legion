package api

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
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

// readPlanNeedsBody reads target as login as readPlanNeeds does, and answers the body as served
// beside its decoding, so a check can find an issue key in any member of it.
func readPlanNeedsBody(t *testing.T, tour *routeTour, target, login string) (servedIssuePlanNeeds, string) {
	t.Helper()
	response := wantStatus(t, "GET "+target+" as "+login,
		dispatchRequest(t, tour.handler, http.MethodGet, target, nil, login), http.StatusOK)
	return decodeBody[servedIssuePlanNeeds](t, response), response.Body.String()
}

// namesIssue reports whether body names the issue key anywhere, alone or in a reference: the key
// with no letter or digit before it and no digit after it, so TOUR3-1 is not found in TOUR3-10.
func namesIssue(body, key string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9])` + regexp.QuoteMeta(key) + `([^0-9]|$)`).MatchString(body)
}

//nolint:paralleltest // The fixture installs and removes a process-wide document writer schema.
func TestV1IssueReadsOmitQualifiedPlanNeeds(t *testing.T) {
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	waiter, target, _ := storedQualifiedNeed(t, tour)
	parent := tour.issue(t)
	wantStatus(t, "attach the waiter to its parent", waiter.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)

	cut := databaseCut(t, tour.database)
	for _, tc := range []struct {
		name, key, member string
		child             bool
	}{
		{name: "outgoing", key: waiter.issue.Key, member: "plan_needs"},
		{name: "incoming", key: target.issue.Key, member: "plan_needed_by"},
		{name: "child", key: parent.Key, member: "plan_needs", child: true},
	} {
		for _, historical := range []bool{false, true} {
			path := "/api/v1/issues/" + tc.key
			name := tc.name + "/present"
			if historical {
				path = withAsOf(t, path, cut)
				name = tc.name + "/historical"
			}
			t.Run(name, func(t *testing.T) {
				response := wantStatus(t, "GET "+path,
					dispatchRequest(t, tour.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
				if historical && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
					t.Fatalf("GET %s: read did not answer at %s", path, cut)
				}
				row := decodeBody[map[string]any](t, response)
				if row["key"] != tc.key {
					t.Fatalf("GET %s: issue = %v, want %s", path, row["key"], tc.key)
				}
				pointer := "/" + tc.member
				if tc.child {
					children, ok := row["children"].([]any)
					if !ok || len(children) != 1 {
						t.Fatalf("GET %s: children = %+v, want sole child %s", path, row["children"], waiter.issue.Key)
					}
					row, ok = children[0].(map[string]any)
					if !ok || row["key"] != waiter.issue.Key {
						t.Fatalf("GET %s: child = %+v, want %s", path, row, waiter.issue.Key)
					}
					pointer = "/children/0" + pointer
				}
				if _, present := row[tc.member]; present {
					t.Errorf("GET %s includes qualified plan member %s", path, pointer)
				}
				absent := absentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
				if namedAbsent(absent, pointer) {
					t.Errorf("GET %s declares qualified plan member %s historically absent: %v", path, pointer, absent)
				}
			})
		}
	}
}

// Version 2 reads stored qualified plan needs after qualified-reference creation is disabled.
// Each projection shows the entire edge to a reader who can see both issues.
//
//nolint:paralleltest // The fixture installs and removes a process-wide document writer schema.
func TestIssueReadsNameStoredQualifiedPlanNeeds(t *testing.T) {
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	waiter, target, need := storedQualifiedNeed(t, tour)
	neededBy := servedPlanNeed{Issue: waiter.issue.Key, Task: need.Task, Reference: need.Reference}
	parent := tour.issue(t)
	wantStatus(t, "attach the waiter to a parent", waiter.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)

	t.Run("include=plan_needs on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+waiter.issue.Key+"?exclude=artifacts&include=plan_needs", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+waiter.issue.Key+"?include=plan_needs plan_needs", read.PlanNeeds, need)
	})
	t.Run("include=blocks on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.issue.Key+"?exclude=artifacts&include=blocks", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+target.issue.Key+"?include=blocks plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("include=children on the parent lists its child's plan need", func(t *testing.T) {
		path := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		read := readPlanNeeds(t, tour, path, "alice")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.issue.Key || !slices.Equal(read.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET %s children = %+v, want %s with plan_needs [%+v]", path, read.Children, waiter.issue.Key, need)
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
		path := "/api/v2/issues/" + waiter.issue.Key + "?exclude=artifacts&include=plan_needs"
		wantPlanNeeds(t, "GET "+path+" plan_needs as alice, who sees "+target.issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeeds, need)
		wantPlanNeeds(t, "GET "+path+" plan_needs as bob, who cannot see "+target.issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeeds)
	})
	t.Run("a caller who cannot see the waiter is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.issue.Key, Task: need.Task, Reference: need.Reference}
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiter.issue.Key))
		path := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocks"
		wantPlanNeeds(t, "GET "+path+" plan_needed_by as alice, who sees "+waiter.issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeededBy, neededBy)
		wantPlanNeeds(t, "GET "+path+" plan_needed_by as bob, who cannot see "+waiter.issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeededBy)
		evidence := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocker_evidence"
		if seen := planNeedDependents(readPlanNeeds(t, tour, evidence, "alice")); len(seen) != 1 || seen[0].Key != waiter.issue.Key {
			t.Fatalf("GET %s as alice, who sees %s: plan-need dependents %+v, want %s", evidence, waiter.issue.Key, seen, waiter.issue.Key)
		}
		if hidden := planNeedDependents(readPlanNeeds(t, tour, evidence, "bob")); len(hidden) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: plan-need dependents %+v, want none", evidence, waiter.issue.Key, hidden)
		}
	})
	// The reads below withhold a stored plan need whose far-end issue the caller cannot see as a
	// whole: no item, so no key, no reference and no count holds it, and no member of the answer
	// names that issue. A caller who sees both issues gets every edge in full.
	t.Run("hidden viewer gets no plan need (waiter side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := target.issue.Key
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden))
		v1 := "/api/v1/issues/" + waiter.issue.Key
		if read, body := readPlanNeedsBody(t, tour, v1, "bob"); read.PlanNeeds != nil || namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it or includes plan_needs: %s", v1, hidden, body)
		}
		v2 := "/api/v2/issues/" + waiter.issue.Key + "?exclude=artifacts&include=plan_needs"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		wantPlanNeeds(t, "GET "+v2+" plan_needs as bob, who cannot see "+hidden, read.PlanNeeds)
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("hidden viewer gets no plan_needed_by (target side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := waiter.issue.Key
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden))
		v1 := "/api/v1/issues/" + target.issue.Key
		if read, body := readPlanNeedsBody(t, tour, v1, "bob"); read.PlanNeededBy != nil || namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it or includes plan_needed_by: %s", v1, hidden, body)
		}
		v2 := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocks"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		wantPlanNeeds(t, "GET "+v2+" plan_needed_by as bob, who cannot see "+hidden, read.PlanNeededBy)
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("hidden viewer gets no child plan need (parent side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		parent := tour.issue(t)
		wantStatus(t, "attach the waiter to a parent", waiter.call(t, http.MethodPatch, "", tourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
		hidden := target.issue.Key
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden))
		v1 := "/api/v1/issues/" + parent.Key
		viaV1 := readPlanNeeds(t, tour, v1, "bob")
		if len(viaV1.Children) != 1 || viaV1.Children[0].Key != waiter.issue.Key || len(viaV1.Children[0].PlanNeeds) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: children = %+v, want %s with no plan_needs", v1, hidden, viaV1.Children, waiter.issue.Key)
		}
		v2 := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.issue.Key || len(read.Children[0].PlanNeeds) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: children = %+v, want %s with no plan_needs", v2, hidden, read.Children, waiter.issue.Key)
		}
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("seeing viewer gets the full edge", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.issue.Key, Task: need.Task, Reference: need.Reference}
		parent := tour.issue(t)
		wantStatus(t, "attach the waiter to a parent", waiter.call(t, http.MethodPatch, "", tourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(target.issue.Key))
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiter.issue.Key))
		v2 := "/api/v2/issues/" + waiter.issue.Key + "?exclude=artifacts&include=plan_needs"
		read, body := readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needs as alice, who sees "+target.issue.Key, read.PlanNeeds, need)
		if !namesIssue(body, target.issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, target.issue.Key, body)
		}
		v2 = "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocks"
		read, body = readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needed_by as alice, who sees "+waiter.issue.Key, read.PlanNeededBy, neededBy)
		if !namesIssue(body, waiter.issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, waiter.issue.Key, body)
		}
		path := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		parentRead, parentBody := readPlanNeedsBody(t, tour, path, "alice")
		if len(parentRead.Children) != 1 || parentRead.Children[0].Key != waiter.issue.Key ||
			!slices.Equal(parentRead.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET %s as alice, who sees %s: children = %+v, want %s with plan_needs [%+v]",
				path, target.issue.Key, parentRead.Children, waiter.issue.Key, need)
		}
		if !namesIssue(parentBody, target.issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", path, target.issue.Key, parentBody)
		}
	})
	t.Run("blocker_evidence hidden viewer gets no plan-need dependent", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := waiter.issue.Key
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden))
		path := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocker_evidence"
		read, body := readPlanNeedsBody(t, tour, path, "bob")
		if read.BlockerEvidence == nil || len(read.BlockerEvidence.Dependents) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: blocker_evidence = %+v, want no dependent", path, hidden, read.BlockerEvidence)
		}
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", path, hidden, body)
		}
	})
	t.Run("blocker_evidence seeing viewer gets it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiter.issue.Key))
		path := "/api/v2/issues/" + target.issue.Key + "?exclude=artifacts&include=blocker_evidence"
		read, body := readPlanNeedsBody(t, tour, path, "alice")
		if read.BlockerEvidence == nil || len(read.BlockerEvidence.Dependents) != 1 {
			t.Fatalf("GET %s as alice, who sees %s: blocker_evidence = %+v, want one dependent", path, waiter.issue.Key, read.BlockerEvidence)
		}
		if got := read.BlockerEvidence.Dependents[0]; got.Key != waiter.issue.Key || got.Via != "plan_needs" || got.Task != need.Task ||
			got.Reference != need.Reference || got.LinkedAt == "" {
			t.Fatalf("GET %s as alice: dependent %+v, want %s via plan_needs, task %s, reference %s, with linked_at",
				path, got, waiter.issue.Key, need.Task, need.Reference)
		}
		if !namesIssue(body, waiter.issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", path, waiter.issue.Key, body)
		}
	})
}
