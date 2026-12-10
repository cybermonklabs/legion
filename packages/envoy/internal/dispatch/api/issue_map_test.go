package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type issueMapFixture struct {
	handler  http.Handler
	database *store.Store
	keys     map[string]string
}

func newIssueMapFixture(t *testing.T) issueMapFixture {
	t.Helper()
	return newIssueMapFixtureWithOptions(t, testServerOptions{})
}

func newIssueMapFixtureWithOptions(t *testing.T, options testServerOptions) issueMapFixture {
	t.Helper()
	handler, database, _ := newTestServer(t, options)
	fixture := issueMapFixture{handler: handler, database: database, keys: map[string]string{}}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "MAP", "name": "Maps"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	return fixture
}

func (f issueMapFixture) create(t *testing.T, name, parent, status string) string {
	t.Helper()
	body := map[string]any{"project": "MAP", "title": name, "force": true}
	if parent != "" {
		body["parent"] = f.keys[parent]
	}
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", name, response.Code, response.Body.String())
	}
	key := decodeBody[model.Issue](t, response).Key
	f.keys[name] = key
	if status != "" {
		f.patch(t, name, map[string]any{"status": status})
	}
	return key
}

func (f issueMapFixture) patch(t *testing.T, name string, body map[string]any) {
	t.Helper()
	response := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.keys[name], body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch %s: %d %s", name, response.Code, response.Body.String())
	}
}

func (f issueMapFixture) waitOn(t *testing.T, name, target string) {
	t.Helper()
	f.patch(t, name, map[string]any{"blocked_by": []string{f.keys[target]}})
}

func seedIssueMap(t *testing.T) issueMapFixture {
	t.Helper()
	f := newIssueMapFixture(t)
	for _, node := range []struct{ name, parent, status string }{
		{"R", "", ""}, {"A", "R", "todo"}, {"B", "R", "in_progress"}, {"C", "R", "backlog"},
		{"B1", "B", "done"}, {"B2", "B", "in_progress"}, {"B2a", "B2", ""}, {"C1", "C", "todo"}, {"X", "", "todo"},
	} {
		f.create(t, node.name, node.parent, node.status)
	}
	f.waitOn(t, "B2", "B1")
	f.waitOn(t, "C1", "B2a")
	f.waitOn(t, "A", "X")
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.keys["B"]+"/claim", map[string]any{}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("claim B: %d %s", response.Code, response.Body.String())
	}
	return f
}

func readIssueMap(t *testing.T, handler http.Handler, version, key string) issueMapResponse {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, version+"/issues/"+key+"/map", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read map: %d %s", response.Code, response.Body.String())
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &object); err != nil {
		t.Fatal(err)
	}
	if len(object) != 3 && len(object) != 4 {
		t.Fatalf("map has unexpected members: %s", response.Body.String())
	}
	for _, name := range []string{"lanes", "arrows", "outside"} {
		if len(object[name]) == 0 || string(object[name]) == "null" {
			t.Errorf("map omits list %s: %s", name, response.Body.String())
		}
	}
	return decodeBody[issueMapResponse](t, response)
}

func issueMapCards(answer issueMapResponse) map[string]issueMapCard {
	cards := map[string]issueMapCard{}
	for _, lane := range answer.Lanes {
		if lane.Head != nil {
			cards[lane.Head.Key] = issueMapCard{issueMapHead: *lane.Head}
		}
		for _, card := range lane.Cards {
			cards[card.Key] = card
		}
	}
	return cards
}

type mapBlockedResponseWriter struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release <-chan struct{}
}

func (w *mapBlockedResponseWriter) Write(body []byte) (int, error) {
	select {
	case w.writing <- struct{}{}:
	default:
	}
	<-w.release
	return w.ResponseRecorder.Write(body)
}

type mapReadTransactionKey struct{}
type mapReadTransactionState struct{ began, ended bool }
type mapReadTransactionTracer struct{}

