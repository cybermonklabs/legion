package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type relationshipSQLObservation struct {
	mu     sync.Mutex
	states []store.RequestViewerStateForTest
}

func (o *relationshipSQLObservation) observe(_ context.Context, state store.RequestViewerStateForTest) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.states = append(o.states, state)
}

func relationshipObservedRequest(request *http.Request, observation *relationshipSQLObservation) *http.Request {
	return request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), observation.observe))
}

func (o *relationshipSQLObservation) require(t *testing.T, name, person string, hidden bool) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.states) == 0 {
		t.Fatalf("%s observed no actual request SQL", name)
	}
	for _, state := range o.states {
		if state.Role != store.RequestRole {
			t.Errorf("%s ran caller SQL as %q, want %s: %s", name, state.Role, store.RequestRole, state.SQL)
		}
		if state.Viewer.Person != model.CanonicalLogin(person) {
			t.Errorf("%s installed person %q, want %q", name, state.Viewer.Person, model.CanonicalLogin(person))
		}
		if hidden && slices.Contains(state.Viewer.Sees, sightHidden) {
			t.Errorf("%s installed hidden project in viewer: %+v", name, state.Viewer)
		}
		if person == sightRestricted && state.Viewer.Open {
			t.Errorf("%s installed full membership for the limited reader", name)
		}
	}
}

func TestRepositoryGraphWorkflowRoutesHoldTheHiddenViewer(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	f.empty = seedEmptyProject(t, f.rig)
	routes := relationshipDomainRoutes(t, tour.served)
	_ = relationshipSurfaceCases(t, tour.served)
	t.Run("every-graph-arm", relationshipGraphArmProofs)
	t.Run("every-mounted-consumer", relationshipGraphConsumerProofs)
	for _, route := range routes {
		name := relationshipRouteName(route)
		t.Run(name, func(t *testing.T) {
			if route.Sight == sightUntilPrivate {
				t.Fatalf("domain route %s is not held to the viewer", name)
			}
			if fields := sightKnownLeaks[name]; len(fields) != 0 {
				t.Fatalf("domain route %s retains known leaking fields %v", name, fields)
			}
			if reason, exempt := sightBlindExempt[name]; exempt && !relationshipServiceOnly(route) {
				t.Fatalf("domain route %s retains a blind exemption: %s", name, reason)
			}
			for _, login := range []string{sightOutsider, sightRestricted} {
				for _, call := range f.calls(route, f.hidden) {
					request := sightRequest(route, call.target, login)
					observation := &relationshipSQLObservation{}
					response := tour.serve(relationshipObservedRequest(request, observation))
					if fields := leakedFields(response.Body.String(), f.hiddenMarkers(), call); len(fields) != 0 {
						t.Errorf("%s as %s exposes %v: %d %s", call.target, login, fields, response.Code, response.Body.String())
					}
					if route.Sight == sightPath && !call.short {
						missingCall := f.missingCall(route, call)
						missing := f.serve(route, missingCall, login)
						if response.Code != missing.Code || sightNormalized(response.Body.String(), call) != sightNormalized(missing.Body.String(), missingCall) ||
							!sightSameHeaders(response.Header(), call, missing.Header(), missingCall) {
							t.Errorf("hidden/missing differ as %s: %d %s versus %d %s", login, response.Code, response.Body.String(), missing.Code, missing.Body.String())
						}
					}
					if response.Code < http.StatusBadRequest {
						observation.require(t, name, login, true)
					}
				}
			}
			if route.Method != http.MethodGet || relationshipServiceOnly(route) {
				return
			}
			positive := false
			emptyCalls := f.calls(route, f.empty)
			for index, call := range f.calls(route, f.hidden) {
				observation := &relationshipSQLObservation{}
				response := tour.serve(relationshipObservedRequest(sightRequest(route, call.target, sightControl), observation))
				if response.Code != http.StatusOK {
					continue
				}
				observation.require(t, name, sightControl, false)
				if len(heldMarkers(f.hiddenMarkers(), call, response.Body.String())) != 0 {
					positive = true
				}
				if index < len(emptyCalls) {
					empty := f.serve(route, emptyCalls[index], sightControl)
					if empty.Code == http.StatusOK {
						normalized := httptest.NewRecorder()
						normalized.Code = response.Code
						normalized.Body.WriteString(f.asEmpty(response.Body.String()))
						drive := readRowDrives[name]
						volatile := append(slices.Clone(drive.volatile), allPublicVolatile[name]...)
						positive = positive || allPublicDifference(normalized, empty, volatile) != ""
					}
				}
			}
			if !positive {
				t.Errorf("%s has no seeded authorized content: an empty or refused answer cannot prove hidden-row protection", name)
			}
		})
	}
}

