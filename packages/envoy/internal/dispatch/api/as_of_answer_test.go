package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

<<<<<<< ours
// TestAPastTimeAnswerThatNamesWhatItMayNotLeaveOutFailsClosed drives the writer of a past-time
// answer as a server runs it, where misnamedAbsent logs and does not panic: the test replaces the
// writer's report of a misnamed member (pastAnswer.misnamed) with one that records each problem.
// The handler's body holds the present value of /route_status, which the records at a cut do not
// give. Each answer below names a member it may not leave out, and each is refused 500 INTERNAL
// with none of the handler's body, with no Dispatch-As-Of and no Dispatch-As-Of-Absent, and with
// no ETag and no Dispatch-Document-Retired of the refused answer: a member that AbsentFields does
// not hold for the route (asof.WriteHeaders), a body that the members cannot be taken out of
// (asof.OmitAbsent), and a member named after the status was decided, while the status is held. A
// member named after the status went out cannot be answered 500: the writer sends none of the body
// written after it, and aborts the response (http.ErrAbortHandler), so that net/http drops the
// connection.
||||||| base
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
//
// And a member that AbsentFields does not hold for the route makes the writer refuse the answer:
// in a test build the handler panics, naming the member, rather than name a member the contract
// does not hold.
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

	t.Run("a member AbsentFields does not hold", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+issue.Key, nil)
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
	})
}

// TestAMisnamedPastTimeAnswerRefusesWithoutPanickingInServerMode drives serveAtCut with its real
// reporter in server mode. A misnamed member must refuse the whole handler answer, not panic.
//
//nolint:paralleltest // it saves, sets and restores misnamedAbsentPanics, which the whole test binary shares.
func TestAMisnamedPastTimeAnswerRefusesWithoutPanickingInServerMode(t *testing.T) {
	saved := misnamedAbsentPanics
	misnamedAbsentPanics = false
	defer func() { misnamedAbsentPanics = saved }()

	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				t.Fatalf("server mode panicked: %v", panicked)
			}
		}()
		serveAtCut(response, request, route, cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), "/route_status", "/title")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"the present answer"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"route_status":"` + present + `","title":"Name the cut"}`))
		})
	}()
	body := response.Body.String()
	if response.Code != http.StatusInternalServerError || body != internal {
		t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, body, internal)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag"} {
		if value := response.Header().Get(header); value != "" {
			t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
		}
	}
}

// TestAPastTimeAnswerThatNamesWhatItMayNotLeaveOutFailsClosed drives the writer of a past-time
// answer as a server runs it, where misnamedAbsent logs and does not panic: the test replaces the
// writer's report of a misnamed member (pastAnswer.misnamed) with one that records each problem.
// The handler's body holds the present value of /route_status, which the records at a cut do not
// give. Each answer below names a member it may not leave out, and each is refused 500 INTERNAL
// with none of the handler's body, with no Dispatch-As-Of and no Dispatch-As-Of-Absent, and with
// no ETag and no Dispatch-Document-Retired of the refused answer: a member that AbsentFields does
// not hold for the route (asof.WriteHeaders), a body that the members cannot be taken out of
// (asof.OmitAbsent), and a member named after the status was decided, while the status is held. A
// member named after the status went out cannot be answered 500: the writer sends none of the body
// written after it, and aborts the response (http.ErrAbortHandler), so that net/http drops the
// connection.
=======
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

	t.Run("a member AbsentFields does not hold", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+issue.Key, nil)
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
	})
}

//nolint:paralleltest // it saves, sets and restores misnamedAbsentPanics, which the whole test binary shares.
func TestAMisnamedPastTimeAnswerRefusesWithoutPanickingInServerMode(t *testing.T) {
	saved := misnamedAbsentPanics
	misnamedAbsentPanics = false
	defer func() { misnamedAbsentPanics = saved }()

	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				t.Fatalf("server mode panicked: %v", panicked)
			}
		}()
		serveAtCut(response, request, route, cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), "/route_status", "/title")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"the present answer"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"route_status":"` + present + `","title":"Name the cut"}`))
		})
	}()
	body := response.Body.String()
	if response.Code != http.StatusInternalServerError || body != internal {
		t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, body, internal)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag"} {
		if value := response.Header().Get(header); value != "" {
			t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
		}
	}
}