func (mapReadTransactionTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// Only this request's transaction counts; background work can borrow the same pool meanwhile.
func (mapReadTransactionTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	state, ok := ctx.Value(mapReadTransactionKey{}).(*mapReadTransactionState)
	if !ok {
		return
	}
	switch conn.PgConn().TxStatus() {
	case 'T', 'E':
		state.began = true
	case 'I':
		if state.began {
			state.ended = true
		}
	}
}

// Deferring the read transaction until the handler returns holds the only request connection
// while a slow reader blocks the response, even though every database read has finished.
func TestIssueMapReleasesConnectionBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, test := range []struct {
			name      string
			cards     int
			walkLimit int
			missing   bool
			status    int
		}{
			{name: "map", cards: 1, status: http.StatusOK},
			{name: "empty", status: http.StatusOK},
			{name: "card bound", cards: 201, status: http.StatusOK},
			{name: "walk bound", cards: 3, walkLimit: 2, status: http.StatusUnprocessableEntity},
			{name: "missing", missing: true, status: http.StatusNotFound},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				database := storetest.SingleConnection(t, storetest.Open(t))
				f := newIssueMapFixtureWithOptions(t, testServerOptions{
					store: database, tracer: mapReadTransactionTracer{}, issueMapWalkLimit: test.walkLimit,
				})
				if size := f.database.Pool.Config().MaxConns; size != 1 {
					t.Fatalf("the request pool has %d connections, want 1", size)
				}
				root := f.create(t, "R", "", "")
				seedIssueMapCards(t, f, root, test.cards)
				if test.cards == 1 {
					f.keys["child"] = "MAP-1000"
					f.create(t, "X", "", "")
					f.patch(t, "R", map[string]any{"priority": 1})
					f.waitOn(t, "child", "X")
				}
				key := root
				if test.missing {
					key = "MAP-999"
				}
				release := make(chan struct{})
				response := &mapBlockedResponseWriter{
					ResponseRecorder: httptest.NewRecorder(),
					writing:          make(chan struct{}, 1),
					release:          release,
				}
				request := newDispatchRequest(t, http.MethodGet, version+"/issues/"+key+"/map", nil, "alice")
				state := &mapReadTransactionState{}
				request = request.WithContext(context.WithValue(request.Context(), mapReadTransactionKey{}, state))
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					f.handler.ServeHTTP(response, request)
				}()
				defer func() {
					close(release)
					testwait.Receive(t, "the blocked map response to finish", finished)
				}()
				testwait.Receive(t, "the map response to start writing", response.writing)
				if response.Code != test.status {
					t.Fatalf("map response status = %d, want %d", response.Code, test.status)
				}
				if !state.began || !state.ended {
					t.Fatalf("map read transaction at the blocked write: began=%t ended=%t, want both true", state.began, state.ended)
				}
				other := newDispatchRequest(t, http.MethodGet, version+"/issues/"+root, nil, "alice")
				other = other.WithContext(testwait.Context(t))
				answer := httptest.NewRecorder()
				f.handler.ServeHTTP(answer, other)
				if answer.Code != http.StatusOK {
					t.Fatalf("another request while the map write is blocked: %d %s", answer.Code, answer.Body.String())
				}
			})
		}
	}
}

// Missing the recursive descendants or lifting only drawn endpoints loses B2 -> C1.
func TestIssueMapAnswersTheSeed(t *testing.T) {
	t.Parallel()
	f := seedIssueMap(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			response := dispatchRequest(t, f.handler, http.MethodGet, version+"/issues/"+f.keys["R"]+"/map", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read seed map: %d %s", response.Code, response.Body.String())
			}
			if err := issueMapSeedJSONKeys(response.Body.Bytes(), f.keys["B"]); err != nil {
				t.Fatal(err)
			}
			answer := decodeBody[issueMapResponse](t, response)
			if len(answer.Lanes) != 3 {
				t.Fatalf("lanes=%+v", answer.Lanes)
			}
			first, b, c := answer.Lanes[0], answer.Lanes[1], answer.Lanes[2]
			if first.Head != nil || len(first.Cards) != 1 || first.Cards[0].Key != f.keys["A"] {
				t.Errorf("first lane=%+v", first)
			}
			if b.Head == nil || b.Head.Key != f.keys["B"] || c.Head == nil || c.Head.Key != f.keys["C"] {
				t.Fatalf("heads: B=%+v C=%+v", b.Head, c.Head)
			}
			if len(b.Cards) != 2 || b.Cards[0].Key != f.keys["B1"] || b.Cards[1].Key != f.keys["B2"] || b.Cards[0].Column != 0 || b.Cards[1].Column != 1 {
				t.Errorf("B cards=%+v", b.Cards)
			}
			if len(c.Cards) != 1 || c.Cards[0].Key != f.keys["C1"] || c.Cards[0].Column != 0 {
				t.Errorf("C cards=%+v", c.Cards)
			}
			want := []issueMapArrow{{From: f.keys["B1"], To: f.keys["B2"], Links: 1}, {From: f.keys["B2"], To: f.keys["C1"], Links: 1}}
			if !reflect.DeepEqual(answer.Arrows, want) {
				t.Errorf("arrows=%+v want=%+v", answer.Arrows, want)
			}
			outside := []issueMapOutside{{Key: f.keys["X"], Title: "X", Status: "todo", WaitedOnBy: []string{f.keys["A"]}}}
			if !reflect.DeepEqual(answer.Outside, outside) {
				t.Errorf("outside=%+v want=%+v", answer.Outside, outside)
			}
			cards := issueMapCards(answer)
			if len(cards) != 6 || cards[f.keys["B"]].SubtreeDone != 1 || cards[f.keys["B"]].SubtreeTotal != 4 {
				t.Errorf("drawn cards=%+v", cards)
			}
			if cards[f.keys["B"]].Claim == nil || cards[f.keys["B"]].Claim.Actor.ID != "alice" {
				t.Errorf("B claim=%+v", cards[f.keys["B"]].Claim)
			}
			for name, status := range map[string]string{"A": "todo", "B": "in_progress", "C": "backlog", "B1": "done", "B2": "in_progress", "C1": "todo"} {
				if card := cards[f.keys[name]]; card.Title != name || card.Status != status {
					t.Errorf("%s card=%+v", name, card)
				}
			}
			if answer.TooMany != nil {
				t.Errorf("too_many=%+v", answer.TooMany)
			}
			empty := readIssueMap(t, f.handler, version, f.keys["X"])
			if len(empty.Lanes)+len(empty.Arrows)+len(empty.Outside) != 0 || empty.TooMany != nil {
				t.Errorf("leaf map=%+v", empty)
			}
		})
	}
}