func relationshipServiceOnly(route apiRoute) bool {
	return strings.HasSuffix(route.Pattern, "/covered-repositories") || strings.HasSuffix(route.Pattern, "/access/projects/{key}/repositories")
}

func TestRelationshipSurfaceKeepsEveryPublicCaller(t *testing.T) {
	t.Parallel()
	t.Run("every-mounted-read", func(t *testing.T) {
		world := newDriveWorld(t)
		pair := newAllPublicPairOn(t, world.rig.deps, world.raw)
		drives := maps.Clone(readRowDrives)
		maps.Copy(drives, getWriteDrives)
		var names []string
		for _, route := range relationshipDomainRoutes(t, pair.request.served) {
			if route.Method != http.MethodGet {
				continue
			}
			name := relationshipRouteName(route)
			if _, found := drives[name]; !found {
				t.Errorf("domain GET %s has no canonical read drive", name)
				continue
			}
			names = append(names, name)
		}
		writer := world.brokerSend("the relationship writing credential", world.writer)
		for _, name := range sendOrder(t, names, drives) {
			t.Run(name, func(t *testing.T) {
				drive := drives[name]
				target := world.fill(t, drive.target)
				baseline := pair.baseline.serve(t, writer.request(t, target))
				pair.baseline.awaitWork(t)
				request := pair.request.serve(t, writer.request(t, target))
				pair.request.awaitWork(t)
				if baseline.Code != max(http.StatusOK, drive.status) {
					t.Fatalf("owner control %s answered %d %s, want %d", name, baseline.Code, baseline.Body.String(), max(http.StatusOK, drive.status))
				}
				if difference := allPublicDifference(request, baseline, append(slices.Clone(drive.volatile), allPublicVolatile[name]...)); difference != "" {
					t.Error(difference)
				}
			})
		}
		if len(names) == 0 {
			t.Fatal("compared no mounted relationship GET")
		}
	})
	t.Run("every-mounted-write", func(t *testing.T) {
		for _, test := range relationshipSurfaceCases(t, &server{}) {
			if test.route.Method == http.MethodGet {
				continue
			}
			t.Run(test.step.name(), func(t *testing.T) { relationshipCompareWrite(t, test) })
		}
	})
}

func relationshipCompareWrite(t *testing.T, test relationshipSurfaceCase) {
	t.Helper()
	source := storetest.Open(t)
	var sending tourRequest
	var seeded *routeTour
	t.Run("seed", func(t *testing.T) {
		seeded = newRouteTourOn(t, testServerOptions{store: source})
		sending = test.step.Setup(t, seeded)
		awaitBackgroundWrites(t, seeded.served)
	})
	url := source.Pool.Config().ConnString()
	source.Pool.Close()
	public := map[string]*httptest.ResponseRecorder{}
	writeKey := "relationship-write-" + uuid.NewString()
	publicRows := map[string]map[string][]string{}
	for _, unrelatedPrivate := range []bool{false, true} {
		for _, caller := range []string{"full", "limited", "body-session"} {
			t.Run(fmt.Sprintf("private=%t/%s", unrelatedPrivate, caller), func(t *testing.T) {
				baselineURL := storetest.CopyOf(t, url)
				requestURL := storetest.CopyOf(t, url)
				changes := map[bool]map[string][]string{}
				serve := func(databaseURL string, asOwner bool) *httptest.ResponseRecorder {
					database, err := store.Open(t.Context(), databaseURL)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(database.Pool.Close)
					tour := newRouteTourOn(t, testServerOptions{store: database})
					relationshipBindTour(seeded, tour)
					request := relationshipCloneRequest(sending)
					if unrelatedPrivate {
						createTestProject(t, tour.handler, "UNRELATED")
						seedExec(t, database, "an unrelated private project", `update projects set owner = 'bob', visibility = 'private' where key = 'UNRELATED'`)
					}
					if caller == "limited" {
						seedExec(t, database, "a limited writer of all touched public projects", `
							insert into project_access (project_key, principal_kind, principal, added_by)
							select key, 'person', 'alice', '{"kind":"user","id":"alice"}'::jsonb
							from projects where key <> 'UNRELATED' on conflict do nothing;
							update people set member_kind = 'restricted' where email = 'alice'`)
					}
					if caller == "body-session" {
						if request.Body != nil {
							encoded, err := json.Marshal(request.Body)
							if err != nil {
								t.Fatal(err)
							}
							var body map[string]any
							if err := json.Unmarshal(encoded, &body); err != nil {
								t.Fatal(err)
							}
							if body == nil {
								body = map[string]any{}
							}
							body["actor"] = map[string]any{"kind": "session", "id": tourSession}
							request.Body = body
						}
						request.As = tourBearer("agent-token")
					}
					pair := newAllPublicPairOn(t, tour.served.deps, database)
					server := pair.request
					if asOwner {
						server = pair.baseline
					}
					before := relationshipStoredRows(t, database)
					answer := server.serve(t, tour.request(t, test.route, request, writeKey))
					server.awaitWork(t)
					changes[asOwner] = relationshipStoredChanges(t, before, relationshipStoredRows(t, database), answer, test)
					return answer
				}
				baseline := serve(baselineURL, true)
				request := serve(requestURL, false)
				if caller == "full" && baseline.Code != test.step.Status {
					t.Fatalf("authorized owner write answered %d %s, want %d", baseline.Code, baseline.Body.String(), test.step.Status)
				}
				volatile := relationshipWriteVolatile(test)
				if difference := allPublicDifference(request, baseline, volatile); difference != "" {
					t.Error(difference)
				}
				relationshipSameStoredChanges(t, changes[false], changes[true])
				for role, response := range map[string]*httptest.ResponseRecorder{"owner": baseline, "request": request} {
					key := caller + "/" + role
					if !unrelatedPrivate {
						public[key] = response
						publicRows[key] = changes[role == "owner"]
					} else if difference := allPublicDifference(response, public[key], volatile); difference != "" {
						t.Errorf("an unrelated private project changed %s: %s", key, difference)
					} else {
						relationshipSameStoredChanges(t, changes[role == "owner"], publicRows[key])
					}
				}
			})
		}
	}
}

