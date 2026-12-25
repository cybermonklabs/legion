package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type visibilityAnswerPath struct {
	name    string
	routes  []string
	request func(t *testing.T, f visibilityFieldsFixture, key string) *http.Request
}

var visibilityAnswerPaths = []visibilityAnswerPath{
	{"membership", []string{"GET /api/v1/projects/{key}/membership", "GET /api/v2/projects/{key}/membership"},
		func(_ *testing.T, f visibilityFieldsFixture, key string) *http.Request {
			return f.accountRequest("/api/v2/projects/" + key + "/membership?person=" + accessFull)
		}},
	{"access", []string{"GET /api/v1/projects/{key}/access", "GET /api/v2/projects/{key}/access"},
		func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, accessOwner)
		}},
	{"access_restricted", []string{"GET /api/v1/projects/{key}/access", "GET /api/v2/projects/{key}/access"},
		func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, accessRestricted)
		}},
	{"write", []string{
		"PUT /api/v1/projects/{key}/access", "PUT /api/v2/projects/{key}/access",
		"PUT /api/v1/projects/{key}/access/persons/{email}", "PUT /api/v2/projects/{key}/access/persons/{email}",
		"DELETE /api/v1/projects/{key}/access/persons/{email}", "DELETE /api/v2/projects/{key}/access/persons/{email}",
	}, func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
		return newDispatchRequest(t, http.MethodPut, "/api/v2/projects/"+key+"/access/persons/"+accessFull, nil, accessOwner)
	}},
}

func everyAnswerPathKeepsItsRulesAlone(t *testing.T) {
	t.Run("the_answer_routes", theTableListsEveryAnswerRoute)
	for _, rule := range []struct {
		name string
		run  func(t *testing.T, path visibilityAnswerPath)
	}{
		{"wait", anAnswerWaitsForTheStartRaise}, {"raise", anAnswerBelowTheFloorRaisesTheRow}, {"record", anAnswerIsRecordedAsServed},
		{"bound", anAnswerPastItsWaitIsRefused}, {"repair", aRepairPastItsWaitIsRefused},
	} {
		for _, path := range visibilityAnswerPaths {
			t.Run(rule.name+"_"+path.name, func(t *testing.T) { rule.run(t, path) })
		}
	}
}

func theTableListsEveryAnswerRoute(t *testing.T) {
	var class []string
	for _, route := range (&server{}).routes() {
		shape := route.shape()
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		for _, body := range bodies {
			if body != nil && holdsVisibilityRevision(reflect.TypeOf(body), map[reflect.Type]bool{}) {
				class = append(class, route.Method+" "+route.Pattern)
				break
			}
		}
	}
	listed := map[string]bool{}
	for _, path := range visibilityAnswerPaths {
		for _, route := range path.routes {
			listed[route] = true
		}
	}
	for _, route := range class {
		if !listed[route] {
			t.Errorf("%s answers a visibility_revision and no path of the table lists it: give it to the path whose request it answers, so each rule is proven for it alone", route)
		}
	}
	for route := range listed {
		if !slices.Contains(class, route) {
			t.Errorf("the table lists %s, which is no route that answers a visibility_revision", route)
		}
	}
	mux := http.NewServeMux()
	for _, route := range class {
		mux.HandleFunc(route, func(http.ResponseWriter, *http.Request) {})
	}
	for _, path := range visibilityAnswerPaths {
		request := path.request(t, visibilityFieldsFixture{}, "PRIV")
		if _, route := mux.Handler(request); !slices.Contains(path.routes, route) {
			t.Errorf("path %s sends %s %s, which route %q answers, and lists only %v", path.name, request.Method, request.URL.Path, route, path.routes)
		}
	}
}

func holdsVisibilityRevision(body reflect.Type, seen map[reflect.Type]bool) bool {
	for body.Kind() == reflect.Pointer {
		body = body.Elem()
	}
	switch body.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return holdsVisibilityRevision(body.Elem(), seen)
	case reflect.Struct:
	default:
		return false
	}
	if seen[body] {
		return false
	}
	seen[body] = true
	for position := range body.NumField() {
		field := body.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		if name == "visibility_revision" || holdsVisibilityRevision(field.Type, seen) {
			return true
		}
	}
	return false
}