// Counting only open descendants, or excluding a closed card's open child, disagrees with children.
func TestIssueMapCountsMatchTheChildrenRead(t *testing.T) {
	t.Parallel()
	f := seedIssueMap(t)
	f.create(t, "B1a", "B1", "todo")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			cards := issueMapCards(readIssueMap(t, f.handler, version, f.keys["R"]))
			checked := 0
			for _, parent := range []string{"R", "B", "C"} {
				for _, child := range readIssueChildren(t, f.handler, f.keys[parent]) {
					card, ok := cards[child.Key]
					if !ok {
						t.Fatalf("map misses child %s", child.Key)
					}
					if card.SubtreeDone != child.SubtreeDone || card.SubtreeTotal != child.SubtreeTotal || !card.ActiveAt.Equal(child.ActiveAt) || !reflect.DeepEqual(card.Claim, child.Claim) {
						t.Errorf("card=%+v child=%+v", card, child)
					}
					checked++
				}
			}
			if checked != 6 {
				t.Fatalf("compared %d cards, want 6", checked)
			}
			if card := cards[f.keys["B1"]]; card.Status != "done" || card.SubtreeTotal != 2 || card.SubtreeDone != 1 {
				t.Errorf("done card with open child=%+v", card)
			}
		})
	}
}

// Resolving only an issue's own priority misses the nearest priority above it.
func TestIssueMapResolvedPriority(t *testing.T) {
	t.Parallel()
	f := seedIssueMap(t)
	f.patch(t, "R", map[string]any{"priority": 2})
	f.patch(t, "B", map[string]any{"priority": 1})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			cards := issueMapCards(readIssueMap(t, f.handler, version, f.keys["R"]))
			if len(cards) != 6 {
				t.Fatalf("cards=%d", len(cards))
			}
			for key, card := range cards {
				response := dispatchRequest(t, f.handler, http.MethodGet, version+"/issues/"+key, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("read %s: %d %s", key, response.Code, response.Body.String())
				}
				issue := decodeBody[model.Issue](t, response)
				if !reflect.DeepEqual(card.Priority, issue.Priority) || !reflect.DeepEqual(card.ResolvedPriority, issue.ResolvedPriority) || !reflect.DeepEqual(card.PriorityFrom, issue.PriorityFrom) {
					t.Errorf("%s priorities own=%v resolved=%v from=%v; issue own=%v resolved=%v from=%v", key, card.Priority, card.ResolvedPriority, card.PriorityFrom, issue.Priority, issue.ResolvedPriority, issue.PriorityFrom)
				}
			}
			if p := cards[f.keys["B2"]].ResolvedPriority; p == nil || *p != 1 {
				t.Errorf("B2 resolved=%v want 1", p)
			}
			if p := cards[f.keys["A"]].ResolvedPriority; p == nil || *p != 2 {
				t.Errorf("A resolved=%v want 2", p)
			}
			for name, source := range map[string]string{"B2": "B", "A": "R"} {
				if from := cards[f.keys[name]].PriorityFrom; from == nil || *from != f.keys[source] {
					t.Errorf("%s priority_from=%v want %s", name, from, f.keys[source])
				}
			}
		})
	}
}

