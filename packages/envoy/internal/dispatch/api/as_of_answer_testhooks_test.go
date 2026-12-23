//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A member that AbsentFields does not hold for the route makes the writer refuse the answer: in
// the testhooks build, every test binary among them, the handler panics, naming the member,
// rather than name a member the contract does not hold (misnamedAbsentPanics). The production
// build logs it instead (TestAMisnamedAbsentRowLogsInTheProductionBuild).
func TestAMisnamedAbsentRowPanicsInTheTestHooksBuild(t *testing.T) {
	t.Parallel()
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	refusal := func() (refused any) {
		defer func() { refused = recover() }()
		serveAtCut(recorder, request, "GET /api/v1/issues/{key}", cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), "/route_status", "/title")
			WriteJSON(w, http.StatusOK, map[string]string{"title": "Name the cut"})
		})
		return nil
	}()
	if refusal == nil || !strings.Contains(fmt.Sprint(refusal), "/title") {
		t.Fatalf("the writer took an answer that leaves out /title, which AbsentFields does not hold for the route (refusal %v)", refusal)
	}
	if named := recorder.Header().Get(contracts.DispatchAsOfAbsentHeader); named != "" {
		t.Errorf("the refused answer names %q absent", named)
	}
}

// TestAPastTimeAnswerNamesItsCutAndItsAbsentFields: an issue read at a cut names its cut in
// Dispatch-As-Of, and in Dispatch-As-Of-Absent exactly the members the answer leaves out, each
// once by its pointer in asof.AbsentFields, and each of them is omitted from the answer, never
// written null. The issue has a route and a session holds it, so the read leaves out the route's
// reach and the holder's liveness, which only the route roster gives, now; it leaves out its
// design gates and its backlink count, which keep no history; and both its open asks, the one
// answered after the cut and the one that did not change, leave out their revision and their
// options' part ids, which the present tables give now (reason P, leaveOutAskParts), and their
// rewrite, which ask_rewrites gives now (askFieldsAtTheCut). Progress counts the task items of
// the spec's version at the cut, not those of the version a write after the cut stored a count
// for (decision 9). The present read gives every one of those members but the rewrite, which no
// Rewrite wrote here, so the test cannot pass on an answer that leaves out nothing. A refusal at
// the cut, of an issue no record holds, carries no Dispatch-As-Of: only an answer names the cut.
// A member that AbsentFields does not hold for the route makes the writer refuse the answer,
// which TestAMisnamedAbsentRowPanicsInTheTestHooksBuild and
// TestAMisnamedAbsentRowLogsInTheProductionBuild hold in each build.
func TestAPastTimeAnswerNamesItsCutAndItsAbsentFields(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t), testHooks: true})
	settle := func() {
		t.Helper()
		quiesceDocumentRooms(t, handler)
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	const project = "ASOA"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The answer at a cut"}, "alice")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	issue := asOfIssue(t, handler, map[string]any{
		"project": project, "title": "Name the cut",
		"spec": "# Spec\n\n- [x] Read the past.\n- [ ] Name the cut.\n",
	})
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{})
	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	answered := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Is this ask answered after the cut?", "options": options})).ID
	kept := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Does this ask stay as it was?", "options": options})).ID
	settle()
	// The present read gives the kept ask's revision and part ids, so their absence at the cut
	// proves something.
	requireAskPartsNow(t, handler, kept)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	publishGatedSteps(t, handler, project, []string{model.GatedStepCriteria, model.GatedStepSpec})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "- [x] A task the spec gained after the cut.\n"}},
		"summary": "The spec after the cut",
	}, "alice")
	settle()

	leftOut := []string{"route_status", "route_holder", "route_status_reason", "holder_state", "last_seen", "takeable_at", "design_gates", "referenced_by_count"}
	present := decodeBody[map[string]any](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
	for _, member := range leftOut {
		if _, given := present[member]; !given {
			t.Fatalf("the present read gives no %s, so its absence at the cut proves nothing: %v", member, present)
		}
	}
	if tasks := progressTasks(present); tasks != "2/3" {
		t.Fatalf("the present read's progress.tasks is %s, want 2/3: the spec's newest version", tasks)
	}

	response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the issue read at the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Errorf("%s = %q, want the cut %s", contracts.DispatchAsOfHeader, named, cut)
	}
	want := asof.HeaderValue([]string{
		"/route_status", "/route_holder", "/route_status_reason", "/holder_state", "/last_seen", "/takeable_at",
		"/design_gates", "/referenced_by_count",
		"/open_asks/*/referenced_by_count", "/open_asks/*/revision", "/open_asks/*/options/*/id",
		"/open_asks/*/rewrite", "/pull_request",
	})
	if named := response.Header().Get(contracts.DispatchAsOfAbsentHeader); named != want {
		t.Errorf("%s = %q, want %q", contracts.DispatchAsOfAbsentHeader, named, want)
	}

	read := decodeBody[map[string]any](t, response)
	gate := decodeBody[struct {
		ApprovalGate []displaymodel.ApprovalGateLine `json:"approval_gate"`
	}](t, response).ApprovalGate
	if len(gate) != 1 || gate[0].Step != model.GatedStepSpec || gate[0].ArtifactID == nil || *gate[0].ArtifactID != issue.PrimaryArtifactID ||
		gate[0].Approval == nil || gate[0].Approval.State != "draft" || gate[0].Approval.LatestVersion != 1 {
		t.Errorf("the issue at the cut gives gate %s, want just its spec as a version 1 draft", abbreviateValue(gate))
	}
	for _, member := range leftOut {
		if value, given := read[member]; given {
			t.Errorf("the answer at the cut gives %s as %v: a member it leaves out is omitted, never written", member, value)
		}
	}
	if tasks := progressTasks(read); tasks != "1/2" {
		t.Errorf("progress.tasks at the cut is %s, want 1/2: the task items of the spec's version at the cut", tasks)
	}
	components, _ := read["components"].(map[string]any)
	if _, ids := components["ids"]; !ids {
		t.Errorf("components at the cut is %v, want its ids: an attachment that is not explicit holds no member at any time", components)
	}
	asks := map[string]map[string]any{}
	openAsks, _ := read["open_asks"].([]any)
	for _, element := range openAsks {
		ask, _ := element.(map[string]any)
		id, _ := ask["id"].(string)
		asks[id] = ask
	}
	if len(asks) != 2 || asks[answered] == nil || asks[kept] == nil {
		t.Fatalf("the open asks at the cut are %v, want the two asks open then, %s and %s", read["open_asks"], answered, kept)
	}
	for id, ask := range asks {
		if value, given := ask["referenced_by_count"]; given {
			t.Errorf("open ask %s gives referenced_by_count %v at the cut: the reference graph keeps no history", id, value)
		}
		_, revision := ask["revision"]
		ids := 0
		askOptions, _ := ask["options"].([]any)
		for _, element := range askOptions {
			if option, _ := element.(map[string]any); option["id"] != nil {
				ids++
			}
		}
		if revision || ids > 0 {
			t.Errorf("open ask %s gives its revision (%t) or %d option part ids at the cut: no record gives an ask's parts at a cut", id, revision, ids)
		}
	}

	missing := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+project+"-99", cut), nil, "alice")
	if missing.Code != http.StatusNotFound || missing.Header().Get(contracts.DispatchAsOfHeader) != "" {
		t.Errorf("a missing issue at the cut answers %d with %s %q, want 404 and no header: a refusal answers nothing as of the cut",
			missing.Code, contracts.DispatchAsOfHeader, missing.Header().Get(contracts.DispatchAsOfHeader))
	}
}