func newPathFixture(t *testing.T, keys ...string) visibilityFieldsFixture {
	t.Helper()
	f := newVisibilityFieldsFixture(t)
	for _, key := range append(keys, "PRIV") {
		f.project(t, key)
	}
	f.makePrivate(t, "PRIV")
	f.listWithNoAnswer(t, "PRIV", accessRestricted)
	return f
}

func (f visibilityFieldsFixture) listWithNoAnswer(t *testing.T, key, login string) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))
	`, key, login, accessOwner); err != nil {
		t.Fatalf("list %s on %s with no write that answers %s: %v", login, key, key, err)
	}
}

func (f visibilityFieldsFixture) answerAlone(t *testing.T, step string, handler http.Handler, path visibilityAnswerPath, key string) (visibilityFieldsAnswer, bool) {
	t.Helper()
	request := path.request(t, f, key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return visibilityAnswerOf(t, step+": "+request.Method+" "+request.URL.String(), response)
}

func (f visibilityFieldsFixture) floorAboveTheClock(t *testing.T, key string) int64 {
	t.Helper()
	floor := storetest.ClockMicros(t, f.database) + 60_000_000
	f.served.revisions.Served(key, floor)
	return floor
}

func wantFloorUnset(t *testing.T, f visibilityFieldsFixture) {
	t.Helper()
	if floor := f.served.revisions.Floor("PRIV"); floor != 0 {
		t.Fatalf("step 1: A's floor for PRIV is %d before any answer of PRIV, want 0", floor)
	}
}

func anAnswerWaitsForTheStartRaise(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t, "AA")
	before, _ := f.servedPublicThenRestored(t, "PRIV")

	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "AA's owner lock"}, store.ProjectOwner("AA"))
	b := f.startServerB(t, true)
	request := path.request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + ", alone"
	answered := startResultRequest(b, request)
	if early, ok, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "step 3: B's start raise", answered); ok {
		t.Fatalf("step 3: %s answered (%d %.400s) before B's start raise waited on AA's owner lock, which the test holds",
			what, early.Code, early.Body.String())
	}
	testwait.Quiet(t, "step 3: "+what, answered, time.Second, "AA sorts before PRIV, so the held lock keeps B's start raise from "+
		"PRIV, and B holds the answer inside its own process until the raise ends: the test reads no state of that hold, and "+
		"synctest does not reach B's database connections")

	hold.Release()
	if answer, ok := visibilityAnswerOf(t, "step 4: "+what, awaitResponse(t, answered)); ok {
		wantVisibility(t, "step 4", []visibilityFieldsAnswer{answer}, model.ProjectPrivate)
		wantAbove(t, "step 4", []visibilityFieldsAnswer{answer}, before, "the highest revision A answered for PRIV before the restore")
	}
}

func anAnswerPastItsWaitIsRefused(t *testing.T, path visibilityAnswerPath) {
	const margin = 5 * time.Second
	f := newPathFixture(t, "AA")
	b, release := f.heldServerB(t, "step 1", func(options *testServerOptions) { options.startRaiseWait = startRaiseWait })
	rows := f.accessRowsAndChanges(t, "PRIV")

	request := path.request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + ", alone"
	sent := testwait.Now()
	response, ok := testwait.Within(startResultRequest(b, request), startRaiseWait+margin)
	if !ok {
		t.Fatalf("step 2: %s has not answered %s after it was sent, while B's start raise waits on AA's owner lock; want 503 %s once a deployment's wait of %s passed",
			what, startRaiseWait+margin, apicode.VisibilityNotReady.Name(), startRaiseWait)
	}
	wantAccess(t, "step 2: "+what+", after "+testwait.Now().Sub(sent).String(), response, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if retry := response.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
		t.Errorf("step 2: %s answered Retry-After %q, want %d, the start raise's retry", what, retry, startRaiseRetryAfter)
	}
	if after := f.accessRowsAndChanges(t, "PRIV"); after != rows {
		t.Errorf("step 2: PRIV's list and access changes are %s after %s, want %s: a refused request writes nothing", after, what, rows)
	}

	release()
	again := testwait.Until(t, "step 3: the same request, sent again as its Retry-After asks, once B's start raise can end", func() (*httptest.ResponseRecorder, bool) {
		response := httptest.NewRecorder()
		b.ServeHTTP(response, path.request(t, f, "PRIV"))
		return response, response.Code != http.StatusServiceUnavailable
	})
	if answer, ok := visibilityAnswerOf(t, "step 3: "+what+" sent again once B's start raise could end", again); ok {
		wantVisibility(t, "step 3", []visibilityFieldsAnswer{answer}, model.ProjectPrivate)
	}
}

func aRepairPastItsWaitIsRefused(t *testing.T, path visibilityAnswerPath) {
	const margin = 5 * time.Second
	f := newPathFixture(t)
	b, served := f.startServerBWith(t, func(options *testServerOptions) { options.startRaiseWait = startRaiseWait })
	floor := storetest.ClockMicros(t, f.database) + 60_000_000
	served.revisions.Served("PRIV", floor)
	rows, state := f.accessRowsAndChanges(t, "PRIV"), storetest.VisibilityStateOf(t, f.database, "PRIV")
	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))

	request := path.request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + ", with B's floor for PRIV a minute past the database clock"
	sent := testwait.Now()
	answered := startResultRequest(b, request)
	if path.name == "write" {
		testwait.Quiet(t, "step 2: "+what, answered, startRaiseWait+margin, "a write keeps its wait for PRIV's owner lock, which "+
			"the test holds; the test reads no state of that wait inside B")
		hold.Release()
		if answer, ok := visibilityAnswerOf(t, "step 3: "+what+", once PRIV's owner lock is free", awaitResponse(t, answered)); ok {
			wantAbove(t, "step 3", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
		}
		return
	}
	response, ok := testwait.Within(answered, startRaiseWait+margin)
	if !ok {
		t.Fatalf("step 2: %s has not answered %s after it was sent, while the test holds PRIV's owner lock; want 503 %s once a deployment's wait of %s passed",
			what, startRaiseWait+margin, apicode.VisibilityNotReady.Name(), startRaiseWait)
	}
	wantAccess(t, "step 2: "+what+", after "+testwait.Now().Sub(sent).String(), response, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if retry := response.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
		t.Errorf("step 2: %s answered Retry-After %q, want %d", what, retry, startRaiseRetryAfter)
	}
	if after := f.accessRowsAndChanges(t, "PRIV"); after != rows {
		t.Errorf("step 2: PRIV's list and access changes are %s after %s, want %s: a refused read writes nothing", after, what, rows)
	}
	if after := storetest.VisibilityStateOf(t, f.database, "PRIV"); !after.Equal(state) {
		t.Errorf("step 2: PRIV's state row is %+v after %s, want %+v: a refused read raises nothing", after, what, state)
	}

	hold.Release()
	again := testwait.Until(t, "step 3: the same request, sent again as its Retry-After asks, once PRIV's owner lock is free", func() (*httptest.ResponseRecorder, bool) {
		response := httptest.NewRecorder()
		b.ServeHTTP(response, path.request(t, f, "PRIV"))
		return response, response.Code != http.StatusServiceUnavailable
	})
	if answer, ok := visibilityAnswerOf(t, "step 3: "+what+" sent again once PRIV's owner lock was free", again); ok {
		wantAbove(t, "step 3", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
	}
}

func anAnswerBelowTheFloorRaisesTheRow(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	wantFloorUnset(t, f)
	floor := f.floorAboveTheClock(t, "PRIV")

	answer, ok := f.answerAlone(t, "step 3: A's answer, with A's floor for PRIV a minute past the database clock", f.handler, path, "PRIV")
	if !ok {
		return
	}
	answers := []visibilityFieldsAnswer{answer}
	wantVisibility(t, "step 3", answers, model.ProjectPrivate)
	wantAbove(t, "step 3", answers, floor, "the revision A served for PRIV before a restore put its row back, past the database clock, "+
		"so only the floor term of next_visibility_revision lifts an answer above it")
	wantStored(t, "step 3", f.database, "PRIV", answers)
}

func anAnswerIsRecordedAsServed(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	wantFloorUnset(t, f)

	answer, ok := f.answerAlone(t, "step 2: A's answer", f.handler, path, "PRIV")
	if !ok {
		return
	}
	wantVisibility(t, "step 2", []visibilityFieldsAnswer{answer}, model.ProjectPrivate)
	if floor := f.served.revisions.Floor("PRIV"); floor != answer.VisibilityRevision {
		t.Errorf("step 3: A's floor for PRIV after %s is %d, want %d, the revision it answered: the handler records its answer "+
			"as served before it writes it, so the returned response orders this read after that record", answer.what, floor, answer.VisibilityRevision)
	}
}