// Opposing lifted waits and a three-card loop must retain every arrow and form one group.
func TestIssueMapLoops(t *testing.T) {
	t.Parallel()
	for _, withT := range []bool{false, true} {
		t.Run(fmt.Sprintf("dependent=%t", withT), func(t *testing.T) {
			f := newIssueMapFixture(t)
			for _, node := range [][2]string{{"R2", ""}, {"L", "R2"}, {"P", "L"}, {"Q", "L"}, {"S", "L"}, {"p1", "P"}, {"p2", "P"}, {"q1", "Q"}, {"q2", "Q"}, {"s1", "S"}, {"s2", "S"}} {
				f.create(t, node[0], node[1], "")
			}
			f.waitOn(t, "p1", "q1")
			f.patch(t, "q2", map[string]any{"blocked_by": []string{f.keys["s1"], f.keys["p1"]}})
			f.waitOn(t, "s2", "p2")
			if withT {
				f.create(t, "T", "L", "")
				f.waitOn(t, "T", "q1")
			}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				t.Run(version, func(t *testing.T) {
					answer := readIssueMap(t, f.handler, version, f.keys["R2"])
					want := []issueMapArrow{{From: f.keys["P"], To: f.keys["Q"], Links: 1}, {From: f.keys["P"], To: f.keys["S"], Links: 1}, {From: f.keys["Q"], To: f.keys["P"], Links: 1}, {From: f.keys["S"], To: f.keys["Q"], Links: 1}}
					if withT {
						want = append(want, issueMapArrow{From: f.keys["Q"], To: f.keys["T"], Links: 1})
					}
					slices.SortFunc(want, func(a, b issueMapArrow) int {
						return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
					})
					if !reflect.DeepEqual(answer.Arrows, want) {
						t.Errorf("arrows=%+v want=%+v", answer.Arrows, want)
					}
					if len(answer.Lanes) != 1 || answer.Lanes[0].Head == nil || answer.Lanes[0].Head.Key != f.keys["L"] {
						t.Fatalf("lanes=%+v", answer.Lanes)
					}
					cards := issueMapCards(answer)
					for _, name := range []string{"P", "Q", "S"} {
						card := cards[f.keys[name]]
						var group []string
						for _, other := range []string{"P", "Q", "S"} {
							if name != other {
								group = append(group, f.keys[other])
							}
						}
						slices.Sort(group)
						if card.Column != 0 || !slices.Equal(card.Group, group) {
							t.Errorf("%s card=%+v want group=%v column=0", name, card, group)
						}
					}
					if withT {
						card := cards[f.keys["T"]]
						if card.Column != 1 || len(card.Group) != 0 {
							t.Errorf("dependent card=%+v", card)
						}
					}
				})
			}
		})
	}
}

