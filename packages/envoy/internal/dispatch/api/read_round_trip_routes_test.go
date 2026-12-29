package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	liveRouteMember    = `"route_status":"live"`
	projectInboxForm   = "project=RINB"
	projectAskListForm = "project=RINB&state=open&include=thread"
)

type routedRoundTripRead struct{ pattern, query string }

var (
	routedAskReads = []routedRoundTripRead{
		{singleAskRoute, ""},
		{v2AskRoute, "include=thread"},
		{issueAsksRoute, "thread=1"},
		{v2IssueAsksRoute, "include=thread"},
	}
	routedListReads = []routedRoundTripRead{
		{inboxRoute, projectInboxForm},
		{v2AsksRoute, projectAskListForm},
	}
)

func newRoundTripListener(t *testing.T, onList func()) *httptest.Server {
	t.Helper()
	const session = `{"session_id":"s1","title":"round-trip listener","state":"live","capabilities":["steer","btw","aside"]}`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions":
			if onList != nil {
				onList()
			}
			_, _ = w.Write([]byte("[" + session + "]"))
		case "/v1/registry/s1":
			writeSessionRecord(t, w, "["+session+"]", "s1")
		case "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"round-trip-delivery","recipient":"s1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func storeFreshRouteRoster(t *testing.T, database *store.Store, listenerURL string) http.Handler {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour, envoyURL: listenerURL})
	served.rosters.ttl = time.Hour
	roundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
	var fresh bool
	if err := database.Pool.QueryRow(t.Context(), `select answered and expires_at > now() + interval '30 minutes' from route_roster`).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("the stored listener answer is fresh: %t, %v", fresh, err)
	}
	return handler
}

func roundTripRowOf(t *testing.T, pattern, query string) roundTripRoute {
	t.Helper()
	at := slices.IndexFunc(roundTripRoutes, func(row roundTripRoute) bool { return row.pattern == pattern && row.query == query })
	if at < 0 {
		t.Fatalf("no round-trip row reads %s?%s", pattern, query)
	}
	return roundTripRoutes[at]
}

func withRouteLookup(stages []readStage) []readStage {
	routed := slices.Clone(stages)
	for i, stage := range routed {
		if slices.Contains(stage, "scopedCommentSideTablesQuery") {
			routed[i] = slices.Concat(stage, readStage{"routeRosterQuery"})
		}
	}
	return routed
}

func routeIssue(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	routed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": "session:s1"}, "alice")
	requireRoundTripSeedResponse(t, routed, http.StatusOK, "route "+key)
}