>>>>>>> theirs
func TestAPastTimeAnswerThatNamesWhatItMayNotLeaveOutFailsClosed(t *testing.T) {
	t.Parallel()
	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	presentBody := `{"route_status":"` + present + `","title":"Name the cut","design_gates":[]}`
	serve := func(handler http.HandlerFunc) (response *httptest.ResponseRecorder, problems []string, aborted any) {
		response = httptest.NewRecorder()
		answer := &pastAnswer{ResponseWriter: response, route: route, cut: cut, misnamed: func(_, problem string) {
			problems = append(problems, problem)
		}}
		defer func() { aborted = recover() }()
		answer.serve(httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), handler)
		return response, problems, nil
	}
	writeHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"the present answer"`)
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
		w.WriteHeader(http.StatusOK)
	}
	for _, row := range []struct {
		name    string
		handler http.HandlerFunc
		problem string
	}{
		{
			name: "a member AbsentFields does not hold for the route",
			handler: func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/route_status", "/title")
				writeHeaders(w)
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/title",
		},
		{
			name: "a body the members cannot be taken out of",
			handler: func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				_, _ = w.Write([]byte(strings.TrimSuffix(presentBody, "}")))
			},
			problem: "asof: ",
		},
		{
			name: "a member named after the status was decided, with the status held",
			handler: func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				leaveOut(r.Context(), "/design_gates")
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/design_gates",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			response, problems, aborted := serve(row.handler)
			if aborted != nil {
				t.Fatalf("the answer panicked with %v, want a 500", aborted)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.problem) {
				t.Errorf("the writer reported %q, want one problem naming %q", problems, row.problem)
			}
			if response.Code != http.StatusInternalServerError || response.Body.String() != internal {
				t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, response.Body.String(), internal)
			}
			for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag", contracts.DispatchDocumentRetiredHeader} {
				if value := response.Header().Get(header); value != "" {
					t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
				}
			}
		})
	}

	t.Run("a member named after the status went out", func(t *testing.T) {
		response, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
			writeHeaders(w)
			leaveOut(r.Context(), "/route_status")
			_, _ = w.Write([]byte(presentBody))
		})
		if aborted != http.ErrAbortHandler {
			t.Errorf("the end of the response panicked with %v, want http.ErrAbortHandler, which drops the connection", aborted)
		}
		if len(problems) != 1 || !strings.Contains(problems[0], "/route_status") {
			t.Errorf("the writer reported %q, want one problem naming /route_status", problems)
		}
		if response.Body.Len() != 0 {
			t.Errorf("the writer sent %q after the refusal, want none of the handler's body", response.Body.String())
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAPastTimeReadStoresNoDisplayTrees(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASTR", "name": "Trees at a cut"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": "ASTR", "title": "A thread read with its trees"})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment whose **tree** no read stored."}, "alice")
	settleServed(t, served)
	cut := databaseCut(t, database)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees`); err != nil {
		t.Fatalf("forget the stored trees: %v", err)
	}

	mark := logs.Len()
	target := "/api/v1/issues/" + issue.Key + "/comments"
	answer := treesRequest(t, handler, withAsOf(t, target, cut), true)
	if _, drawn := valueAt(t, answer, "0.body_tree"); !drawn {
		t.Fatalf("GET %s as of the cut with Dispatch-Trees draws no tree: %s", target, answer.Body.String())
	}
	served.detached.Wait()
	if logged := logs.String()[mark:]; strings.Contains(logged, "store display trees failed") {
		t.Errorf("the read at the cut tried to store its display trees:\n%s", logged)
	}
}

func progressTasks(read map[string]any) string {
	progress, _ := read["progress"].(map[string]any)
	tasks, _ := progress["tasks"].(map[string]any)
	if tasks == nil {
		return "null"
	}
	return fmt.Sprintf("%v/%v", tasks["done"], tasks["total"])
}