func seedIssueMapCards(t *testing.T, f issueMapFixture, root string, count int) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'MAP-' || n, 'MAP', n, 'Card ' || n, $1, '{"kind":"user","id":"alice"}', lpad(n::text,8,'0')
		from generate_series(1000, 999 + $2::int) n`, root, count); err != nil {
		t.Fatalf("seed %d cards: %v", count, err)
	}
}

// Rejecting 200 or leaving lane heads out of the 201-card count breaks the drawing bound.
func TestIssueMapTooManyCards(t *testing.T) {
	t.Parallel()
	f := newIssueMapFixture(t)
	root := f.create(t, "R", "", "")
	seedIssueMapCards(t, f, root, 200)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := readIssueMap(t, f.handler, version, root)
		if answer.TooMany != nil || len(issueMapCards(answer)) != 200 {
			t.Fatalf("200 cards: too_many=%+v cards=%d", answer.TooMany, len(issueMapCards(answer)))
		}
	}
	// Turn one of the 200 children into a lane head, then add its grandchild as card 201.
	if _, err := f.database.Pool.Exec(context.Background(), `insert into issues (key,project_key,number,title,parent_key,created_by,rank)
		values ('MAP-1200','MAP',1200,'Card 201','MAP-1000','{"kind":"user","id":"alice"}','Z')`); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := readIssueMap(t, f.handler, version, root)
		if answer.TooMany == nil || answer.TooMany.Cards != 201 || len(answer.Lanes)+len(answer.Arrows)+len(answer.Outside) != 0 {
			t.Errorf("201 cards: %+v", answer)
		}
	}
}

func TestIssueMapUnknownIssue(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, handler, http.MethodGet, version+"/issues/NOPE-404/map", nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("missing map: %d %s", response.Code, response.Body.String())
		}
		if answer := decodeBody[errorBody](t, response); answer.Code != "ISSUE_NOT_FOUND" {
			t.Errorf("missing map code=%s", answer.Code)
		}
	}
}

// The same server field bounds a walk at exactly the limit and stops it at limit plus one.
func TestIssueMapWalkBound(t *testing.T) {
	t.Parallel()
	f := newIssueMapFixtureWithOptions(t, testServerOptions{issueMapWalkLimit: 3})
	root := f.create(t, "R", "", "")
	seedIssueMapCards(t, f, root, 3)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		if cards := issueMapCards(readIssueMap(t, f.handler, version, root)); len(cards) != 3 {
			t.Errorf("at the walk bound: cards=%d want 3", len(cards))
		}
	}
	if _, err := f.database.Pool.Exec(context.Background(), `insert into issues (key,project_key,number,title,parent_key,created_by,rank)
		select 'MAP-' || n, 'MAP', n, 'Extra card', $1, '{"kind":"user","id":"alice"}', lpad(n::text,8,'0')
		from generate_series(1003, 1005) n`, root); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, f.handler, http.MethodGet, version+"/issues/"+root+"/map", nil, "alice")
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("over the walk bound: %d %s", response.Code, response.Body.String())
		}
		answer := decodeBody[issueMapTooLarge](t, response)
		if answer.Code != "MAP_TOO_LARGE" || answer.Found != 4 || answer.Limit != 3 || answer.Error == "" {
			t.Errorf("bounded refusal=%+v want MAP_TOO_LARGE found=4 limit=3", answer)
		}
	}
}

// issueMapWalkPlanSettings turn hash and merge joins off beside sequential scans, so the plan is
// the one the walk's own predicates admit rather than one a table of a few issues makes cheaper:
// under the issues table's fillfactor of 80 the fixture prices a hash join over the whole of
// issues_parent_key below a walk keyed by each parent.
var issueMapWalkPlanSettings = []string{
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
}

func TestIssueMapWalksThroughTheParentIndex(t *testing.T) {
	t.Parallel()
	f := seedIssueMap(t)
	ctx := context.Background()
	// An unconditioned scan must be visible to the probe before its clean result is trusted.
	control := explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, `select key from issues`, issueMapWalkPlanSettings)
	if len(explaintest.ScansWithoutIndexCond(t, control)) == 0 {
		t.Fatalf("index probe missed an unconditioned issues scan:\n%s", control)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, issueMapWalkStatement, issueMapWalkPlanSettings,
		f.keys["R"], 10001)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("map walk reads without an index condition: %v\n%s", unkeyed, plan)
	}
	explaintest.NewIndexKeys(f.database.Pool).RequireIndexKeyed(t, plan,
		explaintest.AnyIndex, "the map walk", explaintest.CondOptional)
	walked := false
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == "issues_parent_key" {
			walked = true
		} else if scan.Index == "issues_pkey" {
			t.Errorf("map walk reads an issue twice through %s:\n%s", scan, plan)
		}
	}
	if !walked {
		t.Errorf("map walk never reads issues_parent_key:\n%s", plan)
	}
}

// issueMapWalkPinnedStatistics state the statistics ANALYZE leaves after the fixture's first
// three issues, R, A and B, two of them with a parent: reltuples 3 for issues and 2 for
// issues_parent_key. The planner reads a relation's rows as its reltuples over its relpages times
// the pages it holds on disk (table_block_relation_estimate_size), so each relpages is stated as
// the relation's pages on disk and the planner reads exactly those counts. Under them and
// issueMapWalkPlanSettings, a walk the planner may flatten reads all of issues_parent_key,
// materializes it and filters it by parent_key.
var issueMapWalkPinnedStatistics = []string{`
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues',
	       'relpages', greatest(pg_relation_size('public.issues') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', 3::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues_parent_key',
	       'relpages', greatest(pg_relation_size('public.issues_parent_key') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 2::real, 'relallvisible', 0::integer)`,
}

// Under issueMapWalkPinnedStatistics the map walk reads each walked issue's children by its key.
func TestIssueMapWalkKeepsTheParentIndexWithPinnedStats(t *testing.T) {
	t.Parallel()
	f := seedIssueMap(t)
	ctx := context.Background()
	for _, statement := range issueMapWalkPinnedStatistics {
		if _, err := f.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("state the issues table's statistics (%s): %v", statement, err)
		}
	}
	// An unconditioned scan must be visible to the probe before its clean result is trusted.
	control := explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, `select key from issues`, issueMapWalkPlanSettings)
	if len(explaintest.ScansWithoutIndexCond(t, control)) == 0 {
		t.Fatalf("index probe missed an unconditioned issues scan:\n%s", control)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, issueMapWalkStatement, issueMapWalkPlanSettings,
		f.keys["R"], issueMapWalkBound+1)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("map walk under pinned statistics reads without an index condition: %v\n%s", unkeyed, plan)
	}
	explaintest.NewIndexKeys(f.database.Pool).RequireIndexKeyed(t, plan, "issues_parent_key",
		"the map walk under pinned statistics", explaintest.CondOptional)
	// The recursive term's lookup is keyed by the work-table row's key.
	if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
		return scan.Index == "issues_parent_key" && scan.Cond == "(parent_key = s.key)"
	}) {
		t.Errorf("map walk under pinned statistics never reads issues_parent_key by the walked issue's key:\n%s", plan)
	}
}

// A repeated walk key must keep the first, drawn node's priority and count only once.
func TestIssueMapRepeatedWalkKeysKeepTheDrawnPriority(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 3} {
		t.Run(fmt.Sprintf("walk_limit=%d", limit), func(t *testing.T) {
			f := newIssueMapFixtureWithOptions(t, testServerOptions{issueMapWalkLimit: limit})
			root := f.create(t, "R", "", "")
			child := f.create(t, "A", "R", "")
			f.patch(t, "A", map[string]any{"priority": 1})
			// Seed the corrupt state directly: API writes reject this parent cycle.
			if _, err := f.database.Pool.Exec(context.Background(), `update issues set parent_key = key where key = $1`, root); err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				cards := issueMapCards(readIssueMap(t, f.handler, version, root))
				card := cards[child]
				if len(cards) != 1 || card.SubtreeTotal != 1 {
					t.Errorf("repeated walk keys counted twice: %+v", cards)
				}
				if card.ResolvedPriority == nil || *card.ResolvedPriority != 1 || card.PriorityFrom != nil {
					t.Errorf("drawn priority overwritten by a repeated key: %+v", card)
				}
			}
		})
	}
}

// Repeated SQL rows must not spend the walk bound before all unique descendants are counted.
func TestIssueMapWalkBoundCountsUniqueDescendantsInParentCycle(t *testing.T) {
	t.Parallel()
	for _, cycleParent := range []string{"R", "A"} {
		t.Run("root_parent="+cycleParent, func(t *testing.T) {
			f := newIssueMapFixtureWithOptions(t, testServerOptions{issueMapWalkLimit: 4})
			root := f.create(t, "R", "", "")
			parent := "R"
			for _, name := range []string{"A", "B", "C", "D", "E", "F"} {
				f.create(t, name, parent, "")
				parent = name
			}
			// Commit the corrupt parent cycle directly: API writes refuse it.
			if _, err := f.database.Pool.Exec(context.Background(),
				`update issues set parent_key = $1 where key = $2`, f.keys[cycleParent], root); err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				response := dispatchRequest(t, f.handler, http.MethodGet, version+"/issues/"+root+"/map", nil, "alice")
				if response.Code != http.StatusUnprocessableEntity {
					t.Errorf("%s over the unique-descendant bound: %d %s", version, response.Code, response.Body.String())
					continue
				}
				answer := decodeBody[issueMapTooLarge](t, response)
				if answer.Code != "MAP_TOO_LARGE" || answer.Found != 5 || answer.Limit != 4 || answer.Error == "" {
					t.Errorf("%s bounded cycle refusal=%+v want MAP_TOO_LARGE found=5 limit=4", version, answer)
				}
			}
		})
	}
}

// mapReadChange commits a competing write after the walk but before its priority/link read.
// The request context owns the callback, so setup and background statements cannot trigger it.
type mapReadChange struct{}
type mapReadChangeTracer struct{}

func (mapReadChangeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == issueMapPrioritiesStatement {
		if change, ok := ctx.Value(mapReadChange{}).(func()); ok {
			change()
		}
	}
	return ctx
}

func (mapReadChangeTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (mapReadChangeTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == issueMapPrioritiesStatement {
			if change, ok := ctx.Value(mapReadChange{}).(func()); ok {
				change()
			}
		}
	}
	return ctx
}

func (mapReadChangeTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (mapReadChangeTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

// A reparent between the walk and the remaining reads must not pair the old tree with its new
// inherited priority and links. Every field of one answer must come from one database snapshot.
func TestIssueMapKeepsOneSnapshotDuringAReparent(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			f := newIssueMapFixtureWithOptions(t, testServerOptions{tracer: mapReadChangeTracer{}})
			root := f.create(t, "R", "", "")
			other := f.create(t, "X", "", "")
			child := f.create(t, "A", "R", "")
			blocker := f.create(t, "B", "R", "")
			f.patch(t, "R", map[string]any{"priority": 0})
			f.patch(t, "X", map[string]any{"priority": 3})
			f.waitOn(t, "A", "B")

			changed := false
			var changeErr error
			change := func() {
				changed = true
				_, changeErr = f.database.Pool.Exec(context.Background(), `
					with moved as (update issues set parent_key = $1 where key = $2)
					delete from issue_links where issue_key = $2 and kind = 'blocked_by'`, other, child)
			}
			request := newDispatchRequest(t, http.MethodGet, version+"/issues/"+root+"/map", nil, "alice")
			request = request.WithContext(context.WithValue(request.Context(), mapReadChange{}, change))
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			if changeErr != nil {
				t.Fatal(changeErr)
			}
			if !changed {
				t.Fatal("the competing reparent never ran")
			}
			if response.Code != http.StatusOK {
				t.Fatalf("map read: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[issueMapResponse](t, response)
			card := issueMapCards(answer)[child]
			if card.ResolvedPriority == nil || *card.ResolvedPriority != 0 || card.PriorityFrom == nil || *card.PriorityFrom != root {
				t.Errorf("map mixed the old tree with the new inherited priority: %+v", card)
			}
			requireMapArrows(t, answer, issueMapArrow{From: blocker, To: child, Links: 1})

			// The write really committed, and a new read must observe the child leaving the tree.
			after := readIssueMap(t, f.handler, version, root)
			if _, remains := issueMapCards(after)[child]; remains {
				t.Error("a later map read still draws the reparented child")
			}
		})
	}
}

// A project boundary must not cut the tree, a lifted arrow, or inherited priority. The root and
// its parent have no drawn cards, so waits on them are named blockers rather than phantom arrows.
func TestIssueMapCrossProjectTreeAndAncestorBlockers(t *testing.T) {
	t.Parallel()
	f := newIssueMapFixture(t)
	ancestor := f.create(t, "P", "", "")
	root := f.create(t, "R", "P", "")
	a := f.create(t, "A", "R", "")
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "OTHER", "name": "Other work"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create other project: %d %s", response.Code, response.Body.String())
	}
	response = dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "OTHER", "title": "B", "parent": root, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create cross-project child: %d %s", response.Code, response.Body.String())
	}
	b := decodeBody[model.Issue](t, response).Key
	f.keys["B"] = b
	c := f.create(t, "C", "B", "")
	f.create(t, "D", "C", "")
	f.patch(t, "P", map[string]any{"priority": 1})
	f.waitOn(t, "D", "A")
	// The write API rejects these dependency cycles through the parent links. Seed corrupt
	// stored links directly to exercise a root/ancestor target on the read path.
	if _, err := f.database.Pool.Exec(context.Background(),
		`insert into issue_links (issue_key, kind, target_key)
		 values ($1, 'blocked_by', $2), ($3, 'blocked_by', $4)`, a, root, c, ancestor); err != nil {
		t.Fatal(err)
	}

	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := readIssueMap(t, f.handler, version, root)
		cards := issueMapCards(answer)
		if len(cards) != 3 {
			t.Fatalf("%s cross-project cards=%+v", version, cards)
		}
		for _, key := range []string{a, b, c} {
			card, found := cards[key]
			if !found || card.ResolvedPriority == nil || *card.ResolvedPriority != 1 || card.PriorityFrom == nil || *card.PriorityFrom != ancestor {
				t.Errorf("%s priority across a project boundary: key=%s card=%+v", version, key, card)
			}
		}
		if cards[b].SubtreeTotal != 3 || cards[c].SubtreeTotal != 2 {
			t.Errorf("%s cross-project rollups: B=%+v C=%+v", version, cards[b], cards[c])
		}
		requireMapArrows(t, answer, issueMapArrow{From: a, To: c, Links: 1})
		want := []issueMapOutside{
			{Key: ancestor, Title: "P", Status: "triage", WaitedOnBy: []string{c}},
			{Key: root, Title: "R", Status: "triage", WaitedOnBy: []string{a}},
		}
		if !reflect.DeepEqual(answer.Outside, want) {
			t.Errorf("%s ancestor blockers=%+v want=%+v", version, answer.Outside, want)
		}
	}
}

type mapUnexpectedPriorityTracer struct{ mapReadChangeTracer }

func (mapUnexpectedPriorityTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == issueMapPrioritiesStatement {
			query.SQL += ` union all select 'MAP-999999', null::integer, null::integer, null::text`
		}
	}
	return ctx
}

// A priority row for a key absent from the walk is an invariant error, not permission to
// overwrite the first node through the zero value of a failed map lookup.
func TestIssueMapRefusesAPriorityForAnUnwalkedIssue(t *testing.T) {
	t.Parallel()
	f := newIssueMapFixtureWithOptions(t, testServerOptions{tracer: mapUnexpectedPriorityTracer{}})
	root := f.create(t, "R", "", "")
	f.create(t, "A", "R", "")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, f.handler, http.MethodGet, version+"/issues/"+root+"/map", nil, "alice")
		if response.Code != http.StatusInternalServerError {
			t.Errorf("%s: unexpected priority row answered %d, want 500: %s", version, response.Code, response.Body.String())
		}
	}
}

func issueMapJSONKeysError(what string, object map[string]json.RawMessage, want ...string) error {
	got := make([]string, 0, len(object))
	for key := range object {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s keys=%v, want=%v", what, got, want)
	}
	return nil
}

// The seed has no grouped cards or too_many. Exactly one card is claimed.
func issueMapSeedJSONKeys(body []byte, claimed string) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		return err
	}
	if err := issueMapJSONKeysError("top", object, "lanes", "arrows", "outside"); err != nil {
		return err
	}
	var answer struct {
		Lanes   []map[string]json.RawMessage `json:"lanes"`
		Arrows  []map[string]json.RawMessage `json:"arrows"`
		Outside []map[string]json.RawMessage `json:"outside"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	if len(answer.Lanes) == 0 || len(answer.Arrows) == 0 || len(answer.Outside) == 0 {
		return fmt.Errorf("seed JSON keys check needs nonempty lanes, arrows and outside")
	}
	checkCard := func(card map[string]json.RawMessage, head bool) error {
		var key string
		if err := json.Unmarshal(card["key"], &key); err != nil {
			return err
		}
		want := []string{"key", "title", "status", "priority", "resolved_priority", "priority_from", "subtree_done", "subtree_total", "active_at"}
		if !head {
			want = append(want, "column")
		}
		if key == claimed {
			want = append(want, "claim")
		}
		return issueMapJSONKeysError("card "+key, card, want...)
	}
	for _, lane := range answer.Lanes {
		if err := issueMapJSONKeysError("lane", lane, "head", "cards"); err != nil {
			return err
		}
		var head map[string]json.RawMessage
		if err := json.Unmarshal(lane["head"], &head); err != nil {
			return err
		}
		if head != nil {
			if err := checkCard(head, true); err != nil {
				return err
			}
		}
		var cards []map[string]json.RawMessage
		if err := json.Unmarshal(lane["cards"], &cards); err != nil {
			return err
		}
		for _, card := range cards {
			if err := checkCard(card, false); err != nil {
				return err
			}
		}
	}
	for _, arrow := range answer.Arrows {
		if err := issueMapJSONKeysError("arrow", arrow, "from", "to", "links"); err != nil {
			return err
		}
	}
	for _, outside := range answer.Outside {
		if err := issueMapJSONKeysError("outside", outside, "key", "title", "status", "waited_on_by"); err != nil {
			return err
		}
	}
	return nil
}