func relationshipWriteVolatile(test relationshipSurfaceCase) []volatileMember {
	var members []volatileMember
	for _, path := range test.step.ReplayMoves {
		members = append(members, volatileMember{path, "replay-moved route member"})
	}
	for _, path := range relationshipRouteWriteVolatile[relationshipRouteName(test.route)] {
		members = append(members, volatileMember{path, "generated per-clone write timestamp or identifier"})
	}
	return members
}

var relationshipRouteWriteVolatile = map[string][]string{
	"POST /api/v1/priorities":                        {"made_at"},
	"POST /api/v2/priorities":                        {"made_at"},
	"POST /api/v1/deploys":                           {"deploy.id", "deploy.deployed_at", "deploy.recorded_at"},
	"POST /api/v2/deploys":                           {"id", "deployed_at", "recorded_at"},
	"PUT /api/v1/settings/delivery":                  {"updated_at"},
	"PUT /api/v2/settings/delivery":                  {"updated_at"},
	"POST /api/v1/delivery/session-groups":           {"id", "created_at", "updated_at"},
	"POST /api/v2/session-groups":                    {"id", "created_at", "updated_at"},
	"PATCH /api/v1/delivery/session-groups/{id}":     {"updated_at"},
	"PATCH /api/v2/session-groups/{id}":              {"updated_at"},
	"POST /api/v1/issues/{key}/constraints":          {"id", "address", "created_at"},
	"POST /api/v1/issues/{key}/lenses":               {"id", "address", "created_at", "findings.*.id", "findings.*.address"},
	"POST /api/v2/issues/{key}/lenses":               {"id", "address", "created_at", "findings.*.id", "findings.*.address"},
	"POST /api/v1/issues/{key}/nodes/{id}/findings":  {"id", "address", "created_at"},
	"POST /api/v1/issues/{key}/nodes/{id}/state":     {"changed_at"},
	"POST /api/v1/issues/{key}/nodes/{id}/settle":    {"changed_at"},
	"POST /api/v1/issues/{key}/risks":                {"id", "address", "created_at"},
	"PUT /api/v1/issues/{key}/steps/{id}":            {"made_at", "changed_at"},
	"PUT /api/v2/issues/{key}/steps/{id}":            {"made_at", "changed_at"},
	"PUT /api/v1/issues/{key}/steps/{id}/rating":     {"made_at", "changed_at"},
	"PUT /api/v2/issues/{key}/steps/{id}/rating":     {"made_at", "changed_at"},
	"PUT /api/v1/issues/{key}/steps/{id}/experiment": {"made_at", "changed_at"},
	"PUT /api/v2/issues/{key}/steps/{id}/experiment": {"made_at", "changed_at"},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {"made_at", "changed_at"},
	"PUT /api/v1/issues/{key}/plans/{id}":            {"made_at", "changed_at"},
	"PUT /api/v2/issues/{key}/plans/{id}":            {"made_at", "changed_at"},
	"POST /api/v1/issues/{key}/plan-reviews":         {"id", "created_at"},
	"POST /api/v2/artifacts/{id}/plan-reviews":       {"id", "created_at"},
}

