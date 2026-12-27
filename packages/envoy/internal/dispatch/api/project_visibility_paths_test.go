package api

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type visibilityAnswerPath struct {
	name    string
	write   bool
	routes  []string
	request func(t *testing.T, f visibilityFieldsFixture, key string) *http.Request
}

var visibilityAnswerPaths = []visibilityAnswerPath{
	{name: "membership", routes: []string{"GET /api/v1/projects/{key}/membership", "GET /api/v2/projects/{key}/membership"},
		request: func(_ *testing.T, f visibilityFieldsFixture, key string) *http.Request {
			return f.accountRequest("/api/v2/projects/" + key + "/membership?person=" + accessFull)
		}},
	{name: "access", routes: []string{"GET /api/v1/projects/{key}/access", "GET /api/v2/projects/{key}/access"},
		request: func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, accessOwner)
		}},
	{name: "access_restricted", routes: []string{"GET /api/v1/projects/{key}/access", "GET /api/v2/projects/{key}/access"},
		request: func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, accessRestricted)
		}},
	{name: "write", write: true, routes: []string{
		"PUT /api/v1/projects/{key}/access", "PUT /api/v2/projects/{key}/access",
		"PUT /api/v1/projects/{key}/access/persons/{email}", "PUT /api/v2/projects/{key}/access/persons/{email}",
		"DELETE /api/v1/projects/{key}/access/persons/{email}", "DELETE /api/v2/projects/{key}/access/persons/{email}",
	}, request: func(t *testing.T, _ visibilityFieldsFixture, key string) *http.Request {
		return newDispatchRequest(t, http.MethodPut, "/api/v2/projects/"+key+"/access/persons/"+accessFull, nil, accessOwner)
	}},
}

func everyAnswerPathKeepsItsRulesAlone(t *testing.T) {
	alone := func(name string, run func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t)
		})
	}
	alone("the_answer_routes", theTableListsEveryAnswerRoute)
	alone("the_read_routes_record_their_arrival", everyReadOfARevisionRecordsItsArrival)
	for _, rule := range []struct {
		name  string
		run   func(t *testing.T, path visibilityAnswerPath)
		reads bool
	}{
		{name: "wait", run: anAnswerWaitsForItsOwnProject}, {name: "raise", run: anAnswerBelowTheFloorRaisesTheRow},
		{name: "record", run: anAnswerIsRecordedAsServed}, {name: "bound", run: anAnswerPastItsWaitIsRefused, reads: true},
		{name: "repair", run: aRepairPastItsWaitIsRefused, reads: true},
		{name: "arrival", run: aRereadsWindowBeginsAtTheRequestsArrival, reads: true},
	} {
		for _, path := range visibilityAnswerPaths {
			if rule.reads && path.write {
				continue
			}
			alone(rule.name+"_"+path.name, func(t *testing.T) { rule.run(t, path) })
		}
	}
	alone("repair_then_write", aRepairLeavesALaterWriteItsLockWait)
	alone("write_whose_raise_fails", aWriteWhoseRaiseFailsChangesNothing)
	alone("write_that_stops", aStoppedWriteFreesItsProjectsLock)
}