// This control proves unknown members are rejected at each level, not silently discarded by
// unmarshalling the wire answer into the Go response type.
func TestIssueMapSeedJSONKeysRejectExtraMembers(t *testing.T) {
	t.Parallel()
	nodes, links, outside, _ := mapSeed()
	body, err := json.Marshal(layoutIssueMap("R", nodes, links, outside))
	if err != nil {
		t.Fatal(err)
	}
	if err := issueMapSeedJSONKeys(body, "B2"); err != nil {
		t.Fatalf("unchanged seed: %v", err)
	}
	for _, level := range []string{"top", "lane", "head", "card", "arrow", "outside"} {
		t.Run(level, func(t *testing.T) {
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			object := payload
			switch level {
			case "lane":
				object = payload["lanes"].([]any)[0].(map[string]any)
			case "head":
				object = payload["lanes"].([]any)[1].(map[string]any)["head"].(map[string]any)
			case "card":
				object = payload["lanes"].([]any)[0].(map[string]any)["cards"].([]any)[0].(map[string]any)
			case "arrow":
				object = payload["arrows"].([]any)[0].(map[string]any)
			case "outside":
				object = payload["outside"].([]any)[0].(map[string]any)
			}
			object["unexpected"] = true
			changed, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := issueMapSeedJSONKeys(changed, "B2"); err == nil {
				t.Fatal("seed keys check accepted an extra member")
			}
		})
	}
}