func replaceOneListedAskWithARoutedOne(t *testing.T, handler http.Handler) {
	t.Helper()
	listed := roundTripSeedRead[[]inboxAsk](t, handler, "/api/v1/inbox?"+projectInboxForm)
	resolved := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+listed[len(listed)-1].ID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Makes room for a routed ask.", "actor": sessionActor(),
	})
	requireRoundTripSeedResponse(t, resolved, http.StatusOK, "resolve a listed ask")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RINB", "title": "One routed issue", "force": true,
	}, "alice")
	requireRoundTripSeedResponse(t, created, http.StatusCreated, "create the routed issue")
	key := decodeBody[model.Issue](t, created).Key
	routeIssue(t, handler, key)
	ask := createAnswerListAsk(t, handler, key, "The one routed question?")
	for _, body := range []string{"First reply.", "Second reply."} {
		sessionComment(t, handler, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body, "ask_id": ask.ID})
	}
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReadsThatAnswerARouteSendOneCountWithAndWithoutOne(t *testing.T) {
	testRoutedRoundTrips(t, false, routedAskReads, routedListReads)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsThatAnswerARouteSendOneCountWithAndWithoutOneAtACut(t *testing.T) {
	testRoutedRoundTrips(t, true, routedAskReads, nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheListsThatAnswerARouteSendOneCountWithAndWithoutOneAtACut(t *testing.T) {
	testRoutedRoundTrips(t, true, nil, routedListReads)
}

func testRoutedRoundTrips(t *testing.T, atCut bool, asks, lists []routedRoundTripRead) {
	t.Helper()
	reads := slices.Concat(asks, lists)
	table := roundTripTable(t, atCut)
	when := "present"
	if atCut {
		when = "cut"
	}
	listener := newRoundTripListener(t, nil)
	counts := map[string]readCounts{}
	const unrouted, routed = "a listener, no route", "a listener, a route"
	label := func(row roundTripRoute, state string) string { return row.label() + " (" + state + ")" }
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, corpus := openRoundTripCorpus(t, n)
			seed, _, _ := newTestServer(t, testServerOptions{store: database, settle: time.Hour})
			storeFreshRouteRoster(t, database, listener.URL)
			rig := newReadWireRig(t, database, 2, testServerOptions{envoyURL: listener.URL})
			first, second := rig.acquire(t), rig.acquire(t)
			first.Release()
			second.Release()
			measure := func(name, state string, reads []routedRoundTripRead, holds func(live int) bool) {
				t.Run(name, func(t *testing.T) {
					cut := databaseCut(t, database)
					names, descriptions := roundTripStatementNames(t, cut)
					for _, read := range reads {
						row := roundTripRowOf(t, read.pattern, read.query)
						t.Run(row.label(), func(t *testing.T) {
							target := row.target(corpus)
							stages, status, code := row.expected(when)
							if atCut {
								target = withAsOf(t, target, cut)
							} else if state == routed {
								stages = withRouteLookup(stages)
							}
							body := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, rig.login).Body.String()
							live := strings.Count(body, liveRouteMember)
							if atCut && live != 0 || !atCut && !holds(live) {
								t.Fatalf("%s answers %d live routes: %.400s", target, live, body)
							}
							runRoundTripRead(t, rig, table, row, label(row, state), sightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
						})
					}
				})
			}
			measure("no ask is routed", unrouted, reads, func(live int) bool { return live == 0 })
			if n > 1 {
				replaceOneListedAskWithARoutedOne(t, seed)
				if len(lists) > 0 {
					measure("one ask is routed", routed, lists, func(live int) bool { return live == 1 })
				}
			}
			routeIssue(t, seed, corpus.issue)
			routeIssue(t, seed, roundTripSeedOf(t, n).heavy)
			measure("every ask is routed", routed, reads, func(live int) bool { return live > 0 })
		})
	}
	for _, read := range reads {
		row := roundTripRowOf(t, read.pattern, read.query)
		for lane := 1; lane <= 2; lane++ {
			without, with := counts[fmt.Sprintf("%s (connection %d)", label(row, unrouted), lane)], counts[fmt.Sprintf("%s (connection %d)", label(row, routed), lane)]
			if without.exchanges != with.exchanges {
				t.Errorf("%s: %d round trips without a route, %d with one", row.label(), without.roundTrips(), with.roundTrips())
			}
		}
	}
}

type routedLists struct {
	database            *store.Store
	served, noListener  http.Handler
	server              *server
	listenerURL         string
	listings, inSession atomic.Int32
	ask, reply          string
}

var routedListTargets = []string{"/api/v1/inbox?project=TEST", "/api/v2/asks?project=TEST&state=open&include=thread"}