func visibilityAnswerPathNamed(t *testing.T, name string) visibilityAnswerPath {
	t.Helper()
	for _, path := range visibilityAnswerPaths {
		if path.name == name {
			return path
		}
	}
	t.Fatalf("no visibility answer path is named %s", name)
	return visibilityAnswerPath{}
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

func everyReadOfARevisionRecordsItsArrival(t *testing.T) {
	f := newPathFixture(t)
	requests := map[string]*http.Request{}
	for _, path := range visibilityAnswerPaths {
		for _, route := range path.routes {
			request := path.request(t, f, "PRIV")
			if strings.Contains(route, " /api/v1/") {
				request.URL.Path = strings.Replace(request.URL.Path, "/api/v2/", "/api/v1/", 1)
			}
			if requests[route] == nil {
				requests[route] = request
			}
		}
	}
	driven := 0
	for _, route := range f.served.routes() {
		name := route.Method + " " + route.Pattern
		if body := route.shape().Response; route.Method != http.MethodGet || body == nil || !holdsVisibilityRevision(reflect.TypeOf(body), map[reflect.Type]bool{}) {
			continue
		}
		request := requests[name]
		if request == nil {
			t.Errorf("no path of the table sends %s, so its arrival is not proven", name)
			continue
		}
		runs, arrived := 0, time.Time{}
		route.Handler = func(_ http.ResponseWriter, r *http.Request) {
			runs++
			arrived, _ = r.Context().Value(visibilityReadArrivalKey{}).(time.Time)
		}
		mux := http.NewServeMux()
		mux.HandleFunc(name, f.served.routeHandler(route))
		sent, response := testwait.Now(), httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if runs != 1 || arrived.Before(sent) {
			t.Errorf("%s ran its handler %d times with an arrival of %s (%d %.200s), want once with one no earlier than %s: without it the read has no deadline to keep",
				name, runs, arrived, response.Code, response.Body.String(), sent)
		}
		driven++
	}
	if driven == 0 {
		t.Error("no read route answers a visibility revision, so this case proves nothing")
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

func (f visibilityFieldsFixture) floorAboveTheClock(t *testing.T, served *server, key string) int64 {
	t.Helper()
	floor := storetest.ClockMicros(t, f.database) + 60_000_000
	served.revisions.Served(key, floor)
	return floor
}

const (
	deploymentRaiseWait       = time.Second
	deploymentRepairStatement = 500 * time.Millisecond
)

func (f visibilityFieldsFixture) wantRefusedPastTheWait(t *testing.T, answered <-chan *httptest.ResponseRecorder, sent time.Time, lower time.Duration, what, held, rows string) {
	t.Helper()
	response := testwait.Receive(t, what+" to return its visibility refusal", answered)
	waited := testwait.Now().Sub(sent)
	if waited < lower {
		t.Errorf("step 2: %s answered %d after %s, while %s; want no answer before %s from when it was sent",
			what, response.Code, waited, held, lower)
	}
	wantAccess(t, "step 2: "+what+", after "+waited.String(), response, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if retry := response.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
		t.Errorf("step 2: %s answered Retry-After %q, want %d", what, retry, startRaiseRetryAfter)
	}
	if after := f.accessRowsAndChanges(t, "PRIV"); after != rows {
		t.Errorf("step 2: PRIV's list and access changes are %s after %s, want %s: a refused request writes nothing", after, what, rows)
	}
}

func (f visibilityFieldsFixture) answerSentAgain(t *testing.T, b http.Handler, path visibilityAnswerPath, what, free string) (visibilityFieldsAnswer, bool) {
	t.Helper()
	again := testwait.Until(t, "step 3: the same request, sent again as its Retry-After asks, once "+free, func() (*httptest.ResponseRecorder, bool) {
		response := httptest.NewRecorder()
		b.ServeHTTP(response, path.request(t, f, "PRIV"))
		return response, response.Code != http.StatusServiceUnavailable
	})
	return visibilityAnswerOf(t, "step 3: "+what+" sent again once "+free, again)
}

func wantFloorUnset(t *testing.T, f visibilityFieldsFixture) {
	t.Helper()
	if floor := f.served.revisions.Floor("PRIV"); floor != 0 {
		t.Fatalf("step 1: A's floor for PRIV is %d before any answer of PRIV, want 0", floor)
	}
}

func anAnswerWaitsForItsOwnProject(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	b, served := f.startServerBWith(t, func(options *testServerOptions) {
		options.tracer = connectionWatch{}
	})
	wait, quiet := testVisibilityReadWait, time.Second
	if path.write {
		wait, quiet = visibilityReadWait, deploymentRaiseWait+time.Second
	}
	served.revisions = access.NewServedRevisions(wait)
	state := storetest.VisibilityStateOf(t, f.database, "PRIV")
	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
	request := path.request(t, f, "PRIV")
	what := "B's first " + request.Method + " " + request.URL.String() + ", alone"
	watched := &watchedWrite{}
	answered := startResultRequest(b, request.WithContext(context.WithValue(request.Context(), watchedWriteKey{}, watched)))
	if path.write {
		awaitQueuedWrite(t, hold, what, watched, answered)
	} else if early, ok, _ := storetest.AwaitOwnerLockWaiter(t, f.database, what, answered); ok {
		t.Fatalf("%s answered %d %.400s before its first raise waited on PRIV's owner lock", what, early.Code, early.Body.String())
	}
	testwait.Quiet(t, what, answered, quiet, "the request needs its own project's owner lock, which the test holds")

	hold.Release()
	if answer, ok := visibilityAnswerOf(t, what+" once PRIV's owner lock is free", awaitResponse(t, answered)); ok {
		answers := []visibilityFieldsAnswer{answer}
		wantVisibility(t, what, answers, model.ProjectPrivate)
		wantAbove(t, what, answers, state.Revision, "PRIV's revision before this process's first answer")
		wantStored(t, what, f.database, "PRIV", answers)
	}
}

func anAnswerPastItsWaitIsRefused(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	rows := f.accessRowsAndChanges(t, "PRIV")
	state := storetest.VisibilityStateOf(t, f.database, "PRIV")
	request := path.request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + ", alone"
	b, holds := f.heldServerB(t, what, []string{"PRIV"}, func(options *testServerOptions) {
		options.deploymentVisibilityReadWait = true
		options.tracer = unboundedStartRaise{}
	})
	t.Run("first_request", func(t *testing.T) {
		sent := testwait.Now()
		f.wantRefusedPastTheWait(t, startResultRequest(b, request), sent, deploymentRaiseWait, what,
			"B's shared first raise waits on PRIV's owner lock", rows)
	})
	t.Run("later_request_gets_its_own_window", func(t *testing.T) {
		sent := testwait.Now()
		f.wantRefusedPastTheWait(t, startResultRequest(b, path.request(t, f, "PRIV")), sent, deploymentRaiseWait, what+" sent again",
			"the same shared first raise still waits on PRIV's owner lock", rows)
	})
	if after := storetest.VisibilityStateOf(t, f.database, "PRIV"); !after.Equal(state) {
		t.Errorf("PRIV's state row is %+v after the two refusals, want %+v", after, state)
	}

	holds.release()
	if answer, ok := f.answerSentAgain(t, b, path, what, "PRIV's owner lock is free"); ok {
		wantVisibility(t, what, []visibilityFieldsAnswer{answer}, model.ProjectPrivate)
		wantAbove(t, what, []visibilityFieldsAnswer{answer}, state.Revision, "PRIV's revision before its first committed raise")
	}
}

func aRepairPastItsWaitIsRefused(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	b, served := f.startServerBWith(t, func(options *testServerOptions) { options.deploymentVisibilityReadWait = true })
	floor := f.floorAboveTheClock(t, served, "PRIV")
	rows, state := f.accessRowsAndChanges(t, "PRIV"), storetest.VisibilityStateOf(t, f.database, "PRIV")
	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))

	request := path.request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + ", with B's floor for PRIV a minute past the database clock"
	sent := testwait.Now()
	answered := startResultRequest(b, request)
	f.wantRefusedPastTheWait(t, answered, sent, deploymentRepairStatement, what, "the test holds PRIV's owner lock", rows)
	if after := storetest.VisibilityStateOf(t, f.database, "PRIV"); !after.Equal(state) {
		t.Errorf("step 2: PRIV's state row is %+v after %s, want %+v: no repair raises it while the test holds PRIV's owner lock", after, what, state)
	}

	hold.Release()
	if answer, ok := f.answerSentAgain(t, b, path, what, "PRIV's owner lock is free"); ok {
		wantAbove(t, "step 3", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
	}
}

func aRereadsWindowBeginsAtTheRequestsArrival(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	b, served := f.startServerBWith(t, func(options *testServerOptions) {
		options.tracer = visibilityReadTrace{}
		options.oidc = visibilityReadTokens{options.oidc}
	})
	floor := f.floorAboveTheClock(t, served, "PRIV")

	times := &visibilityReadTimes{}
	request := path.request(t, f, "PRIV")
	request = request.WithContext(context.WithValue(request.Context(), visibilityReadTimesKey{}, times))
	what := "B's " + request.Method + " " + request.URL.String() + ", with B's floor for PRIV a minute past the database clock"
	response := httptest.NewRecorder()
	sent := testwait.Now()
	b.ServeHTTP(response, request)
	if answer, ok := visibilityAnswerOf(t, what, response); ok {
		wantAbove(t, "the repaired read", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
	}

	callerRead, rereadBy := times.seen()
	if callerRead.IsZero() || rereadBy.IsZero() {
		t.Fatalf("%s read its caller by %v and read PRIV again under the deadline %v; want both", what, callerRead, rereadBy)
	}
	began := rereadBy.Add(-testVisibilityReadWait)
	if began.Before(sent) || !began.Before(callerRead) {
		t.Errorf("%s: its reread's %s window began %s after the request was sent, and the first read of its caller ended %s after; "+
			"want the window to begin once the request is sent and before that read ends, so the read uses the window up",
			what, testVisibilityReadWait, began.Sub(sent), callerRead.Sub(sent))
	}
}

type visibilityReadTimes struct {
	mu                   sync.Mutex
	callerRead, rereadBy time.Time
}

func (v *visibilityReadTimes) seen() (callerRead, rereadBy time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.callerRead, v.rereadBy
}

type visibilityReadTimesKey struct{}

func noteCallerRead(ctx context.Context) {
	times, ok := ctx.Value(visibilityReadTimesKey{}).(*visibilityReadTimes)
	if !ok {
		return
	}
	times.mu.Lock()
	defer times.mu.Unlock()
	if times.callerRead.IsZero() {
		times.callerRead = testwait.Now()
	}
}

func noteReread(ctx context.Context) {
	times, ok := ctx.Value(visibilityReadTimesKey{}).(*visibilityReadTimes)
	by, bounded := ctx.Deadline()
	if !ok || !bounded {
		return
	}
	times.mu.Lock()
	defer times.mu.Unlock()
	times.rereadBy = by
}

type visibilityReadTokens struct{ ServiceTokenVerifier }

func (v visibilityReadTokens) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	defer noteCallerRead(ctx)
	return v.ServiceTokenVerifier.VerifyClaims(ctx, raw, into...)
}

type tracedSightReadKey struct{}

type visibilityReadTrace struct{}

func (visibilityReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "left join project_visibility_states") {
		noteReread(ctx)
	}
	if isViewerResolve(data.SQL) {
		return context.WithValue(ctx, tracedSightReadKey{}, true)
	}
	return ctx
}

func (visibilityReadTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(tracedSightReadKey{}) != nil {
		noteCallerRead(ctx)
	}
}

func aRepairLeavesALaterWriteItsLockWait(t *testing.T) {
	f := newPathFixture(t)
	b, served := f.startServerBWith(t, func(options *testServerOptions) {
		options.deploymentVisibilityReadWait = true
		options.store = storetest.SingleConnection(t, f.database)
	})
	floor := f.floorAboveTheClock(t, served, "PRIV")
	read := visibilityAnswerPathNamed(t, "access")
	if answer, ok := f.answerSentAgain(t, b, read, "step 2: B's read on its one connection, with B's floor for PRIV a minute past the database clock", "PRIV's owner lock is free"); ok {
		wantAbove(t, "step 2", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
	}

	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))
	request := visibilityAnswerPathNamed(t, "write").request(t, f, "PRIV")
	what := "B's " + request.Method + " " + request.URL.String() + " on the connection that raised PRIV's row"
	answered := startResultRequest(b, request)
	if early, ok, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "step 3: "+what, answered); ok {
		t.Fatalf("step 3: %s answered %d (%.400s) before it waited on PRIV's owner lock, which the test holds", what, early.Code, early.Body.String())
	}
	testwait.Quiet(t, "step 3: "+what, answered, deploymentRaiseWait+time.Second, "a write waits for the project's owner lock "+
		"with no bound, so it outlasts the raise's lock bound only if that bound ended with the raise's transaction; the test "+
		"reads no state of that wait inside B")
	hold.Release()
	if answer, ok := visibilityAnswerOf(t, "step 4: "+what+", once PRIV's owner lock is free", awaitResponse(t, answered)); ok {
		wantAbove(t, "step 4", []visibilityFieldsAnswer{answer}, floor, "B's floor for PRIV")
	}
}

