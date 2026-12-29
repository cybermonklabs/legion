//go:build testhooks

package api

import (
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/logtest"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMisnamedPastTimeAnswerIsLoggedAndRefusedWhereItDoesNotPanic(t *testing.T) {
	const route = "GET /api/v1/issues/{key}"
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	response := httptest.NewRecorder()
	(&pastAnswer{
		ResponseWriter: response, route: route, absent: declaredAbsent(route),
		cut:      asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)),
		misnamed: func(route, problem string) { reportMisnamedAbsent(false, route, problem) },
	}).serve(httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), func(w http.ResponseWriter, r *http.Request) {
		leaveOut(r.Context(), "/title")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"title":"the title as it stands now"}`))
	})
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "as it stands now") {
		t.Errorf("the answer is %d %q, want 500 with none of the handler's body", response.Code, response.Body.String())
	}
	var logged []slog.Record
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, "a past-time answer names what it may not leave out") {
			logged = append(logged, record)
		}
	}
	if len(logged) != 1 || logged[0].Level != slog.LevelError {
		t.Fatalf("logged %d records of the misnamed member (%+v), want one at ERROR", len(logged), logged)
	}
	attributes := map[string]string{}
	logged[0].Attrs(func(attribute slog.Attr) bool {
		attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	if attributes["route"] != route || !strings.Contains(attributes["problem"], "/title") {
		t.Errorf("the record names route %q and problem %q, want %q and a problem naming /title",
			attributes["route"], attributes["problem"], route)
	}
}

func TestAPastTimeAnswerNamesItsCutAndItsAbsentFields(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t), testHooks: true})
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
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

	t.Run("a member the route's list does not hold", func(t *testing.T) {
		const route = "GET /api/v1/issues/{key}"
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+issue.Key, nil)
		refusal := func() (refused any) {
			defer func() { refused = recover() }()
			serveAtCut(recorder, request, route, declaredAbsent(route), cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/route_status", "/title")
				WriteJSON(w, http.StatusOK, map[string]string{"title": "Name the cut"})
			})
			return nil
		}()
		if refusal == nil || !strings.Contains(fmt.Sprint(refusal), "/title") {
			t.Fatalf("the writer took an answer that leaves out /title, which the route's list does not hold (refusal %v)", refusal)
		}
		if named := recorder.Header().Get(contracts.DispatchAsOfAbsentHeader); named != "" {
			t.Errorf("the refused answer names %q absent", named)
		}
	})
}

func progressTasks(read map[string]any) string {
	progress, _ := read["progress"].(map[string]any)
	tasks, _ := progress["tasks"].(map[string]any)
	if tasks == nil {
		return "null"
	}
	return fmt.Sprintf("%v/%v", tasks["done"], tasks["total"])
}