func newRoutedLists(t *testing.T) *routedLists {
	t.Helper()
	lists := new(routedLists)
	noListener, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	lists.noListener, lists.database = noListener, database
	listener := newRoundTripListener(t, func() {
		var open int32
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select count(*) from pg_stat_activity
			where datname = current_database() and state like 'idle in transaction%' and query like '%route_roster%'
		`).Scan(&open); err != nil {
			t.Errorf("read the open transactions: %v", err)
		}
		lists.listings.Add(1)
		lists.inSession.Add(open)
	})
	routed := routedIssueKey(t, noListener, "session:s1")
	lists.ask = openAskAs(t, noListener, routed, "s1", "Routed question?")
	lists.reply = sessionComment(t, noListener, "/api/v1/issues/"+routed+"/comments", map[string]any{"body": "A reply.", "ask_id": lists.ask}).ID
	storeFreshRouteRoster(t, database, listener.URL)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour, envoyURL: listener.URL})
	testwait.Receive(t, "the server's boot mark", served.bootMark)
	lists.served, lists.server, lists.listenerURL = handler, served, listener.URL
	return lists
}

func (l *routedLists) read(t *testing.T, handler http.Handler, target string) any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	requireRoundTripSeedResponse(t, response, http.StatusOK, "read "+target)
	if !strings.Contains(response.Body.String(), `"route":"session:s1"`) {
		t.Fatalf("%s lists no routed ask: %s", target, response.Body.String())
	}
	answer := decodeBody[any](t, response)
	if list, ok := answer.(map[string]any); ok {
		delete(list, "as_of")
	}
	return answer
}

func TestAFailedRouteLookupLeavesTheRoutesOfTheAskListsUnknown(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name       string
		readsAgain bool
		statements []string
	}{
		{"the stored answer cannot be read", true, []string{`alter table route_roster rename to route_roster_unreadable`}},
		{"the connection ends at the lookup", false, []string{
			`alter table route_roster rename to route_roster_stored`,
			`create function end_this_connection() returns boolean language plpgsql volatile as $$
			begin
				perform pg_terminate_backend(pg_backend_pid());
				perform pg_sleep(60);
				return true;
			end $$`,
			`create view route_roster as select * from route_roster_stored where end_this_connection()`,
		}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			lists := newRoutedLists(t)
			for _, target := range routedListTargets {
				if body := dispatchRequest(t, lists.served, http.MethodGet, target, nil, "alice").Body.String(); !strings.Contains(body, liveRouteMember) {
					t.Fatalf("%s answers no live route before the failure: %s", target, body)
				}
			}
			for _, statement := range failure.statements {
				if _, err := lists.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			for _, target := range slices.Repeat(routedListTargets, 2) {
				if got, want := lists.read(t, lists.served, target), lists.read(t, lists.noListener, target); !reflect.DeepEqual(got, want) {
					t.Errorf("%s with a failed lookup answers\n%v\nwant every route unknown and each other member as without a listener:\n%v", target, got, want)
				}
			}
			snapshot := &heldSnapshot{}
			unprepared, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: lists.database, settle: time.Hour, envoyURL: lists.listenerURL, tracer: snapshot})
			for index, target := range routedListTargets {
				want := lists.read(t, lists.noListener, target)
				snapshot.act = func() {
					edited := sessionRequest(t, lists.noListener, http.MethodPatch, "/api/v1/comments/"+lists.reply, map[string]any{
						"body": fmt.Sprintf("[reader](dispatch://agent/reader-%d) please look.", index), "actor": sessionActor(),
					})
					requireRoundTripSeedResponse(t, edited, http.StatusOK, "edit the reply")
				}
				snapshot.armed.Store(true)
				got := lists.read(t, unprepared, target)
				if snapshot.armed.Load() {
					t.Fatalf("%s never read its rows in a batch, so the reply was not edited behind its snapshot", target)
				}
				if failure.readsAgain {
					want = lists.read(t, lists.noListener, target)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s with a failed lookup and a reply edited behind its snapshot answers\n%v\nwant one snapshot of the reply (read after the edit: %t):\n%v", target, got, failure.readsAgain, want)
				}
			}
		})
	}
}

func TestAFailedStatementOfTheReplyStageFailsTheRead(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name       string
		replies    bool
		statements []string
	}{
		{"PostgreSQL refuses to prepare it", true, []string{
			`alter table comment_deliveries rename to comment_deliveries_unreadable`,
		}},
		{"it fails as it runs and no ask has a reply", false, []string{
			`update comments set ask_id = null, turn = null`,
			`alter table comment_deliveries rename to comment_deliveries_unreadable`,
			`create function fail_this_statement() returns boolean language plpgsql immutable as $$
			begin
				raise exception 'this statement fails as it runs';
			end $$`,
			`create view comment_deliveries as select * from comment_deliveries_unreadable where fail_this_statement()`,
		}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			lists := newRoutedLists(t)
			for _, statement := range failure.statements {
				if _, err := lists.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			targets := routedListTargets
			if failure.replies {
				targets = append(slices.Clone(targets), "/api/v1/asks/"+lists.ask, "/api/v1/comments/"+lists.reply)
			}
			for _, target := range targets {
				response := dispatchRequest(t, lists.served, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusInternalServerError {
					t.Errorf("%s with no readable deliveries answers %d, want 500: %s", target, response.Code, response.Body.String())
				}
				testwait.Until(t, "the failed read to give its connection back", func() (int32, bool) {
					acquired := lists.database.Pool.Stat().AcquiredConns()
					return acquired, acquired == 0
				})
			}
		})
	}
}

func TestTheAskListsCallTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	lists := newRoutedLists(t)
	for _, target := range routedListTargets {
		if _, err := lists.database.Pool.Exec(t.Context(), `update route_roster set expires_at = now() - interval '1 hour'`); err != nil {
			t.Fatal(err)
		}
		before := lists.listings.Load()
		body := dispatchRequest(t, lists.served, http.MethodGet, target, nil, "alice").Body.String()
		if !strings.Contains(body, liveRouteMember) || lists.listings.Load() != before+1 {
			t.Errorf("%s with a stale stored answer listed the sessions %d times, want once and a live route: %s", target, lists.listings.Load()-before, body)
		}
		testwait.Returns(t, "the storage of the listener's answer to end", lists.server.readWorkers.Wait)
	}
	if open := lists.inSession.Load(); open != 0 {
		t.Errorf("the listener was called with %d transactions open", open)
	}
}