func anAnswerBelowTheFloorRaisesTheRow(t *testing.T, path visibilityAnswerPath) {
	f := newPathFixture(t)
	wantFloorUnset(t, f)
	floor := f.floorAboveTheClock(t, f.served, "PRIV")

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

func aWriteWhoseRaiseFailsChangesNothing(t *testing.T) {
	f := newPathFixture(t)
	wantFloorUnset(t, f)
	setVisibilityRevision(t, f.database, "PRIV", math.MaxInt64)
	rows := f.accessRowsAndChanges(t, "PRIV")
	state := storetest.VisibilityStateOf(t, f.database, "PRIV")
	for _, write := range []struct {
		name, method, target string
		body                 any
	}{
		{"add a person", http.MethodPut, "/api/v2/projects/PRIV/access/persons/" + accessFull, nil},
		{"remove a person", http.MethodDelete, "/api/v2/projects/PRIV/access/persons/" + accessRestricted, nil},
		{"change the owner", http.MethodPut, "/api/v2/projects/PRIV/access", map[string]any{"owner": accessFull}},
	} {
		response := f.send(t, write.method, write.target, write.body, accessOwner)
		what := write.name + ", whose raise would pass the bigint ceiling"
		wantAccess(t, what, response, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
		if retry := response.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
			t.Errorf("%s answered Retry-After %q, want %d", what, retry, startRaiseRetryAfter)
		}
		if after := f.accessRowsAndChanges(t, "PRIV"); after != rows {
			t.Errorf("%s left %s, want %s: a rolled-back write changes nothing", what, after, rows)
		}
		if after := storetest.VisibilityStateOf(t, f.database, "PRIV"); !after.Equal(state) {
			t.Errorf("%s left PRIV's state row %+v, want %+v", what, after, state)
		}
		if owner, err := access.ReadOwner(context.Background(), f.database.Pool, "PRIV"); err != nil || owner == nil || *owner != accessOwner {
			t.Errorf("%s changed PRIV's owner (%v), want it still %s", what, err, accessOwner)
		}
		if floor := f.served.revisions.Floor("PRIV"); floor != 0 {
			t.Errorf("%s left PRIV's served floor at %d, want 0", what, floor)
		}
	}

	setVisibilityRevision(t, f.database, "PRIV", 1)
	again := "add a person, once PRIV's revision can rise"
	if answer, ok := f.answerAlone(t, again, f.handler, visibilityAnswerPathNamed(t, "write"), "PRIV"); ok {
		answers := []visibilityFieldsAnswer{answer}
		wantVisibility(t, again, answers, model.ProjectPrivate)
		wantAbove(t, again, answers, 1, "PRIV's revision before the write")
		wantStored(t, again, f.database, "PRIV", answers)
		if floor := f.served.revisions.Floor("PRIV"); floor != answer.VisibilityRevision {
			t.Errorf("%s: PRIV's served floor is %d after the commit, want %d", again, floor, answer.VisibilityRevision)
		}
	}
}

type stoppedWriteKey struct{}

type stoppedWrite struct {
	stopped bool
	backend chan uint32
	resume  chan struct{}
}

type stopOnceLocked struct{}

func (stopOnceLocked) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	const stoppedFor = 10 * time.Second
	write, ok := ctx.Value(stoppedWriteKey{}).(*stoppedWrite)
	if !ok || write.stopped {
		return ctx
	}
	var locks int
	if err := conn.QueryRow(context.Background(), `
		select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted
	`).Scan(&locks); err != nil || locks == 0 {
		return ctx
	}
	write.stopped = true
	write.backend <- conn.PgConn().PID()
	testwait.Within(write.resume, stoppedFor)
	return ctx
}