func TestBacklinkCountsRespectEveryReader(t *testing.T) {
	t.Parallel()
	tour, ask, issue, hiddenIssue := relationshipCountFixture(t)
	for _, consumer := range []struct{ name, path string }{
		{"ask", "/api/v2/asks/" + ask},
		{"issue asks", "/api/v1/issues/" + issue + "/asks"},
		{"ask list", "/api/v2/asks?project=COUNT"},
		{"open asks", "/api/v1/asks/open?project=COUNT"},
		{"Inbox", "/api/v1/inbox"},
		{"unified Inbox", "/api/v2/me/inbox?waiting_on=anyone"},
		{"issue", "/api/v1/issues/" + issue},
		{"issue events", "/api/v1/issues/" + issue + "/events"},
	} {
		t.Run(consumer.name, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  int
			}{{"alice", 3}, {"bob", 1}, {"count-limited@example.com", 1}} {
				observation := &relationshipSQLObservation{}
				response := tour.serve(relationshipObservedRequest(newDispatchRequest(t, http.MethodGet, consumer.path, nil, reader.login), observation))
				observation.require(t, consumer.name, reader.login, false)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", consumer.name, reader.login, response.Code, response.Body.String())
				}
				if reader.login != "alice" && strings.Contains(response.Body.String(), hiddenIssue) {
					t.Errorf("%s names a hidden reference source: %s", consumer.name, response.Body.String())
				}
				if consumer.name == "open asks" {
					var listed struct {
						Count int `json:"count"`
						Asks  []struct {
							ID string `json:"id"`
						} `json:"asks"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
						t.Fatal(err)
					}
					if listed.Count != 1 || len(listed.Asks) != 1 || listed.Asks[0].ID != ask {
						t.Errorf("%s as %s lost the exact seeded open ask or its total: %s", consumer.name, reader.login, response.Body.String())
					}
					continue
				}
				counts := listedCounts(t, response.Body.Bytes(), []string{ask})
				if len(counts[ask]) == 0 {
					t.Fatalf("%s as %s returns no seeded ask count: %s", consumer.name, reader.login, response.Body.String())
				}
				for _, count := range counts[ask] {
					if count != reader.want {
						t.Errorf("%s as %s counts %d, want %d", consumer.name, reader.login, count, reader.want)
					}
				}
			}
		})
	}
}

func relationshipCountFixture(t *testing.T) (*routeTour, string, string, string) {
	t.Helper()
	tour := newRouteTour(t)
	createTestProject(t, tour.handler, "COUNT")
	createTestProject(t, tour.handler, "COUNTSEC")
	issue := createdIssue(t, "create visible count target", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "COUNT", "title": "Count target"}, "alice")).Key
	hidden := createdIssue(t, "create hidden count source", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "COUNTSEC", "title": "Hidden count source"}, "alice")).Key
	opened := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which source is visible?"}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the counted ask: %d %s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	for _, source := range []string{issue, hidden} {
		response := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+source+"/comments", map[string]any{"body": "See dispatch://" + issue + "/ask/" + ask}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("cite counted ask: %d %s", response.Code, response.Body.String())
		}
	}
	privateComment := seedAuthorOnlyComment(t, tour.database, issue, model.Actor{Kind: "user", ID: "alice"}, "Author-only count source")
	seedExec(t, tour.database, "author-only backlink", `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'ask', $2)`, privateComment, ask)
	seedMember(t, tour.database, tour.served.deps, "count-limited@example.com", "restricted", "COUNT")
	seedExec(t, tour.database, "private count source", `update projects set owner = 'alice', visibility = 'private' where key = 'COUNTSEC'`)
	worker := &refs.KeptCounts{Pool: tour.database.Pool}
	for range 500 {
		worked, err := worker.Pass(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return tour, ask, issue, hidden
		}
	}
	t.Fatal("the counted references were still owed after 500 units of the kept-count worker")
	return tour, ask, issue, hidden
}

func TestRelationshipEventPagesDoNotShareAuthorOnlyAskCounts(t *testing.T) {
	t.Parallel()
	tour, ask, issue, _ := relationshipCountFixture(t)
	path := "/api/v1/issues/" + issue + "/events"
	for _, login := range []string{"alice", "bob", "alice", "bob"} {
		read := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("event page as %s: %d %s", login, read.Code, read.Body.String())
		}
		counts := listedCounts(t, read.Body.Bytes(), []string{ask})
		want := 1
		if login == "alice" {
			want = 3
		}
		if len(counts[ask]) == 0 {
			t.Fatalf("event page as %s has no seeded ask count", login)
		}
		for _, count := range counts[ask] {
			if count != want {
				t.Errorf("warm event page as %s counts %d, want %d", login, count, want)
			}
		}
		if read.Header().Get("ETag") == "" {
			t.Fatal("event page returned no validator for the conditional privacy control")
		}
		conditional := newDispatchRequest(t, http.MethodGet, path, nil, "bob")
		conditional.Header.Set("If-None-Match", read.Header().Get("ETag"))
		answer := tour.serve(conditional)
		if login == "alice" && answer.Code == http.StatusNotModified {
			t.Error("bob reused alice's author-only count validator")
		}
	}
}

func TestRelationshipEventPagesAskCountsLeaveOutHiddenProjectReferences(t *testing.T) {
	t.Parallel()
	tour, ask, issue, _ := relationshipCountFixture(t)
	for _, path := range []string{"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
		response := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, "bob")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body.String())
		}
		counts := listedCounts(t, response.Body.Bytes(), []string{ask})
		if len(counts[ask]) == 0 {
			t.Fatalf("%s returns no counted ask", path)
		}
		for _, count := range counts[ask] {
			if count != 1 {
				t.Errorf("%s counts %d references, want only the visible source", path, count)
			}
		}
	}
}

func relationshipBindTour(source, target *routeTour) {
	source.github.mu.Lock()
	target.github.mu.Lock()
	target.github.answers = maps.Clone(source.github.answers)
	target.github.mu.Unlock()
	source.github.mu.Unlock()
	source.secrets.mu.Lock()
	target.secrets.mu.Lock()
	target.secrets.answers = maps.Clone(source.secrets.answers)
	target.secrets.mu.Unlock()
	source.secrets.mu.Unlock()
	source.brokerAnswersMu.Lock()
	answers := maps.Clone(source.brokerAnswers)
	source.brokerAnswersMu.Unlock()
	for token, answer := range answers {
		target.brokerSays(token, answer)
	}
}

func relationshipGraphArmProofs(t *testing.T) {
	t.Helper()
	tour := newRouteTour(t)
	arms := refstest.SeedGraphArms(t, tour.database)
	var definition string
	createTestProject(t, tour.handler, "ARMHIDDEN")
	seedExec(t, tour.database, "the independently hidden arm endpoint project", `update projects set owner = 'alice', visibility = 'private' where key = 'ARMHIDDEN'`)
	if err := tour.database.Pool.QueryRow(t.Context(), `select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	view := refstest.ParseGraphViewArms(t, definition)
	if len(view) != len(arms) {
		t.Fatalf("graph view has %d arms, shared fixture has %d", len(view), len(arms))
	}
	fixtureArms := make(map[refstest.GraphViewArm]int, len(arms))
	for _, arm := range arms {
		got := refstest.GraphViewArm{Table: arm.Table, FromKind: arm.FromKind, Kind: arm.Kind, ToKind: arm.ToKind}
		switch arm.Table {
		case "refs":
			got.FromKind, got.Kind, got.ToKind = "", "", ""
		case "graph_tuples":
			got.Kind, got.ToKind = "", ""
			if arm.FromKind != "lens_block" {
				got.FromKind = ""
			}
		case "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs":
			got.Kind, got.ToKind = "", ""
		}
		fixtureArms[got]++
	}
	liveArms := make(map[refstest.GraphViewArm]int, len(view))
	for _, arm := range view {
		liveArms[arm]++
	}
	if !maps.Equal(fixtureArms, liveArms) {
		t.Fatalf("graph arm multisets differ: fixture=%v live=%v", fixtureArms, liveArms)
	}
	request := storetest.Request(t, tour.database)
	consumers := relationshipConsumers(t, tour.served)
	for index, arm := range arms {
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			sourceNode, sourceFound, err := refs.Node(t.Context(), tour.database.Pool, model.Actor{Kind: "user", ID: "alice"}, arm.FromKind, arm.FromID, false)
			if err != nil || !sourceFound {
				t.Fatalf("shared source endpoint is not resolvable: %+v %v", arm, err)
			}
			targetNode, targetFound, err := refs.Node(t.Context(), tour.database.Pool, model.Actor{Kind: "user", ID: "alice"}, arm.ToKind, arm.ToID, true)
			if err != nil || !targetFound {
				t.Fatalf("shared target endpoint is not resolvable: %+v %v", arm, err)
			}
			var sourceRLS bool
			if err := tour.database.Pool.QueryRow(t.Context(), `select relrowsecurity from pg_class where oid = ('public.' || $1)::regclass`, arm.Table).Scan(&sourceRLS); err != nil {
				t.Fatal(err)
			}
			t.Logf("source table %s raw RLS present=%t; absent source policy is consumer-guard-only coverage", arm.Table, sourceRLS)
			for _, end := range []string{"source", "target"} {
				t.Run(end, func(t *testing.T) {
					kind, id := arm.FromKind, arm.FromID
					if end == "target" {
						kind, id = arm.ToKind, arm.ToID
					}
					restore := relationshipHideEndpoint(t, tour.database, kind, id)
					defer restore()
					for _, reader := range []struct {
						name     string
						projects []string
						open     bool
						want     bool
					}{
						{"authorized-full", []string{"CORE", "ARMHIDDEN"}, true, true},
						{"authorized-limited", []string{"CORE", "ARMHIDDEN"}, false, true},
						{"outside-full", []string{"CORE"}, true, false},
						{"outside-limited", []string{"CORE"}, false, false},
					} {
						t.Run(reader.name, func(t *testing.T) {
							ctx := store.WithViewer(t.Context(), store.Viewer{Sees: reader.projects, Person: "alice", Open: reader.open})
							observation := &relationshipSQLObservation{}
							ctx = store.WithRequestViewerObserverForTest(ctx, observation.observe)
							for _, direction := range []string{"in", "out"} {
								queryKind, queryID := arm.ToKind, arm.ToID
								if direction == "out" {
									queryKind, queryID = arm.FromKind, arm.FromID
								}
								edges, err := refs.Edges(ctx, request.Pool, model.Actor{Kind: "user", ID: "alice"}, refs.Query{
									Direction: direction, Kind: queryKind, ID: queryID, Kinds: []string{arm.Kind},
								})
								if err != nil {
									t.Fatal(err)
								}
								found := false
								for _, edge := range edges {
									wantID := arm.FromID
									if direction == "out" {
										wantID = arm.ToID
									}
									found = found || edge.Kind == arm.Kind && (edge.Node.ID == wantID || edge.Node.Ref == "dispatch://"+wantID)
								}
								if found != reader.want {
									t.Errorf("%s edge present=%t want=%t: %+v", direction, found, reader.want, edges)
								}
							}
							counts, err := refs.BacklinkCounts(ctx, request.Pool, model.Actor{Kind: "user", ID: "alice"}, arm.ToKind, []string{arm.ToID}, nil)
							if err != nil {
								t.Fatal(err)
							}
							if reader.want && counts[arm.ToID] == 0 {
								t.Error("authorized count lost the seeded graph arm")
							}
							if end == "target" && !reader.want && counts[arm.ToID] != 0 {
								t.Errorf("hidden target count=%d, want 0", counts[arm.ToID])
							}
							if end == "source" && !reader.want {
								authorizedCtx := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"CORE", "ARMHIDDEN"}, Person: "alice", Open: true})
								authorizedCounts, err := refs.BacklinkCounts(authorizedCtx, request.Pool, model.Actor{Kind: "user", ID: "alice"}, arm.ToKind, []string{arm.ToID}, nil)
								if err != nil {
									t.Fatal(err)
								}
								if counts[arm.ToID] >= authorizedCounts[arm.ToID] {
									t.Errorf("hidden source did not reduce backlink count: outsider=%d authorized=%d", counts[arm.ToID], authorizedCounts[arm.ToID])
								}
							}
							observation.require(t, "graph arm "+arm.Table, "alice", false)
							relationshipMountedArmReaders(t, tour, consumers, arm, sourceNode, targetNode, end, reader.want, reader.open)
						})
					}
				})
			}
		})
	}
}

