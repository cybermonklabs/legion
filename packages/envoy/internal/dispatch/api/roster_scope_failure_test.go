package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// The reproducer of the round-17 test of #12684 at 7547fec3: the read of which roster rows Bob may
// see failed at prepare, and a writer routed the issue just after the listing's separate read of
// whether any issue needed the roster. The listing answered 200 naming a holder whose current
// state Bob may not see, from the shared roster the failed read had left without a viewer filter.
// A failed read now answers the route_status listing with the error, before that second read,
// whether the issue is routed, unrouted, or routed by that writer.
func TestAFailedRosterScopeReadAndAConcurrentRouteNameNoHolder(t *testing.T) {
	t.Parallel()
	const id = "private-race-holder"
	const route = "role:private-race"
	const target = "/api/v1/issues?project=TEST&route_status=live&limit=10"
	database := storetest.Open(t)
	commit := storetest.NewCommitBetweenReads("and (i.route is not null or i.claimed_by->>'kind' = 'session')")
	listenerURL, _ := newFakeListener(t, nil, []map[string]any{{
		"session_id": id, "title": "Private holder", "projects": []string{"PRIV", "TEST"},
		"state": "live", "last_seen": time.Now().UnixMilli(), "roles": []string{"private-race"},
	}})
	traced, pool := storetest.ReopenedWithPool(t, database, withQueryTracer(commit))
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: traced, envoyURL: listenerURL})
	createTestProject(t, handler, "PRIV")
	key := routedIssueKey(t, handler, route)
	seedExec(t, database, "a holder Bob may name, whose projects include one he cannot see", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('private-race-holder', 'TEST') on conflict do nothing`)
	named := `"route_holder":"` + id + `"`
	listed := `"key":"` + key + `"`
	alice := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	bob := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
	if alice.Code != http.StatusOK || !strings.Contains(alice.Body.String(), named) ||
		bob.Code != http.StatusOK || strings.Contains(bob.Body.String(), listed) {
		t.Fatalf("with the scope read working: Alice %d %s; Bob %d %s; want the live holder for Alice and an empty page for Bob",
			alice.Code, alice.Body.String(), bob.Code, bob.Body.String())
	}

	seedExec(t, database, "the scope read fails at prepare", `drop function session_clause_visible(text, jsonb, boolean)`)
	pool.Reset()
	routeTo := func(value any) error {
		_, err := database.Pool.Exec(context.Background(), `update issues set route = $2 where key = $1`, key, value)
		return err
	}
	for _, c := range []struct {
		name       string
		route      any
		concurrent bool
	}{
		{"routed before the listing", route, false},
		{"unrouted", nil, false},
		{"routed by a writer after the listing's first read", nil, true},
	} {
		if err := routeTo(c.route); err != nil {
			t.Fatalf("%s: set the route: %v", c.name, err)
		}
		var writeErr error
		if c.concurrent {
			commit.Arm(func() { writeErr = routeTo(route) })
		}
		got := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
		body := got.Body.String()
		if c.concurrent {
			fired := commit.Fired()
			commit.Arm(nil)
			if writeErr != nil {
				t.Fatalf("%s: the writer failed: %v", c.name, writeErr)
			}
			t.Logf("%s: the writer committed between the listing's reads: %t", c.name, fired)
		}
		if got.Code != http.StatusInternalServerError || !strings.Contains(body, `"code":"`+apicode.InternalError.V1Name()+`"`) ||
			strings.Contains(body, id) || strings.Contains(body, listed) || strings.Contains(body, `"route_status"`) {
			t.Errorf("%s: Bob's route_status=live listing with the scope read failing answered %d %s; want %d %s naming no holder, issue or route",
				c.name, got.Code, body, http.StatusInternalServerError, apicode.InternalError.V1Name())
		}
	}
}

// withQueryTracer adds tracer to whatever tracer a reopened pool's connections already carry.
func withQueryTracer(tracer pgx.QueryTracer) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) {
		if config.ConnConfig.Tracer != nil {
			tracer = multitracer.New(config.ConnConfig.Tracer, tracer)
		}
		config.ConnConfig.Tracer = tracer
	}
}

// rosterScopeFault fails the viewer scope wherever it is read. A standalone read
// loses its search path. In a batch, only the roster statement gets an invalid
// viewer argument so the other statements can still answer.
type rosterScopeFault struct {
	armed atomic.Bool
	mu    sync.Mutex
	met   int
	err   error
}

type rosterScopeFaulted struct{}

type rosterBatchScopeFaulted struct{}

func (f *rosterScopeFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || !strings.Contains(data.SQL, rosterFieldVisibilityStatement) {
		return ctx
	}
	if _, err := conn.Exec(context.WithoutCancel(ctx), `select set_config('search_path', 'roster_scope_fault', false)`); err != nil {
		f.void(err)
		return ctx
	}
	return context.WithValue(ctx, rosterScopeFaulted{}, true)
}

func (f *rosterScopeFault) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(rosterScopeFaulted{}) == nil {
		return
	}
	if data.Err == nil {
		f.void(errors.New("the roster scope read succeeded with no search_path"))
	} else {
		f.mu.Lock()
		f.met++
		f.mu.Unlock()
	}
	if _, err := conn.Exec(context.Background(), `reset search_path`); err != nil {
		f.void(err)
	}
}

func (f *rosterScopeFault) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if !f.armed.Load() {
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL != routeRosterQuery || len(query.Arguments) < 2 {
			continue
		}
		if viewer, ok := query.Arguments[1].([]byte); ok && len(viewer) != 0 {
			query.Arguments = slices.Clone(query.Arguments)
			query.Arguments[1] = []byte("{")
			return context.WithValue(ctx, rosterBatchScopeFaulted{}, true)
		}
	}
	return ctx
}

func (*rosterScopeFault) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (f *rosterScopeFault) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if ctx.Value(rosterBatchScopeFaulted{}) == nil {
		return
	}
	var refused *pgconn.PgError
	if !errors.As(data.Err, &refused) || refused.Code != "22P02" {
		f.void(fmt.Errorf("the batched roster scope returned %v, want invalid JSON syntax", data.Err))
		return
	}
	f.mu.Lock()
	f.met++
	f.mu.Unlock()
}

func (f *rosterScopeFault) void(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = errors.Join(f.err, err)
}

func (f *rosterScopeFault) failures(t *testing.T) int {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		t.Fatalf("the roster scope fault itself failed: %v", f.err)
	}
	return f.met
}

// Every reader of the roster for a viewer meets the failed scope read in its answer, for a viewer
// who may see the holder (Alice) and one who may not (Bob). A display read names the route and the
// claim unknown and no holder; a listing a route_status filter decides, the Board's takeable
// filter and a subscriber list answer 500 with nothing from the roster; a claim refusal says
// nothing of how the holder is doing. A route_status listing answers 500 also where no issue it
// reads has a route or a session's claim (project QUIET), which 7547fec3 answered 200 with the page
// as if the roster had been read. Each row checks that its request met the failed read.
func TestARosterScopeReadErrorReachesEveryCallersAnswer(t *testing.T) {
	t.Parallel()
	const id = "ses-scope-fault"
	const role = "scope-fault-reviewer"
	fault := &rosterScopeFault{}
	database := storetest.Open(t)
	traced := storetest.Reopened(t, database, withQueryTracer(fault))
	listenerURL, listener := newFakeListener(t, nil, []map[string]any{{
		"session_id": id, "title": "Scope fault holder title", "projects": []string{"PRIV", "TEST"},
		"state": "suspended", "owner": testMarkOwner, "last_seen": time.Now().UnixMilli(), "roles": []string{role},
	}})
	listener.mu.Lock()
	listener.registry = true
	listener.mu.Unlock()
	var markReads int
	read := readTestMark(t, id, native.MarkStateStands)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store: traced, envoyURL: listenerURL, markOwners: marks.Owners{testMarkOwner: {}},
		readMark: func(ctx context.Context, owner, session string) (markstore.Reading, error) {
			markReads++
			return read(ctx, owner, session)
		},
	})
	createTestProject(t, handler, "PRIV")
	key := routedIssueKey(t, handler, "role:"+role)
	unclaimed := routedIssueKey(t, handler, "role:"+role)
	createTestProject(t, handler, "QUIET")
	quietIssue := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "QUIET", "title": "Quiet work", "force": true,
	}, "alice")
	if quietIssue.Code != http.StatusCreated {
		t.Fatalf("create an issue in QUIET: %d %s", quietIssue.Code, quietIssue.Body.String())
	}
	quiet := decodeBody[routedIssue](t, quietIssue).Key
	seedExec(t, database, "the holder acted in TEST, but PRIV is private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses-scope-fault', 'TEST') on conflict do nothing`)
	if claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody(id, id),
	}); claimed.Code != http.StatusOK {
		t.Fatalf("claim %s as %s: %d %s", key, id, claimed.Code, claimed.Body.String())
	}
	ask := openAskAs(t, handler, key, "ses-asker", "Is the review ready?")
	listener.mu.Lock()
	listener.interests[id] = []string{issueSubscriberBase(key) + ".>"}
	listener.mu.Unlock()

	holder := `"route_holder":"` + id + `"`
	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if body := detail.Body.String(); detail.Code != http.StatusOK || !strings.Contains(body, holder) ||
		!strings.Contains(body, `"holder_state":"suspended"`) || markReads != 1 {
		t.Fatalf("with the scope read working, Alice reads %d %s after %d mark reads; want the suspended holder", detail.Code, body, markReads)
	}

	type answer int
	const (
		unknownReach answer = iota
		refused
		withheldConflict
	)
	internal := `"code":"` + apicode.InternalError.V1Name() + `"`
	for _, row := range []struct {
		method, path, shows string
		body                any
		want                answer
		claim               bool
	}{
		{method: http.MethodGet, path: "/api/v1/issues/" + key, shows: `"key":"` + key + `"`, want: unknownReach, claim: true},
		{method: http.MethodGet, path: "/api/v2/issues/" + key + "?include=reach", shows: `"key":"` + key + `"`, want: unknownReach, claim: true},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST", shows: `"key":"` + key + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&limit=10", shows: `"key":"` + key + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v2/issues?project=TEST", shows: `"key":"` + key + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&route_status=unknown", shows: `"key":"` + key + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v1/inbox?project=TEST", shows: `"id":"` + ask + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v2/asks/" + ask + "?include=thread", shows: `"id":"` + ask + `"`, want: unknownReach},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&route_status=live&limit=10", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&route_status=holder_unresponsive&limit=10", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues?project=TEST&route_status=no_holder&limit=10", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=TEST&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=TEST&route_status=no_holder&sort=rank", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?key=" + key + "&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=TEST&changed_after=0&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=TEST&claim=takeable", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues/" + key + "/subscribers", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues/" + key + "/subscribers", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues?project=QUIET&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v1/issues?project=QUIET&route_status=live&limit=10", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=QUIET&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?key=" + quiet + "&route_status=live", want: refused},
		{method: http.MethodGet, path: "/api/v2/issues?project=QUIET&changed_after=0&route_status=live", want: refused},
		{method: http.MethodPost, path: "/api/v1/issues/" + key + "/claim", body: map[string]any{}, shows: id, want: withheldConflict},
		{method: http.MethodPut, path: "/api/v2/issues/" + key + "/claim", body: map[string]any{}, shows: id, want: withheldConflict},
	} {
		for _, login := range []string{"alice", "bob"} {
			before := fault.failures(t)
			marksBefore := markReads
			fault.armed.Store(true)
			response := dispatchRequest(t, handler, row.method, row.path, row.body, login)
			fault.armed.Store(false)
			body := response.Body.String()
			if row.method == http.MethodGet && markReads != marksBefore {
				t.Errorf("%s (%s): read a suspension mark after the viewer scope failed", row.path, login)
			}
			if fault.failures(t) == before {
				t.Errorf("%s %s (%s): the request never read the roster's scope, so it shows nothing about a failed read: %d %s",
					row.method, row.path, login, response.Code, body)
				continue
			}
			switch row.want {
			case unknownReach:
				if response.Code != http.StatusOK || !strings.Contains(body, row.shows) || !strings.Contains(body, `"route_status":"unknown"`) ||
					strings.Contains(body, holder) || strings.Contains(body, `"route_status":"holder_unresponsive"`) ||
					row.claim && (!strings.Contains(body, `"holder_state":"unknown"`) || strings.Contains(body, `"holder_state":"suspended"`)) {
					t.Errorf("%s %s (%s) with the scope read failing: %d %s; want 200 with %s, its route unknown and no holder",
						row.method, row.path, login, response.Code, body, row.shows)
				}
			case refused:
				if response.Code != http.StatusInternalServerError || !strings.Contains(body, internal) || strings.Contains(body, id) ||
					strings.Contains(body, key) || strings.Contains(body, unclaimed) || strings.Contains(body, quiet) || strings.Contains(body, "route_status") {
					t.Errorf("%s %s (%s) with the scope read failing: %d %s; want %d %s naming no holder, issue or route",
						row.method, row.path, login, response.Code, body, http.StatusInternalServerError, internal)
				}
			case withheldConflict:
				if response.Code != http.StatusConflict || !strings.Contains(body, row.shows) {
					t.Errorf("%s %s (%s) with the scope read failing: %d %s; want 409 naming the holder",
						row.method, row.path, login, response.Code, body)
					continue
				}
				for _, word := range []string{"running", "unresponsive", "suspended", "Scope fault holder title"} {
					if strings.Contains(body, word) {
						t.Errorf("%s %s (%s) with the scope read failing: %s; want no word of the holder's state, read %q",
							row.method, row.path, login, body, word)
					}
				}
			}
		}
	}
}