func (stopOnceLocked) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func aStoppedWriteFreesItsProjectsLock(t *testing.T) {
	f := newPathFixture(t)
	b, _ := f.startServerBWith(t, func(options *testServerOptions) { options.tracer = stopOnceLocked{} })
	path := visibilityAnswerPathNamed(t, "write")
	rows, state := f.accessRowsAndChanges(t, "PRIV"), storetest.VisibilityStateOf(t, f.database, "PRIV")
	write := &stoppedWrite{backend: make(chan uint32, 1), resume: make(chan struct{})}
	request := path.request(t, f, "PRIV")
	what := request.Method + " " + request.URL.Path + ", stopped once it holds PRIV's owner lock,"
	answered := startResultRequest(b, request.WithContext(context.WithValue(request.Context(), stoppedWriteKey{}, write)))
	backend := testwait.UntilBeforeAnswer(t, "it to stop with PRIV's owner lock", what, answered, func() (uint32, bool) {
		select {
		case backend := <-write.backend:
			return backend, true
		default:
			return 0, false
		}
	})
	testwait.UntilBeforeAnswer(t, "PostgreSQL to end its session", what, answered, func() (int, bool) {
		var sessions int
		if err := f.database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where pid = $1`, int64(backend)).Scan(&sessions); err != nil {
			t.Fatalf("read whether backend %d is there: %v", backend, err)
		}
		return sessions, sessions == 0
	})
	close(write.resume)
	if response := testwait.Receive(t, what+" to fail once it goes on", answered); response.Code < http.StatusInternalServerError {
		t.Errorf("%s answered %d %.400s after PostgreSQL ended its session, want a failure", what, response.Code, response.Body.String())
	}
	if after := f.accessRowsAndChanges(t, "PRIV"); after != rows {
		t.Errorf("%s left %s, want %s", what, after, rows)
	}
	if after := storetest.VisibilityStateOf(t, f.database, "PRIV"); !after.Equal(state) {
		t.Errorf("%s left PRIV's state row %+v, want %+v", what, after, state)
	}
	f.answerAlone(t, "a later write, with the freed lock", b, path, "PRIV")
}
