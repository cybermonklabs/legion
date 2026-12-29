package api

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// graphViewPlanNeed is one item of a child's plan_needs as the wire carries it.
type graphViewPlanNeed struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

// graphViewWriter installs the document writer schema of version until the returned restore runs.
func graphViewWriter(t *testing.T, version int) func() {
	t.Helper()
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, version))
	if err != nil {
		t.Fatal(err)
	}
	return restore
}

// graphViewPlanTuples reads every page of the root's Plan view as login and answers its tuples.
func graphViewPlanTuples(t *testing.T, handler http.Handler, root, login string) []displaymodel.IssueTreeTuple {
	t.Helper()
	q := url.Values{"view": {"plan"}}
	var tuples []displaymodel.IssueTreeTuple
	for page := 0; ; page++ {
		if page >= 5 {
			t.Fatal("the Plan view's cursor did not end")
		}
		read := decodeBody[struct {
			Tuples []displaymodel.IssueTreeTuple `json:"tuples"`
			Cursor *string                       `json:"cursor"`
		}](t, wantStatus(t, "read the Plan view", dispatchRequest(t, handler, http.MethodGet,
			"/api/v2/issues/"+root+"/tree?"+q.Encode(), nil, login), http.StatusOK))
		tuples = append(tuples, read.Tuples...)
		if read.Cursor == nil {
			return tuples
		}
		q.Set("cursor", *read.Cursor)
	}
}

// graphViewChildPlanNeeds reads the root's child issues as login and answers the plan_needs of child.
func graphViewChildPlanNeeds(t *testing.T, handler http.Handler, root, child, login string) []graphViewPlanNeed {
	t.Helper()
	read := decodeBody[struct {
		Nodes []struct {
			Child *struct {
				Key       string              `json:"key"`
				PlanNeeds []graphViewPlanNeed `json:"plan_needs"`
			} `json:"child"`
		} `json:"nodes"`
	}](t, wantStatus(t, "read the child issues", dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+root+"/tree?kind=issue", nil, login), http.StatusOK))
	for _, node := range read.Nodes {
		if node.Child != nil && node.Child.Key == child {
			return node.Child.PlanNeeds
		}
	}
	t.Fatalf("the child issues of %s hold no %s: %+v", root, child, read.Nodes)
	return nil
}

// graphViewPlanNeedTo is true of a Plan view plan_needs tuple to the issue key.
func graphViewPlanNeedTo(key string) func(displaymodel.IssueTreeTuple) bool {
	return func(tuple displaymodel.IssueTreeTuple) bool {
		return tuple.Kind == "plan_needs" && tuple.To.Kind == "issue" && tuple.To.ID == key
	}
}

// graphMapArrow is one arrow of the map as the wire carries it.
type graphMapArrow struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Links int    `json:"links"`
	Kind  string `json:"kind"`
}

// graphMapOutside is one outside issue of the map as the wire carries it.
type graphMapOutside struct {
	Key          string   `json:"key"`
	Title        string   `json:"title"`
	WaitedOnBy   []string `json:"waited_on_by"`
	PlanNeededBy []string `json:"plan_needed_by"`
}

// graphViewMap reads the root's map as login and answers its arrows, its outside issues and the
// body as sent.
func graphViewMap(t *testing.T, handler http.Handler, root, login string) ([]graphMapArrow, []graphMapOutside, string) {
	t.Helper()
	response := wantStatus(t, "read the map", dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+root+"/map", nil, login), http.StatusOK)
	answer := decodeBody[struct {
		Arrows  []graphMapArrow   `json:"arrows"`
		Outside []graphMapOutside `json:"outside"`
	}](t, response)
	return answer.Arrows, answer.Outside, response.Body.String()
}