func relationshipHideEndpoint(t *testing.T, database *store.Store, kind, id string) func() {
	t.Helper()
	if kind == "lens_block" {
		kind = "block"
	}
	if kind == "artifact" {
		if _, err := uuid.Parse(id); err == nil {
			if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
	}
	var before []byte
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select to_jsonb(n) from graph_nodes n where kind = $1 and id = $2`, kind, id).Scan(&before); err != nil {
		t.Fatalf("shared graph fixture has no %s/%s: %v", kind, id, err)
	}
	if _, err := tx.Exec(t.Context(), `update graph_nodes set subject_project = 'ARMHIDDEN', owner = null, subject_parties = null
		where kind = $1 and id = $2`, kind, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return func() {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update graph_nodes n set subject_project = old.subject_project, owner = old.owner,
			subject_parties = old.subject_parties from jsonb_populate_record(null::graph_nodes, $1) old where n.kind = old.kind and n.id = old.id`, before); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func relationshipMountedArmReaders(t *testing.T, tour *routeTour, consumers []relationshipConsumer, arm refstest.GraphArmFixture, source, target model.GraphNode, hiddenEnd string, want, open bool) {
	t.Helper()
	login, kind := "arm-outside@example.com", "full"
	if want {
		login = "arm-authorized@example.com"
	}
	if !open {
		login = strings.Replace(login, "@", "-limited@", 1)
		kind = "restricted"
	}
	seedMember(t, tour.database, tour.served.deps, login, kind, "CORE")
	if want {
		seedMember(t, tour.database, tour.served.deps, login, kind, "ARMHIDDEN")
	}
	for _, direction := range []string{"in", "out"} {
		queried, other, parameter := target, source, "to"
		queriedHidden := hiddenEnd == "target"
		if direction == "out" {
			queried, other, parameter = source, target, "from"
			queriedHidden = hiddenEnd == "source"
		}
		if queried.Ref == "" {
			if queried.Kind != "session" {
				t.Fatalf("shared arm has no addressable endpoint: %+v", queried)
			}
			continue
		}
		for _, consumer := range consumers {
			if consumer.family != "graph" {
				continue
			}
			version := consumer.reader().Version
			path := consumer.reader().Pattern + "?" + url.Values{parameter: {queried.Ref}, "kind": {arm.Kind}}.Encode()
			response := relationshipConsumerGet(t, tour, consumer, path, login)
			if !want && queriedHidden {
				if response.Code != http.StatusNotFound {
					t.Errorf("%s hidden endpoint status=%d body=%s, want 404", path, response.Code, response.Body.String())
				}
				continue
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s status=%d body=%s", path, login, response.Code, response.Body.String())
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			edges := decoded["edges"]
			if version == apiV2 {
				edges = decoded["items"]
			}
			var rows []struct {
				Kind string          `json:"kind"`
				Node model.GraphNode `json:"node"`
			}
			if err := json.Unmarshal(edges, &rows); err != nil {
				t.Fatalf("%s has no edge collection: %v %s", path, err, response.Body.String())
			}
			found := false
			for _, row := range rows {
				found = found || row.Kind == arm.Kind && row.Node.ID == other.ID
			}
			if found != want {
				t.Errorf("%s as %s seeded edge present=%t want=%t: %s", path, login, found, want, response.Body.String())
			}
			if !want && other.Ref != "" && strings.Contains(string(edges), other.Ref) {
				t.Errorf("%s exposes hidden endpoint address %s", path, other.Ref)
			}
		}
	}
	for _, endpoint := range []struct {
		node   model.GraphNode
		hidden bool
	}{{source, hiddenEnd == "source"}, {target, hiddenEnd == "target"}} {
		if endpoint.node.Ref == "" {
			continue
		}
		for _, consumer := range consumers {
			if consumer.family != "targets" {
				continue
			}
			version := consumer.reader().Version
			path := consumer.reader().Pattern + "?" + url.Values{"ref": {endpoint.node.Ref}}.Encode()
			response := relationshipConsumerGet(t, tour, consumer, path, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s status=%d %s", path, response.Code, response.Body.String())
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			members := decoded["targets"]
			if version == apiV2 {
				members = decoded["items"]
			}
			var rows []struct {
				Name string `json:"name"`
				Gone bool   `json:"gone"`
			}
			if err := json.Unmarshal(members, &rows); err != nil || len(rows) != 1 {
				t.Fatalf("%s target shape=%s error=%v", path, members, err)
			}
			if endpoint.hidden && !want {
				if !rows[0].Gone || rows[0].Name != "" {
					t.Errorf("%s disclosed hidden target: %s", path, response.Body.String())
				}
			} else if rows[0].Gone {
				t.Errorf("%s lost authorized positive target: %s", path, response.Body.String())
			}
		}
	}
}

func relationshipStoredRows(t *testing.T, database *store.Store) map[string]map[string]int {
	t.Helper()
	names := append(store.RowSecurityRelations("relationships"), "events")
	out := map[string]map[string]int{}
	for _, name := range names {
		if table := store.RowSecurityClasses[name]; table.View {
			continue
		}
		rows, err := database.Pool.Query(t.Context(), `select to_jsonb(t)::text from `+pgx.Identifier{"public", name}.Sanitize()+` t`)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		out[name] = map[string]int{}
		for _, value := range values {
			out[name][value]++
		}
	}
	return out
}

func relationshipStoredChanges(t *testing.T, before, after map[string]map[string]int, response *httptest.ResponseRecorder, test relationshipSurfaceCase) map[string][]string {
	t.Helper()
	identities := map[string]string{}
	var body any
	if len(response.Body.Bytes()) != 0 && json.Unmarshal(response.Body.Bytes(), &body) == nil {
		for _, path := range relationshipRouteWriteVolatile[relationshipRouteName(test.route)] {
			if !strings.HasSuffix(path, "id") && !strings.HasSuffix(path, "address") {
				continue
			}
			value := body
			for _, part := range strings.Split(path, ".") {
				object, ok := value.(map[string]any)
				if !ok {
					value = nil
					break
				}
				value = object[part]
			}
			if value, ok := value.(string); ok && value != "" {
				identities[value] = "<generated:" + path + ">"
			}
		}
	}
	out := map[string][]string{}
	for table, rows := range after {
		for value, count := range rows {
			for range max(0, count-before[table][value]) {
				var row any
				if err := json.Unmarshal([]byte(value), &row); err != nil {
					t.Fatal(err)
				}
				relationshipNormalizeStoredRow(test, table, row, identities)
				encoded, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				out[table] = append(out[table], "+"+string(encoded))
			}
		}
		for value, count := range before[table] {
			for range max(0, count-rows[value]) {
				var row any
				if err := json.Unmarshal([]byte(value), &row); err != nil {
					t.Fatal(err)
				}
				relationshipNormalizeStoredRow(test, table, row, identities)
				encoded, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				out[table] = append(out[table], "-"+string(encoded))
			}
		}
		slices.Sort(out[table])
	}
	return out
}

func relationshipNormalizeStoredRow(test relationshipSurfaceCase, table string, value any, identities map[string]string) {
	relationshipNormalizeStored(value, identities)
	row, ok := value.(map[string]any)
	if !ok {
		return
	}
	var clocks []string
	switch table {
	case "events":
		clocks = []string{"created_at"}
	case "graph_nodes", "workflow_nodes", "priority_nodes":
		clocks = []string{"made_at"}
	case "graph_tuples", "workflow_tuples", "priority_tuples":
		clocks = []string{"at"}
	case "deploys":
		if strings.Contains(test.route.Pattern, "/deploys") {
			clocks = []string{"recorded_at"}
			clocks = append(clocks, "deployed_at")
		}
	case "delivery_session_groups":
		if strings.Contains(test.route.Pattern, "/session-groups") {
			clocks = []string{"created_at", "updated_at"}
		}
	case "delivery_settings":
		if strings.HasSuffix(test.route.Pattern, "/settings/delivery") {
			clocks = []string{"updated_at"}
		}
	}
	for _, column := range clocks {
		delete(row, column)
	}
	if table == "events" {
		if payload, ok := row["payload"].(map[string]any); ok {
			for _, member := range relationshipWriteVolatile(test) {
				dropMember(payload, strings.Split(member.path, "."))
			}
		}
	}
}

func relationshipNormalizeStored(value any, identities map[string]string) {
	switch value := value.(type) {
	case map[string]any:
		for key, member := range value {
			if text, ok := member.(string); ok {
				if normalized := identities[text]; normalized != "" {
					value[key] = normalized
					continue
				}
			}
			relationshipNormalizeStored(member, identities)
		}
	case []any:
		for _, member := range value {
			relationshipNormalizeStored(member, identities)
		}
	}
}

func relationshipSameStoredChanges(t *testing.T, got, want map[string][]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if !slices.Equal(got[table], want[table]) {
			t.Errorf("request/owner meaningful stored rows differ in %s:\nrequest: %v\nowner: %v", table, got[table], want[table])
		}
	}
	for table := range got {
		if _, held := want[table]; !held && len(got[table]) != 0 {
			t.Errorf("request alone changed %s: %v", table, got[table])
		}
	}
}