// TestIssueGraphViewsCarryStoredPlanNeeds stores a qualified plan need with the writer that
// creates it (schema 26), then reads the tree and the map with the writer that cannot (schema
// 25): each view still answers the stored need as a wait of its own kind.
//
//nolint:paralleltest // Each phase installs a process-wide document writer schema.
func TestIssueGraphViewsCarryStoredPlanNeeds(t *testing.T) {
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	root := tour.issue(t)
	target := newDependencyPlanIssue(t, tour, "work")
	waiter := newDependencyPlanIssue(t, tour, "work")
	hidden := newDependencyPlanIssue(t, tour, "work")
	// mid and buried join the tree after the subtests that read it as it first stands: mid under
	// target, buried, which only the private project's owner sees, under mid, so buried's card is
	// mid's.
	mid := newDependencyPlanIssue(t, tour, "work")
	buried := newDependencyPlanIssue(t, tour, "work")
	for _, child := range []dependencyPlanIssue{target, waiter} {
		wantStatus(t, "place the issue under the root", tour.serve(child.requestFor(t, http.MethodPatch, "",
			tourPerson("alice"), map[string]any{"parent": root.Key})), http.StatusOK)
	}
	restore := graphViewWriter(t, 26)
	wantStatus(t, "select a task that needs a task of the sibling and of an issue outside the tree",
		tour.serve(waiter.selection(t, uuid.NewString(), 2, graphTask("work", target.need("work"), hidden.need("work")))), http.StatusOK)
	restore()
	t.Cleanup(graphViewWriter(t, 25))
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden.issue.Key))
	wantStatus(t, "the reader cannot open the private target", hidden.call(t, http.MethodGet, "", tourPerson("bob"), nil), http.StatusNotFound)

	plan, err := workflowstore.NewestPlan(t.Context(), tour.database.Pool, waiter.issue.Key)
	if err != nil || plan == nil {
		t.Fatalf("selected plan of the waiter = %+v, %v", plan, err)
	}
	var task string
	for _, held := range plan.Tasks {
		if held.ID == "work" {
			task = held.TaskKey()
		}
	}
	if task == "" {
		t.Fatalf("the waiter's selected plan holds no task work: %+v", plan.Tasks)
	}
	onTarget := graphViewPlanNeed{Issue: target.issue.Key, Task: task, Reference: target.need("work")}
	onHidden := graphViewPlanNeed{Issue: hidden.issue.Key, Task: task, Reference: hidden.need("work")}
	planNeed := func(to string) displaymodel.IssueTreeTuple {
		return displaymodel.IssueTreeTuple{Kind: "plan_needs",
			From: displaymodel.IssueTreeEnd{Kind: "issue", ID: waiter.issue.Key}, To: displaymodel.IssueTreeEnd{Kind: "issue", ID: to}}
	}

	t.Run("tree plan view has the plan need", func(t *testing.T) {
		if tuples := graphViewPlanTuples(t, tour.handler, root.Key, "bob"); !slices.Contains(tuples, planNeed(target.issue.Key)) {
			t.Fatalf("Plan view tuples = %+v, want the plan_needs tuple %+v", tuples, planNeed(target.issue.Key))
		}
	})
	t.Run("tree children carry the plan need", func(t *testing.T) {
		if got, want := graphViewChildPlanNeeds(t, tour.handler, root.Key, waiter.issue.Key, "bob"), []graphViewPlanNeed{onTarget}; !reflect.DeepEqual(got, want) {
			t.Fatalf("child %s plan_needs = %+v, want %+v", waiter.issue.Key, got, want)
		}
	})
	t.Run("map has the plan need arrow", func(t *testing.T) {
		type arrow struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Links int    `json:"links"`
			Kind  string `json:"kind"`
		}
		type outside struct {
			Key          string   `json:"key"`
			WaitedOnBy   []string `json:"waited_on_by"`
			PlanNeededBy []string `json:"plan_needed_by"`
		}
		answer := decodeBody[struct {
			Arrows  []arrow   `json:"arrows"`
			Outside []outside `json:"outside"`
		}](t, wantStatus(t, "read the map", dispatchRequest(t, tour.handler, http.MethodGet,
			"/api/v2/issues/"+root.Key+"/map", nil, "alice"), http.StatusOK))
		if want := (arrow{From: target.issue.Key, To: waiter.issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(answer.Arrows, want) {
			t.Fatalf("map arrows = %+v, want %+v", answer.Arrows, want)
		}
		want := outside{Key: hidden.issue.Key, WaitedOnBy: []string{}, PlanNeededBy: []string{waiter.issue.Key}}
		if !slices.ContainsFunc(answer.Outside, func(got outside) bool { return reflect.DeepEqual(got, want) }) {
			t.Fatalf("map outside = %+v, want %+v", answer.Outside, want)
		}
	})
	t.Run("a plan need target the reader cannot see stays hidden", func(t *testing.T) {
		both := []graphViewPlanNeed{onTarget, onHidden}
		slices.SortFunc(both, func(a, b graphViewPlanNeed) int { return strings.Compare(a.Issue, b.Issue) })
		if got := graphViewChildPlanNeeds(t, tour.handler, root.Key, waiter.issue.Key, "alice"); !reflect.DeepEqual(got, both) {
			t.Fatalf("child %s plan_needs read by the private project's owner = %+v, want %+v", waiter.issue.Key, got, both)
		}
		if tuples := graphViewPlanTuples(t, tour.handler, root.Key, "alice"); !slices.Contains(tuples, planNeed(hidden.issue.Key)) {
			t.Fatalf("Plan view tuples read by the private project's owner = %+v, want %+v", tuples, planNeed(hidden.issue.Key))
		}
		if got := graphViewChildPlanNeeds(t, tour.handler, root.Key, waiter.issue.Key, "bob"); slices.Contains(got, onHidden) {
			t.Fatalf("child %s plan_needs read by another reader = %+v, which names the hidden %s", waiter.issue.Key, got, hidden.issue.Key)
		}
		if tuples := graphViewPlanTuples(t, tour.handler, root.Key, "bob"); slices.ContainsFunc(tuples, func(tuple displaymodel.IssueTreeTuple) bool {
			return tuple.To.ID == hidden.issue.Key || tuple.From.ID == hidden.issue.Key
		}) {
			t.Fatalf("Plan view tuples read by another reader = %+v, which name the hidden %s", tuples, hidden.issue.Key)
		}
	})
	t.Run("tree plan view hidden viewer gets no tuple", func(t *testing.T) {
		tuples := graphViewPlanTuples(t, tour.handler, root.Key, "bob")
		if !slices.ContainsFunc(tuples, graphViewPlanNeedTo(target.issue.Key)) {
			t.Fatalf("Plan view tuples read by another reader = %+v, want the plan_needs tuple to the seen %s", tuples, target.issue.Key)
		}
		if named := slices.IndexFunc(tuples, func(tuple displaymodel.IssueTreeTuple) bool {
			return tuple.To.ID == hidden.issue.Key || tuple.From.ID == hidden.issue.Key
		}); named >= 0 {
			t.Fatalf("Plan view tuple %+v read by another reader names the hidden %s", tuples[named], hidden.issue.Key)
		}
	})
	t.Run("tree plan view seeing viewer gets it", func(t *testing.T) {
		tuples := graphViewPlanTuples(t, tour.handler, root.Key, "alice")
		for _, key := range []string{target.issue.Key, hidden.issue.Key} {
			if !slices.ContainsFunc(tuples, graphViewPlanNeedTo(key)) {
				t.Fatalf("Plan view tuples read by the private project's owner = %+v, want the plan_needs tuple to %s", tuples, key)
			}
		}
	})
	t.Run("tree children hidden viewer gets no plan need", func(t *testing.T) {
		if got, want := graphViewChildPlanNeeds(t, tour.handler, root.Key, waiter.issue.Key, "bob"), []graphViewPlanNeed{onTarget}; !reflect.DeepEqual(got, want) {
			t.Fatalf("child %s plan_needs read by another reader = %+v, want %+v, which names no hidden %s", waiter.issue.Key, got, want, hidden.issue.Key)
		}
	})
	t.Run("tree children seeing viewer gets both", func(t *testing.T) {
		both := []graphViewPlanNeed{onTarget, onHidden}
		slices.SortFunc(both, func(a, b graphViewPlanNeed) int { return strings.Compare(a.Issue, b.Issue) })
		if got := graphViewChildPlanNeeds(t, tour.handler, root.Key, waiter.issue.Key, "alice"); !reflect.DeepEqual(got, both) {
			t.Fatalf("child %s plan_needs read by the private project's owner = %+v, want %+v", waiter.issue.Key, got, both)
		}
	})

	// The waiter's next selected plan also needs mid and buried, both under target; buried's
	// project then turns private. The task restates the hidden need, so the plan keeps it.
	restoreLinks := graphViewWriter(t, 26)
	wantStatus(t, "place buried under mid", tour.serve(buried.requestFor(t, http.MethodPatch, "",
		tourPerson("alice"), map[string]any{"parent": mid.issue.Key})), http.StatusOK)
	wantStatus(t, "place mid under target", tour.serve(mid.requestFor(t, http.MethodPatch, "",
		tourPerson("alice"), map[string]any{"parent": target.issue.Key})), http.StatusOK)
	wantStatus(t, "select a task that also needs mid and buried",
		tour.serve(waiter.selection(t, uuid.NewString(), 3, graphTask("work",
			target.need("work"), hidden.need("work"), mid.need("work"), buried.need("work")))), http.StatusOK)
	restoreLinks()
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(buried.issue.Key))
	wantStatus(t, "the reader cannot open buried", buried.call(t, http.MethodGet, "", tourPerson("bob"), nil), http.StatusNotFound)

	t.Run("map hidden viewer gets no plan-need arrow or card", func(t *testing.T) {
		arrows, outside, body := graphViewMap(t, tour.handler, root.Key, "bob")
		if want := (graphMapArrow{From: target.issue.Key, To: waiter.issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(arrows, want) {
			t.Fatalf("map arrows read by another reader = %+v, want the seen plan need's arrow %+v", arrows, want)
		}
		if want := (graphMapArrow{From: mid.issue.Key, To: waiter.issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(arrows, want) {
			t.Fatalf("map arrows read by another reader = %+v, want %+v, whose links count no need of the hidden %s", arrows, want, buried.issue.Key)
		}
		for _, arrow := range arrows {
			if arrow.From == hidden.issue.Key || arrow.To == hidden.issue.Key || arrow.From == buried.issue.Key || arrow.To == buried.issue.Key {
				t.Fatalf("map arrow %+v read by another reader names a hidden issue", arrow)
			}
		}
		for _, card := range outside {
			if card.Key == hidden.issue.Key || card.Key == buried.issue.Key || len(card.PlanNeededBy) > 0 {
				t.Fatalf("map outside issue %+v read by another reader comes from a hidden plan need", card)
			}
		}
		if strings.Contains(body, `"`+hidden.issue.Key+`"`) {
			t.Fatalf("map read by another reader names the hidden %s: %s", hidden.issue.Key, body)
		}
	})
	t.Run("map seeing viewer gets them", func(t *testing.T) {
		arrows, outside, _ := graphViewMap(t, tour.handler, root.Key, "alice")
		for _, want := range []graphMapArrow{
			{From: target.issue.Key, To: waiter.issue.Key, Links: 1, Kind: "plan_needs"},
			{From: mid.issue.Key, To: waiter.issue.Key, Links: 2, Kind: "plan_needs"},
		} {
			if !slices.Contains(arrows, want) {
				t.Fatalf("map arrows read by the private projects' owner = %+v, want %+v", arrows, want)
			}
		}
		if !slices.ContainsFunc(outside, func(card graphMapOutside) bool {
			return card.Key == hidden.issue.Key && card.Title != "" && len(card.WaitedOnBy) == 0 && slices.Equal(card.PlanNeededBy, []string{waiter.issue.Key})
		}) {
			t.Fatalf("map outside read by the private projects' owner = %+v, want %s, plan-needed by %s alone", outside, hidden.issue.Key, waiter.issue.Key)
		}
	})
}
