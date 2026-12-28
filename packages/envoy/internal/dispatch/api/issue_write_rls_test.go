package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func seedIssueWriteProjects(t *testing.T, database *store.Store) {
	t.Helper()
	seedPeople(t, database, "alice", "bob")
	seedExec(t, database, "make both callers full members", `update people set member_kind = 'full' where email in ('alice', 'bob')`)
	for _, project := range []string{"PUB", "PRIV"} {
		seedExec(t, database, "seed issue write project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
}

func seedIssueWriteRow(t *testing.T, database *store.Store, key, parent, status, rank string, priority *int) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	seedIssueWriteRowIn(t, database, project, key, parent, status, rank, priority)
}

func seedIssueWriteRowIn(t *testing.T, database *store.Store, project, key, parent, status, rank string, priority *int) {
	t.Helper()
	seedExec(t, database, "seed issue write row", `insert into issues
		(key, project_key, number, title, parent_key, status, closed_at, priority, rank, created_by)
		values ($1, $2, substring($1 from '[0-9]+$')::integer, $1, nullif($3, ''), $4,
			case when $4 = 'done' then now() end, $5, $6, '{"kind":"user","id":"alice"}')`,
		key, project, parent, status, priority, rank)
}

func issueWriteRequest(t *testing.T, mounted *rlsServer, person, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mounted.serve(t, withPerson(brokerRequest(t, method, path, body, "", ""), person))
}

type issueAncestorWriter struct {
	person, session string
}

func newIssueAncestorWriter(t *testing.T, database *store.Store, mode string, authorized bool) (*rlsServer, issueAncestorWriter) {
	t.Helper()
	writer := issueAncestorWriter{person: "bob"}
	if authorized {
		writer.person = "alice"
	}
	options := testServerOptions{}
	if mode == "body-named-session" {
		writer = issueAncestorWriter{session: "session-hidden-ancestor-writer"}
		options.envoyURL, _ = newFakeListener(t, nil, []map[string]any{{
			"session_id": writer.session, "title": "Visible child writer", "projects": []string{"PUB"},
		}})
		seedExec(t, database, "tie the registered child writer to bob",
			`insert into session_owners (session_id, login) values ($1, 'bob')`, writer.session)
	}
	mounted := newRLSServer(t, database, true, options)
	if mode == "ordinary" || !authorized {
		takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	}
	return mounted, writer
}

func (writer issueAncestorWriter) request(t *testing.T, method, path string, body map[string]any) *http.Request {
	t.Helper()
	var sent any
	if body != nil {
		body = maps.Clone(body)
		if writer.session != "" {
			body["actor"] = model.Actor{Kind: "session", ID: writer.session}
		}
		sent = body
	}
	if writer.session == "" {
		return withPerson(brokerRequest(t, method, path, sent, "", ""), writer.person)
	}
	return brokerRequest(t, method, path, sent, "Bearer agent-token", "")
}

func (writer issueAncestorWriter) requireActor(t *testing.T, actor model.Actor) {
	t.Helper()
	kind, id := "user", writer.person
	if writer.session != "" {
		kind, id = "session", writer.session
	}
	if actor.Kind != kind || actor.ID != id {
		t.Fatalf("stored actor = %+v, want %s:%s", actor, kind, id)
	}
}

func requireIssueAncestorViewer(t *testing.T, mounted *rlsServer, writer issueAncestorWriter, authorized bool, ancestors []string) {
	t.Helper()
	request := writer.request(t, http.MethodGet, "/api/v2/issues/PUB-1", nil)
	caller, _, err := mounted.served.optionalActor(request)
	if err != nil {
		t.Fatalf("resolve the child writer's credential: %v", err)
	}
	viewer, err := mounted.served.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatalf("resolve the child writer's viewer: %v", err)
	}
	if !viewerReads(viewer, "PUB") || viewerReads(viewer, "PRIV") != authorized {
		t.Fatalf("child writer's viewer = %+v, want PUB and ancestor visibility %t", viewer, authorized)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	var role string
	var visible, inherited int
	keys := append([]string{"PUB-1"}, ancestors...)
	if err := mounted.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text,
		count(*) filter (where key = 'PUB-1'), count(*) filter (where project_key = 'PRIV')
		from issues where key = any($1)`, keys).Scan(&role, &visible, &inherited); err != nil {
		t.Fatalf("read the child and ancestors as the actual viewer: %v", err)
	}
	wantInherited := 0
	if authorized {
		wantInherited = len(ancestors)
	}
	if role != store.RequestRole || visible != 1 || inherited != wantInherited {
		t.Fatalf("actual viewer read as %s: visible child %d, ancestors %d; want %s, 1, %d",
			role, visible, inherited, store.RequestRole, wantInherited)
	}
	requireTaken(t, "read the visible child as its writer", mounted.serve(t, request), http.StatusOK)
	for _, key := range ancestors {
		want := http.StatusNotFound
		if authorized {
			want = http.StatusOK
		}
		response := mounted.serve(t, writer.request(t, http.MethodGet, "/api/v2/issues/"+key, nil))
		requireTaken(t, "read ancestor as the actual writer", response, want)
	}
}

func requireEquivalentIssueWrite(t *testing.T, hidden, missing *httptest.ResponseRecorder, key string) {
	t.Helper()
	want := strings.ReplaceAll(missing.Body.String(), "PRIV-999999", key)
	if hidden.Code != missing.Code || hidden.Body.String() != want {
		t.Fatalf("hidden target answered %d %s; missing target answered %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	for _, header := range []string{"ETag", "Last-Modified", "Cache-Control", "WWW-Authenticate", "Content-Type"} {
		if got, want := hidden.Header().Values(header), missing.Header().Values(header); !slices.Equal(got, want) {
			t.Errorf("%s differs for hidden and missing targets: %v, %v", header, got, want)
		}
	}
}

func TestIssueWriteSurfaceHidesUnseenTargetsUnderRLS(t *testing.T) {
	for index, route := range []struct {
		method, path  string
		body, invalid map[string]any
	}{
		{http.MethodPatch, "/api/v1/issues/{key}", map[string]any{"title": "Visible renamed work"}, map[string]any{"title": "", "priority": 9}},
		{http.MethodPatch, "/api/v2/issues/{key}", map[string]any{"status": "todo"}, map[string]any{"status": "not-a-status"}},
		{http.MethodPost, "/api/v1/issues/{key}/status-change", map[string]any{"status": "todo"}, map[string]any{"status": "not-a-status", "include_children": true, "unlink_children": true}},
		{http.MethodPost, "/api/v2/issues/{key}/status-writes", map[string]any{"status": "todo", "expected_sequence": 0, "write_id": "414bdba8-1111-4111-8111-111111111111"}, map[string]any{"status": "not-a-status", "write_id": "invalid"}},
		{http.MethodPost, "/api/v1/issues/{key}/claim", map[string]any{}, map[string]any{"force": "invalid"}},
		{http.MethodDelete, "/api/v1/issues/{key}/claim", map[string]any{}, map[string]any{"actor": "invalid"}},
		{http.MethodPut, "/api/v2/issues/{key}/claim", map[string]any{}, map[string]any{"force": "invalid"}},
		{http.MethodDelete, "/api/v2/issues/{key}/claim", map[string]any{}, map[string]any{"actor": "invalid"}},
	} {
		t.Run(route.method+route.path, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			key := fmt.Sprintf("PRIV-%d", index+1)
			seedIssueWriteRow(t, database, key, "", "triage", "M", nil)
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			for _, body := range []map[string]any{route.body, route.invalid} {
				hidden := issueWriteRequest(t, mounted, "bob", route.method, strings.ReplaceAll(route.path, "{key}", key), body)
				missing := issueWriteRequest(t, mounted, "bob", route.method, strings.ReplaceAll(route.path, "{key}", "PRIV-999999"), body)
				requireEquivalentIssueWrite(t, hidden, missing, key)
				if hidden.Code < http.StatusBadRequest || hidden.Code >= http.StatusInternalServerError {
					t.Fatalf("hidden target was not refused safely: %d %s", hidden.Code, hidden.Body)
				}
			}
			var sequence int
			if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil || sequence != 0 {
				t.Fatalf("hidden write changed issue sequence to %d: %v", sequence, err)
			}
			inside := issueWriteRequest(t, mounted, "alice", route.method, strings.ReplaceAll(route.path, "{key}", key), route.body)
			requireTaken(t, "authorized issue write", inside, http.StatusOK)
		})
	}
}

func TestIssueWritesRefuseAHiddenTargetInTheOrderOfAMissingOne(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for relation, code := range map[string]string{
			"parent": "PARENT_INPUT", "blocked_by": "BLOCKED_BY_INPUT", "needs_add": "BLOCKED_BY_INPUT", "rank_before": "RANK_INPUT", "rank_after": "RANK_INPUT",
		} {
			t.Run(version+"/"+relation, func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				mounted := newRLSServer(t, database, true, testServerOptions{})
				seedIssueWriteRow(t, database, "PUB-1", "", "triage", "M", nil)
				seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "N", nil)
				body := func(key string, more map[string]any) map[string]any {
					fields := maps.Clone(more)
					switch relation {
					case "parent":
						fields[relation] = key
					case "blocked_by", "needs_add":
						fields[relation] = []string{key}
					case "rank_before":
						fields["rank"] = map[string]string{"before": key}
					case "rank_after":
						fields["rank"] = map[string]string{"after": key}
					}
					return fields
				}
				patch := func(person, key string, more map[string]any) *httptest.ResponseRecorder {
					return issueWriteRequest(t, mounted, person, http.MethodPatch, "/api/"+version+"/issues/PUB-1", body(key, more))
				}
				bodies := map[string]map[string]any{code: {}, "INVALID_ISSUE": {"title": "", "priority": 9}}
				everything := map[string]*httptest.ResponseRecorder{}
				for want, more := range bodies {
					everything[want] = patch("alice", "PRIV-999999", more)
				}
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
				for want, more := range bodies {
					hidden, missing := patch("bob", "PRIV-1", more), patch("bob", "PRIV-999999", more)
					requireEquivalentIssueWrite(t, hidden, missing, "PRIV-1")
					if got, _ := refusalOf(t, hidden); hidden.Code != http.StatusBadRequest || got != want {
						t.Errorf("a hidden target beside %v answers %d %s, want %s", more, hidden.Code, hidden.Body, want)
					}
					if everything := everything[want]; everything.Code != missing.Code || everything.Body.String() != missing.Body.String() {
						t.Errorf("a missing target beside %v answers %d %s to a caller who misses an issue, and %d %s to one who sees them all",
							more, missing.Code, missing.Body, everything.Code, everything.Body)
					}
				}
			})
		}
	}
}

func TestAnIssueCreateRefusesAHiddenTargetInTheOrderOfAMissingOne(t *testing.T) {
	const near = "Paint the harbour lamp before the winter storms arrive"
	for _, version := range []string{"v1", "v2"} {
		for relation, code := range map[string]string{"parent": "PARENT_INPUT", "blocked_by": "BLOCKED_BY_INPUT"} {
			t.Run(version+"/"+relation, func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueWriteProjects(t, database)
				mounted := newRLSServer(t, database, true, testServerOptions{})
				above := issueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUB", "title": near, "force": true})
				requireTaken(t, "file the issue that a title comes close to", above, http.StatusCreated)
				seedIssueWriteRowIn(t, database, "PRIV", "PRIV-10", decodeBody[model.Issue](t, above).Key, "triage", "N", new(0))
				tokens := map[string]string{"alice": personalTokenOwnedBy(t, database, "alice", model.ScopePerson), "bob": personalTokenOwnedBy(t, database, "bob", model.ScopePerson)}
				rows := map[string]struct {
					fields map[string]any
					code   string
				}{
					"a blank title":            {map[string]any{"title": ""}, "INVALID_ISSUE"},
					"a bad priority":           {map[string]any{"title": "Oil the north gate", "priority": 9}, ""},
					"a title near another":     {map[string]any{"title": near}, "POSSIBLE_DUPLICATE"},
					"nothing else to refuse":   {map[string]any{"title": "Oil the north gate"}, code},
					"the same, without a gate": {map[string]any{"title": near, "force": true}, code},
				}
				everything := map[string]*httptest.ResponseRecorder{}
				for _, private := range []bool{false, true} {
					if private {
						takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
					}
					for name, row := range rows {
						for _, signedIn := range []bool{true, false} {
							create := func(person, key string) *httptest.ResponseRecorder {
								body := maps.Clone(row.fields)
								body["project"], body[relation] = "PUB", key
								if relation == "blocked_by" {
									body[relation] = []string{key}
								}
								if signedIn {
									return issueWriteRequest(t, mounted, person, http.MethodPost, "/api/"+version+"/issues", body)
								}
								body["actor"] = sessionActor()
								return mounted.serve(t, brokerRequest(t, http.MethodPost, "/api/"+version+"/issues", body, "Bearer "+tokens[person], ""))
							}
							place := fmt.Sprintf("%s, signed in %t", name, signedIn)
							if !private {
								everything[place] = create("alice", "PRIV-999999")
								continue
							}
							missing, hidden, everything := create("bob", "PRIV-999999"), create("bob", "PRIV-10"), everything[place]
							requireEquivalentIssueWrite(t, hidden, missing, "PRIV-10")
							if missing.Code != everything.Code || missing.Body.String() != everything.Body.String() {
								t.Errorf("%s: a missing %s answers %d %s to a caller who misses an issue, and %d %s to one who sees them all",
									place, relation, missing.Code, missing.Body, everything.Code, everything.Body)
							}
							if got, _ := refusalOf(t, hidden); row.code != "" && got != row.code {
								t.Errorf("%s: a hidden %s answers %d %s, want %s", place, relation, hidden.Code, hidden.Body, row.code)
							}
						}
					}
				}
			})
		}
	}
}

func TestIssueAndClaimWriteEventsKeepTheWholeHiddenAncestorChain(t *testing.T) {
	for _, mode := range []string{"ordinary", "body-named-session"} {
		t.Run(mode, func(t *testing.T) {
			var authorizedAncestors [][]string
			for _, authorized := range []bool{true, false} {
				t.Run(fmt.Sprintf("ancestor-visible=%t", authorized), func(t *testing.T) {
					database := storetest.Open(t)
					seedIssueWriteProjects(t, database)
					seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
					seedIssueWriteRow(t, database, "PRIV-2", "PRIV-1", "triage", "B", nil)
					seedIssueWriteRow(t, database, "PUB-1", "PRIV-2", "triage", "C", nil)
					seedExec(t, database, "seed hidden blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
					mounted, writer := newIssueAncestorWriter(t, database, mode, authorized)
					requireIssueAncestorViewer(t, mounted, writer, authorized, []string{"PRIV-2", "PRIV-1"})
					for index, call := range []struct {
						method, path, event string
						body                map[string]any
					}{
						{http.MethodPatch, "/api/v1/issues/PUB-1", "issue.updated", map[string]any{"title": "Renamed visible issue"}},
						{http.MethodPost, "/api/v1/issues/PUB-1/claim", "issue.claimed", map[string]any{}},
						{http.MethodDelete, "/api/v1/issues/PUB-1/claim", "issue.released", map[string]any{}},
						{http.MethodPut, "/api/v2/issues/PUB-1/claim", "issue.claimed", map[string]any{}},
						{http.MethodDelete, "/api/v2/issues/PUB-1/claim", "issue.released", map[string]any{}},
					} {
						response := mounted.serve(t, writer.request(t, call.method, call.path, call.body))
						requireTaken(t, call.method+call.path, response, http.StatusOK)
						if !authorized && strings.Contains(response.Body.String(), "PRIV-") {
							t.Errorf("write answer exposes hidden ancestry: %s", response.Body)
						}
						issue := decodeBody[model.Issue](t, response)
						if !authorized && (issue.Parent != nil || issue.PriorityFrom != nil) {
							t.Errorf("write answer disclosed hidden parent or priority source: %s", response.Body)
						}
						if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
							t.Errorf("write lost inherited priority: %s", response.Body)
						}
						var actor model.Actor
						var payload model.IssueClaimEventPayload
						if err := database.Pool.QueryRow(t.Context(), `select actor, payload from events
							where issue_key = 'PUB-1' and type = $1 order by id desc limit 1`, call.event).Scan(&actor, &payload); err != nil {
							t.Fatal(err)
						}
						writer.requireActor(t, actor)
						if !slices.Equal(payload.Ancestors, []string{"PRIV-2", "PRIV-1"}) {
							t.Errorf("stored %s ancestry = %v, want [PRIV-2 PRIV-1]", call.event, payload.Ancestors)
						}
						var holder *model.Actor
						if err := database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = 'PUB-1'`).Scan(&holder); err != nil {
							t.Fatal(err)
						}
						if call.event == "issue.claimed" {
							if holder == nil || payload.Claim == nil || issue.Claim == nil {
								t.Fatalf("claim was not persisted and returned: holder %+v, payload %+v, issue %+v", holder, payload, issue)
							}
							writer.requireActor(t, *holder)
							writer.requireActor(t, payload.Claim.Actor)
							writer.requireActor(t, issue.Claim.Actor)
						} else if holder != nil || payload.Claim != nil || issue.Claim != nil {
							t.Fatalf("unclaimed issue retains a claim: holder %+v, payload %+v, issue %+v", holder, payload, issue)
						}
						if call.event == "issue.released" {
							if payload.Previous == nil {
								t.Fatalf("release lost the previous claim: %+v", payload)
							}
							writer.requireActor(t, payload.Previous.Actor)
						}
						if authorized {
							authorizedAncestors = append(authorizedAncestors, payload.Ancestors)
						} else if !slices.Equal(payload.Ancestors, authorizedAncestors[index]) {
							t.Errorf("writer visibility changed %s ancestry: authorized %v, restricted %v",
								call.event, authorizedAncestors[index], payload.Ancestors)
						}
					}
				})
				if authorized && len(authorizedAncestors) != 5 {
					t.Fatal("authorized counterpart did not complete every issue and claim write")
				}
			}
		})
	}
}

func TestForeignChildRefusalHidesPrivateKeysFromViewerWithoutProject(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "M", nil)
	seedIssueWriteRow(t, database, "PRIV-1", "PUB-1", "in_progress", "N", nil)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/PUB-1"
		outside := issueWriteRequest(t, mounted, "bob", http.MethodPatch, path, body)
		requireTaken(t, "refuse hidden foreign child", outside, http.StatusConflict)
		refusal := decodeBody[foreignChildOpenError](t, outside)
		if refusal.Code != "FOREIGN_CHILD_OPEN" || len(refusal.Issues) != 0 || strings.Contains(outside.Body.String(), "PRIV") {
			t.Fatalf("foreign-child refusal exposes hidden identity: %s", outside.Body)
		}
		inside := issueWriteRequest(t, mounted, "alice", http.MethodPatch, path, body)
		requireTaken(t, "authorized foreign child refusal", inside, http.StatusConflict)
		if got := decodeBody[foreignChildOpenError](t, inside); len(got.Issues) != 1 || got.Issues[0].Key != "PRIV-1" {
			t.Fatalf("authorized refusal lost foreign child: %s", inside.Body)
		}
	}
}

func TestIssueRankMovesKeepHiddenGlobalNeighboursAndTiedRows(t *testing.T) {
	for _, tied := range []bool{false, true} {
		t.Run(fmt.Sprint(tied), func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			seedIssueWriteRow(t, database, "PUB-1", "", "triage", "z", nil)
			seedIssueWriteRow(t, database, "PUB-2", "", "triage", "M", nil)
			rank := "N"
			if tied {
				rank = "M"
			}
			seedIssueWriteRow(t, database, "PRIV-1", "", "triage", rank, nil)
			seedIssueWriteRow(t, database, "PUB-3", "", "triage", "T", nil)
			seedExec(t, database, "make tied order deterministic", `update issues set created_at = '2026-01-01'::timestamptz + number * interval '1 second' + case when project_key = 'PRIV' then interval '1 hour' else interval '0' end`)
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			response := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"rank": map[string]string{"after": "PUB-2"}})
			requireTaken(t, "move next to a visible issue", response, http.StatusOK)
			var order []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(key order by rank, created_at, key collate "C") from issues`).Scan(&order); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(order, []string{"PUB-2", "PUB-1", "PRIV-1", "PUB-3"}) {
				t.Errorf("global order = %v, want [PUB-2 PUB-1 PRIV-1 PUB-3]", order)
			}
			if tied {
				var payload model.IssueEventPayload
				if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PRIV-1' and type = 'issue.updated'`).Scan(&payload); err != nil {
					t.Fatal(err)
				}
				if payload.Cause == nil || payload.Cause.Issue != "PUB-1" || !slices.Equal(payload.Changed, []string{"rank"}) {
					encoded, _ := json.Marshal(payload)
					t.Errorf("hidden tied-rank rewrite lost its event: %s", encoded)
				}
			}
			if strings.Contains(response.Body.String(), "PRIV-1") {
				t.Errorf("rank answer exposes hidden neighbour: %s", response.Body)
			}
		})
	}
}

func TestIssueWriteOwnerRulesAreRequired(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "M", nil)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "N", nil)
	ctx := store.WithOwnerRules(store.WithViewer(context.Background(), store.Viewer{Sees: []string{"PUB"}}), "PATCH /no-owner-rules", nil)
	ctx = withHeldViewer(ctx, model.Viewer{Sees: []string{"PUB"}})
	if _, err := mounted.served.ownerIssueRead(ctx, mounted.served.deps.Store.Pool, model.Issue{Key: "PUB-1"}); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared issue-record owner operation returned %v, want ErrOwnerRuleNotDeclared", err)
	}
}

func TestStatusChangeReplayProjectsRelationshipsWithTheCurrentViewer(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
			seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
			seedExec(t, database, "seed dependency carried by recovery", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
			path, method := "/api/v1/issues/PUB-1/status-change", http.MethodPost
			if version == "v2" {
				path, method = "/api/v2/issues/PUB-1", http.MethodPatch
			}
			body := map[string]any{"status": "todo", "include_children": true, "expected_sequence": 0}
			const key = "status-recovery-under-current-viewer"
			send := func() *httptest.ResponseRecorder {
				request := withPerson(brokerRequest(t, method, path, body, "", ""), "bob")
				request.Header.Set("Idempotency-Key", key)
				return mounted.serve(t, request)
			}
			first := send()
			requireTaken(t, "original keyed status change", first, http.StatusOK)
			if !strings.Contains(first.Body.String(), "PRIV-1") {
				t.Fatalf("authorized original answer has no relationship to project on replay: %s", first.Body)
			}
			loseAnswer(t, database, key)
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			mounted.awaitWork(t)
			before := lastEventID(t, database)
			replay := send()
			requireTaken(t, "replay a committed status change", replay, http.StatusOK)
			if !replayed(replay) || strings.Contains(replay.Body.String(), "PRIV-1") {
				t.Fatalf("recovery answer was not projected under the current viewer: %s", replay.Body)
			}
			answer := decodeBody[statusChangeAnswer](t, replay)
			if answer.Issue.ResolvedPriority == nil || *answer.Issue.ResolvedPriority != 1 || len(answer.Changed) == 0 {
				t.Fatalf("recovery projection removed a visible value or committed change: %s", replay.Body)
			}
			if after := lastEventID(t, database); after != before {
				t.Errorf("committed replay appended events: %d -> %d", before, after)
			}
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PUB")
			hiddenPath := send()
			missingRequest := withPerson(brokerRequest(t, method, strings.ReplaceAll(path, "PUB-1", "PRIV-999999"), body, "", ""), "bob")
			missingRequest.Header.Set("Idempotency-Key", key)
			missingPath := mounted.serve(t, missingRequest)
			if hiddenPath.Code != http.StatusNotFound || hiddenPath.Code != missingPath.Code || hiddenPath.Body.String() != missingPath.Body.String() {
				t.Fatalf("now-hidden replay path answered %d %s; missing path answered %d %s", hiddenPath.Code, hiddenPath.Body, missingPath.Code, missingPath.Body)
			}
			var attempt int
			if err := database.Pool.QueryRow(t.Context(), `select attempt from request_keys where idempotency_key = $1`, key).Scan(&attempt); err != nil || attempt != 1 {
				t.Fatalf("replay changed request-key attempt to %d: %v", attempt, err)
			}
		})
	}
}

func TestStatusChangeConflictsAndCascadesProjectHiddenBranches(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			mounted := newRLSServer(t, database, true, testServerOptions{parentStatusRuleProjects: []string{"PUB", "PRIV"}})
			seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
			seedIssueWriteRow(t, database, "PRIV-1", "PUB-1", "triage", "B", nil)
			seedIssueWriteRow(t, database, "PUB-2", "PRIV-1", "triage", "C", nil)
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			path, method := "/api/v1/issues/PUB-1/status-change", http.MethodPost
			if version == "v2" {
				path, method = "/api/v2/issues/PUB-1", http.MethodPatch
			}
			refused := issueWriteRequest(t, mounted, "bob", method, path, map[string]any{"status": "done", "dry_run": true})
			requireTaken(t, "refuse close above hidden open child", refused, http.StatusConflict)
			body := decodeBody[statusChangeConflict](t, refused)
			if body.Code != "PARENT_STATUS_CONFLICT" || len(body.Issues) != 0 || strings.Contains(refused.Body.String(), "PRIV-1") || strings.Contains(refused.Body.String(), "PUB-2") {
				t.Fatalf("status conflict exposed hidden branch: %s", refused.Body)
			}
			inside := issueWriteRequest(t, mounted, "alice", method, path, map[string]any{"status": "done", "dry_run": true})
			requireTaken(t, "authorized close conflict", inside, http.StatusConflict)
			if !strings.Contains(inside.Body.String(), "PRIV-1") {
				t.Fatalf("authorized conflict lost child: %s", inside.Body)
			}
			changed := issueWriteRequest(t, mounted, "bob", method, path, map[string]any{"status": "todo", "include_children": true})
			requireTaken(t, "cascade above hidden branch", changed, http.StatusOK)
			if strings.Contains(changed.Body.String(), "PRIV-1") || strings.Contains(changed.Body.String(), "PUB-2") {
				t.Fatalf("cascade exposed skipped branch: %s", changed.Body)
			}
			var untouched int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where key in ('PRIV-1', 'PUB-2') and status = 'triage'`).Scan(&untouched); err != nil || untouched != 2 {
				t.Fatalf("hidden branch left %d issues untouched, want 2: %v", untouched, err)
			}
		})
	}
}

func TestIssueOwnerOperationsPreserveHiddenChecksAndEffects(t *testing.T) {
	for _, scenario := range []string{"cycle", "wait cycle", "priority", "reopen"} {
		t.Run(scenario, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			mounted := newRLSServer(t, database, true, testServerOptions{parentStatusRuleProjects: []string{"PUB", "PRIV"}})
			var body map[string]any
			switch scenario {
			case "cycle":
				seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
				seedIssueWriteRow(t, database, "PRIV-1", "PUB-1", "triage", "B", nil)
				seedIssueWriteRow(t, database, "PUB-2", "PRIV-1", "triage", "C", nil)
				body = map[string]any{"parent": "PUB-2"}
			case "wait cycle":
				for _, key := range []string{"PUB-1", "PUB-2", "PRIV-1"} {
					seedIssueWriteRow(t, database, key, "", "triage", key, nil)
				}
				seedExec(t, database, "seed hidden dependency path", `insert into issue_links (issue_key, kind, target_key) values ('PUB-2', 'blocked_by', 'PRIV-1'), ('PRIV-1', 'blocked_by', 'PUB-1')`)
				body = map[string]any{"blocked_by": []string{"PUB-2"}}
			case "priority":
				seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", new(1))
				seedIssueWriteRow(t, database, "PRIV-1", "PUB-1", "triage", "B", nil)
				body = map[string]any{"priority": 2}
			case "reopen":
				seedIssueWriteRow(t, database, "PRIV-1", "", "done", "A", nil)
				seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "done", "B", nil)
				body = map[string]any{"status": "in_progress"}
			}
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			response := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1", body)
			want := http.StatusOK
			if scenario == "cycle" || scenario == "wait cycle" {
				want = http.StatusConflict
			}
			requireTaken(t, scenario, response, want)
			if strings.Contains(response.Body.String(), "PRIV-1") {
				t.Fatalf("owner operation exposed hidden key: %s", response.Body)
			}
			if scenario == "priority" {
				var priority int
				if err := database.Pool.QueryRow(t.Context(), `select priority from issue_resolved where issue_key = 'PRIV-1'`).Scan(&priority); err != nil || priority != 2 {
					t.Fatalf("hidden descendant priority = %d, want 2: %v", priority, err)
				}
				var payload model.IssueEventPayload
				if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PRIV-1' and type = 'issue.updated'`).Scan(&payload); err != nil || payload.ResolvedPriority == nil || *payload.ResolvedPriority != 2 {
					t.Fatalf("hidden inherited-priority event = %+v: %v", payload, err)
				}
			}
			if scenario == "reopen" {
				var open int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where key in ('PUB-1', 'PRIV-1') and status = 'in_progress' and closed_at is null`).Scan(&open); err != nil || open != 2 {
					t.Fatalf("reopen changed %d issues, want both: %v", open, err)
				}
				var events int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = 'PRIV-1'`).Scan(&events); err != nil || events == 0 {
					t.Fatalf("the hidden parent holds %d events, want its reopening: %v", events, err)
				}
				requireTaken(t, "rename the reopened issue", issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"title": "Renamed under a hidden parent"}), http.StatusOK)
			}
			requireIssueSideTables(t, database)
		})
	}
}

func requireIssueSideTables(t *testing.T, database *store.Store) {
	t.Helper()
	var stale string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(i.key || ' ' || wrong.held, ', ' order by i.key, wrong.held), '')
		from issues i cross join lateral (
			select 'newest event' as held where (select l.last_event_id from issue_last_event l where l.key = i.key)
				is distinct from (select max(e.id) from events e where e.issue_key = i.key)
			union all
			select 'folded title' where (select f.title_folded from issue_folds f where f.key = i.key) is distinct from issue_fold(i.title)
			union all
			select 'place among the issues with no event' where exists (select 1 from issues_never_appended n where n.key = i.key) <> (i.last_seq = 0)
		) wrong`).Scan(&stale); err != nil {
		t.Fatalf("read the tables kept beside issues: %v", err)
	}
	if stale != "" {
		t.Errorf("the write left these stale: %s", stale)
	}
}

func TestIssueWriterVisibilityDoesNotChangeStoredInheritance(t *testing.T) {
	type storedInheritance struct {
		Priority                            *int
		Source                              *string
		Repo                                *string
		MemberOwn, MemberInherited, Claimed bool
	}
	type storedPayload struct {
		Ancestors    []string `json:"ancestors"`
		ResolvedRepo *string  `json:"resolved_repo"`
	}
	for _, mode := range []string{"ordinary", "body-named-session"} {
		t.Run(mode, func(t *testing.T) {
			for _, operation := range []string{"create", "patch", "claim"} {
				t.Run(operation, func(t *testing.T) {
					var authorizedValues storedInheritance
					var authorizedPayload storedPayload
					for _, authorized := range []bool{true, false} {
						t.Run(fmt.Sprintf("ancestor-visible=%t", authorized), func(t *testing.T) {
							database := storetest.Open(t)
							seedIssueWriteProjects(t, database)
							seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
							seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
							seedExec(t, database, "set project-local repository defaults", `update projects set default_repo = case key when 'PUB' then 'example/public' else 'example/private' end`)
							seedExec(t, database, "set hidden source repository", `update issues set repo = 'example/source' where key = 'PRIV-1'`)
							seedExec(t, database, "seed live inherited priority", `insert into priority_nodes
								(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
								values ('priority', 'keep-the-service-running', 'priority', 'project', 'live',
									'{"title":"Keep the service running","owner":"alice","rank":"M"}', now(), '{"kind":"user","id":"alice"}', 0)`)
							seedExec(t, database, "seed priority relation on hidden ancestor", `insert into priority_tuples
								(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
								values ('issue', 'PRIV-1', 'advances', 'priority', 'keep-the-service-running', now(), '{"kind":"user","id":"alice"}', 0, true)`)
							seedExec(t, database, "advance project counter beyond seeded issue", `update projects set next_number = 2 where key = 'PUB'`)
							mounted, writer := newIssueAncestorWriter(t, database, mode, authorized)
							requireIssueAncestorViewer(t, mounted, writer, authorized, []string{"PRIV-1"})
							key, event := "PUB-1", "issue.updated"
							var response *httptest.ResponseRecorder
							switch operation {
							case "create":
								response = mounted.serve(t, writer.request(t, http.MethodPost, "/api/v2/issues",
									map[string]any{"project": "PUB", "title": "A visible child", "parent": "PUB-1", "force": true}))
								requireTaken(t, "create below visible child of hidden ancestor", response, http.StatusCreated)
								key, event = decodeBody[model.Issue](t, response).Key, "issue.created"
							case "patch":
								seedExec(t, database, "set a repository to clear", `update issues set repo = 'example/own' where key = 'PUB-1'`)
								response = mounted.serve(t, writer.request(t, http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"repo": nil, "priority": nil}))
								requireTaken(t, "write inherited fields", response, http.StatusOK)
							case "claim":
								response = mounted.serve(t, writer.request(t, http.MethodPut, "/api/v2/issues/PUB-1/claim", map[string]any{}))
								requireTaken(t, "claim an inherited issue", response, http.StatusOK)
								event = "issue.claimed"
							}
							issue := decodeBody[model.Issue](t, response)
							if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
								t.Errorf("write lost inherited priority: %s", response.Body)
							}
							if !authorized {
								for _, hidden := range []string{"PRIV-", "example/private", "example/source"} {
									if strings.Contains(response.Body.String(), hidden) {
										t.Errorf("write answer exposes hidden ancestor identity %q: %s", hidden, response.Body)
									}
								}
								if issue.PriorityFrom != nil {
									t.Errorf("write answer disclosed hidden priority source: %s", response.Body)
								}
								if operation == "create" {
									if issue.Parent == nil || *issue.Parent != "PUB-1" {
										t.Errorf("created child lost visible parent: %s", response.Body)
									}
								} else if issue.Parent != nil {
									t.Errorf("write answer disclosed hidden parent: %s", response.Body)
								}
							}
							var got storedInheritance
							if err := database.Pool.QueryRow(t.Context(), `select r.priority, r.priority_source, r.repo,
								m.own, m.inherited, m.claimed from issue_resolved r join priority_members m on m.issue_key = r.issue_key
								where r.issue_key = $1 and m.priority_id = 'keep-the-service-running'`, key).
								Scan(&got.Priority, &got.Source, &got.Repo, &got.MemberOwn, &got.MemberInherited, &got.Claimed); err != nil {
								t.Fatalf("read persisted inheritance after %s: %v", operation, err)
							}
							if got.Priority == nil || *got.Priority != 1 || got.Source == nil || *got.Source != "PRIV-1" ||
								got.Repo != nil || got.MemberOwn || !got.MemberInherited || got.Claimed != (operation == "claim") {
								t.Fatalf("stored inheritance after %s = %+v", operation, got)
							}
							var actor model.Actor
							var payload storedPayload
							if err := database.Pool.QueryRow(t.Context(), `select actor, payload from events
								where issue_key = $1 and type = $2 order by id desc limit 1`, key, event).Scan(&actor, &payload); err != nil {
								t.Fatal(err)
							}
							writer.requireActor(t, actor)
							if operation == "create" {
								if issue.CreatedBy == nil {
									t.Fatal("created issue has no actor")
								}
								writer.requireActor(t, *issue.CreatedBy)
							}
							var holder *model.Actor
							if err := database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = $1`, key).Scan(&holder); err != nil {
								t.Fatal(err)
							}
							if operation == "claim" {
								if holder == nil || issue.Claim == nil {
									t.Fatalf("claim was not persisted and returned: holder %+v, issue %+v", holder, issue)
								}
								writer.requireActor(t, *holder)
								writer.requireActor(t, issue.Claim.Actor)
							} else if holder != nil || issue.Claim != nil {
								t.Fatalf("unclaimed issue retains a claim: holder %+v, issue %+v", holder, issue)
							}
							wantAncestors := []string{"PRIV-1"}
							if operation == "create" {
								wantAncestors = []string{"PUB-1", "PRIV-1"}
							}
							if !slices.Equal(payload.Ancestors, wantAncestors) || payload.ResolvedRepo == nil || *payload.ResolvedRepo != "example/public" {
								t.Fatalf("stored %s payload lost complete ancestry or project repository: %+v", event, payload)
							}
							if authorized {
								authorizedValues, authorizedPayload = got, payload
							} else if !intPointersEqual(got.Priority, authorizedValues.Priority) || !stringPointersEqual(got.Source, authorizedValues.Source) ||
								!stringPointersEqual(got.Repo, authorizedValues.Repo) || got.MemberOwn != authorizedValues.MemberOwn ||
								got.MemberInherited != authorizedValues.MemberInherited || got.Claimed != authorizedValues.Claimed ||
								!slices.Equal(payload.Ancestors, authorizedPayload.Ancestors) || !stringPointersEqual(payload.ResolvedRepo, authorizedPayload.ResolvedRepo) {
								t.Fatalf("writer visibility changed persisted values: authorized %+v %+v, restricted %+v %+v",
									authorizedValues, authorizedPayload, got, payload)
							}
						})
					}
				})
			}
		})
	}
}

// changesNamed counts the events of an answer that name each field as changed.
func changesNamed(t *testing.T, body []byte) map[string]int {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	named := map[string]int{}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, member := range value {
				walk(member)
			}
		case map[string]any:
			if fields, listed := value["changed"].([]any); listed {
				for _, field := range fields {
					if name, text := field.(string); text {
						named[name]++
					}
				}
			}
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(answer)
	return named
}

func TestALimitedMembersSaveKeepsThePrioritiesItDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "ADVSAVE")
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", "ADVSAVE")
	goals := []string{"goal-above", "goal-first", "goal-second", "goal-third"}
	for _, goal := range goals {
		createTestPriority(t, f.handler, map[string]any{"id": goal, "title": "Title of " + goal}, accessOwner)
	}
	create := func(t *testing.T, title string, fields map[string]any) string {
		t.Helper()
		fields["project"], fields["title"], fields["force"] = "ADVSAVE", title, true
		return createdIssue(t, "file "+title, f.send(t, http.MethodPost, "/api/v1/issues", fields, accessOwner)).Key
	}
	parent := create(t, "Work above", map[string]any{"advances": goals[:1]})
	standing := func(t *testing.T, q store.Queryer, issue string) []string {
		t.Helper()
		var held []string
		if err := q.QueryRow(t.Context(), `select coalesce(array_agg(to_id order by to_id) filter (where asserted), '{}') from (
			select distinct on (to_id) to_id, asserted from priority_tuples
			where from_kind = 'issue' and from_id = $1 and kind = 'advances' order by to_id, seq desc) newest`, issue).Scan(&held); err != nil {
			t.Fatalf("read the priorities that %s states: %v", issue, err)
		}
		return held
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := create(t, "Work saved on "+version, map[string]any{"parent": parent, "advances": goals[1:3]})
			path := "/api/" + version + "/issues/" + issue
			read := func(t *testing.T, login string) model.Issue {
				t.Helper()
				response := f.send(t, http.MethodGet, path, nil, login)
				requireTaken(t, "read the issue as "+login, response, http.StatusOK)
				return decodeBody[model.Issue](t, response)
			}
			before := read(t, accessRestricted)
			if len(before.Advances) != 0 || before.AdvancesRevision != 0 {
				t.Fatalf("the limited member reads the priorities %v at revision %d, want none at 0", advanceEntries(before.Advances), before.AdvancesRevision)
			}
			renamed := "Renamed on " + version
			saved := f.send(t, http.MethodPatch, path, map[string]any{
				"title": renamed, "advances": ownAdvances(before.Advances), "advances_revision": before.AdvancesRevision,
			}, accessRestricted)
			requireTaken(t, "save the issue as the limited member read it", saved, http.StatusOK)
			events := f.send(t, http.MethodGet, path+"/events", nil, accessRestricted)
			requireTaken(t, "read the save's event as the limited member", events, http.StatusOK)
			for what, body := range map[string]string{"the save's answer": saved.Body.String(), "the issue's events": events.Body.String()} {
				if !strings.Contains(body, renamed) {
					t.Errorf("%s lacks the save itself: %s", what, body)
				}
				for _, goal := range goals {
					if strings.Contains(body, goal) {
						t.Errorf("%s shows the limited member the priority %s: %s", what, goal, body)
					}
				}
			}
			for what, target := range map[string]string{"the whole list": "", "a page of the list": "&limit=20"} {
				listed := f.send(t, http.MethodGet, "/api/"+version+"/issues?project=ADVSAVE"+target, nil, accessRestricted)
				requireTaken(t, "read "+what, listed, http.StatusOK)
				requirePriorities(t, what, listed.Body.Bytes(), false)
			}
			if got := standing(t, f.database.Pool, issue); !slices.Equal(got, goals[1:3]) {
				t.Errorf("after the limited member's first save the issue states %v, want %v", got, goals[1:3])
			}
			named := changesNamed(t, events.Body.Bytes())["advances"]
			changed := f.send(t, http.MethodPatch, path, map[string]any{"advances": goals[1:]}, accessOwner)
			requireTaken(t, "advance one more priority as the owner", changed, http.StatusOK)
			events = f.send(t, http.MethodGet, path+"/events", nil, accessRestricted)
			requireTaken(t, "read the change's event as the limited member", events, http.StatusOK)
			if body := events.Body.String(); changesNamed(t, events.Body.Bytes())["advances"] != named+1 || strings.Contains(body, "goal-") {
				t.Errorf("the limited member's events show no change of advances, or name a priority: %s", body)
			}

			// The next save is a plan's, which keeps what it changed for its reader and its undo.
			renamed += " again"
			answered := decodeBody[model.Issue](t, changed)
			var kept *goingplan.Effect
			plan := &goingRouteMutation{item: issue, fields: []string{"title", "advances"}, sequence: &answered.LastSeq,
				keep: func(_ context.Context, _ pgx.Tx, effect *goingplan.Effect, _ int) error {
					kept = effect
					return nil
				}}
			request := newDispatchRequest(t, http.MethodPatch, path, map[string]any{
				"title": renamed, "advances": []string{}, "advances_revision": before.AdvancesRevision,
			}, accessRestricted)
			again := httptest.NewRecorder()
			f.handler.ServeHTTP(again, request.WithContext(context.WithValue(request.Context(), goingMutationKey{}, plan)))
			requireTaken(t, "save the issue over a change of its priorities since the limited member read it", again, http.StatusOK)
			if kept == nil || !slices.Equal(kept.Fields, []string{"title"}) || strings.Contains(string(goingValue(kept)), "goal-") {
				t.Errorf("the plan keeps the effect %s, want a change of the title that names no priority", goingValue(kept))
			}
			after := read(t, accessOwner)
			if got, want := advanceEntries(after.Advances), []string{"goal-above inherited", "goal-first own", "goal-second own", "goal-third own"}; !slices.Equal(got, want) {
				t.Errorf("after the limited member's saves the issue advances %v, want %v", got, want)
			}
			if got := standing(t, f.database.Pool, issue); !slices.Equal(got, goals[1:]) {
				t.Errorf("after the limited member's saves the issue states %v, want %v", got, goals[1:])
			}
			promoted := "promoted-" + version + "@example.com"
			seedMember(t, f.database, f.deps, promoted, "restricted", "ADVSAVE")
			carried := read(t, promoted).AdvancesRevision
			seedMember(t, f.database, f.deps, promoted, "full", "")
			refused := f.send(t, http.MethodPatch, path, map[string]any{"advances": []string{}, "advances_revision": carried}, promoted)
			if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "ADVANCES_REVISION") {
				t.Errorf("a save read as a limited member and sent as a full one answers %d %s, want the 409 of its revision", refused.Code, refused.Body)
			}
			if got := standing(t, f.database.Pool, issue); !slices.Equal(got, goals[1:]) {
				t.Errorf("after the refused save the issue states %v, want %v", got, goals[1:])
			}

			tx, err := f.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if err := writeIssueAdvances(t.Context(), tx, issue, ownAdvances(after.Advances), ownAdvances(before.Advances),
				model.BrowserActor(accessRestricted), time.Now().UTC()); err != nil {
				t.Fatalf("control, write the same save against the stored list: %v", err)
			}
			if got := standing(t, tx, issue); len(got) != 0 {
				t.Errorf("control, a save that retracts by the stored list leaves %v, want nothing", got)
			}
			if err := plan.keepIssue(t.Context(), nil, "field", after, before, http.StatusOK); err != nil {
				t.Fatalf("control, keep the effect of the owner's read against the member's: %v", err)
			}
			if kept == nil || !slices.Contains(kept.Fields, "advances") || !strings.Contains(string(goingValue(kept)), goals[1]) {
				t.Errorf("control, a plan that compares the owner's read keeps %+v, want a change of advances that names %s", kept, goals[1])
			}
			if err := refuseAdvancesRevision(nil, after.AdvancesRevision, &before.AdvancesRevision, nil); err == nil {
				t.Errorf("control, a comparison of the limited member's revision %d with the issue's %d passes, want a refusal", before.AdvancesRevision, after.AdvancesRevision)
			}
		})
	}
}

// requirePriorities checks what every issue in an answer says of its priorities, and answers how many issues it holds.
func requirePriorities(t *testing.T, what string, body []byte, shown bool) int {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("%s: decode %s: %v", what, body, err)
	}
	issues := 0
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, member := range value {
				walk(member)
			}
		case map[string]any:
			if advances, holds := value["advances"]; holds {
				issues++
				listed, list := advances.([]any)
				revision, number := value["advances_revision"].(float64)
				if !list || !number || (len(listed) != 0) != shown || (revision != 0) != shown {
					t.Errorf("%s: %v advances %v at revision %v, want priorities shown=%t", what, value["key"], advances, value["advances_revision"], shown)
				}
			}
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(answer)
	if issues == 0 {
		t.Errorf("%s holds no issue: %s", what, body)
	}
	if strings.Contains(string(body), "goal-") != shown {
		t.Errorf("%s names a priority: %t, want %t: %s", what, !shown, shown, body)
	}
	return issues
}

type issuePriorityFixture struct {
	accessFixture
	project string
}

func newIssuePriorityFixture(t *testing.T, project string, options testServerOptions) issuePriorityFixture {
	t.Helper()
	f := issuePriorityFixture{accessFixture: newAccessFixture(t, options), project: project}
	f.accessFixture.project(t, project)
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", project)
	for _, goal := range []string{"goal-above", "goal-own"} {
		createTestPriority(t, f.handler, map[string]any{"id": goal, "title": "Title of " + goal}, accessOwner)
	}
	return f
}

func (f issuePriorityFixture) family(t *testing.T, name string) (parent, issue string) {
	t.Helper()
	create := func(fields map[string]any) string {
		t.Helper()
		fields["project"], fields["force"] = f.project, true
		return createdIssue(t, "file "+name, f.send(t, http.MethodPost, "/api/v1/issues", fields, accessOwner)).Key
	}
	parent = create(map[string]any{"title": "Work above " + name, "advances": []string{"goal-above"}})
	return parent, create(map[string]any{"title": name, "parent": parent, "advances": []string{"goal-own"}})
}

func TestALimitedMemberReadsNoPriorityInTheAnswerOfAnIssueWrite(t *testing.T) {
	t.Parallel()
	f := newIssuePriorityFixture(t, "ADVANSWER", testServerOptions{parentStatusRuleProjects: []string{"ADVANSWER"}})
	for _, version := range []string{"v1", "v2"} {
		for _, login := range []string{accessRestricted, accessFull} {
			t.Run(version+"/"+login, func(t *testing.T) {
				parent, issue := f.family(t, "Work of "+login+" on "+version)
				path := "/api/" + version + "/issues/" + issue
				send := func(what, method, target string, body any) int {
					t.Helper()
					response := f.send(t, method, target, body, login)
					requireTaken(t, what, response, http.StatusOK)
					return requirePriorities(t, what, response.Body.Bytes(), login == accessFull)
				}
				claim := http.MethodPost
				if version == "v2" {
					claim = http.MethodPut
				}
				send("rename", http.MethodPatch, path, map[string]any{"title": "Renamed by " + login})
				send("claim", claim, path+"/claim", map[string]any{})
				send("a claim already held", claim, path+"/claim", map[string]any{})
				send("release", http.MethodDelete, path+"/claim", nil)
				if version == "v2" {
					held := f.send(t, http.MethodGet, path, nil, login)
					requireTaken(t, "read the issue's sequence", held, http.StatusOK)
					send("status write", http.MethodPost, path+"/status-writes", map[string]any{
						"status": "in_progress", "expected_sequence": decodeBody[model.Issue](t, held).LastSeq, "write_id": uuid.NewString(),
					})
					return
				}
				send("status change, dry run", http.MethodPost, path+"/status-change", map[string]any{"status": "in_progress", "dry_run": true})
				send("status change", http.MethodPost, path+"/status-change", map[string]any{"status": "in_progress"})
				requireTaken(t, "close the family", f.send(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
					map[string]any{"status": "done", "include_children": true}, accessOwner), http.StatusOK)
				if issues := send("reopen below a closed issue", http.MethodPost, path+"/status-change", map[string]any{"status": "in_progress"}); issues != 3 {
					t.Errorf("the reopen answers %d issues, want the named one, its entry and the entry of the issue reopened above it", issues)
				}
			})
		}
	}
}

func TestAKeptIssueAnswerShowsNoPriorityToAMemberSinceLimited(t *testing.T) {
	t.Parallel()
	f := newIssuePriorityFixture(t, "ADVKEPT", testServerOptions{})
	for index, write := range []struct {
		name, method, version, suffix string
		body                          map[string]any
	}{
		{"v1 PATCH", http.MethodPatch, "v1", "", map[string]any{"title": "Renamed under a key"}},
		{"v2 PATCH", http.MethodPatch, "v2", "", map[string]any{"title": "Renamed under a key"}},
		{"v1 claim", http.MethodPost, "v1", "/claim", map[string]any{}},
		{"v1 status change", http.MethodPost, "v1", "/status-change", map[string]any{"status": "in_progress"}},
	} {
		t.Run(write.name, func(t *testing.T) {
			login, key := fmt.Sprintf("turning-%d@example.com", index), fmt.Sprintf("kept-priorities-%d", index)
			seedMember(t, f.database, f.deps, login, "full", f.project)
			_, issue := f.family(t, "Work kept for "+write.name)
			target := "/api/" + write.version + "/issues/" + issue + write.suffix
			first := keyedRequest(t, f.handler, write.method, target, write.body, login, key)
			requireTaken(t, "write as a full member", first, http.StatusOK)
			held := requirePriorities(t, "the first answer", first.Body.Bytes(), true)
			f.makeRestricted(t, login)
			replayed := keyedRequest(t, f.handler, write.method, target, write.body, login, key)
			requireTaken(t, "send the write again as a limited member", replayed, http.StatusOK)
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the repeat was not answered from the kept answer: %v", replayed.Header())
			}
			if issues := requirePriorities(t, "the kept answer", replayed.Body.Bytes(), false); issues != held {
				t.Errorf("the kept answer holds %d issues, want %d", issues, held)
			}
		})
	}
}

func TestALimitedMembersSocketReadsNoPriorityOfAnIssueEvent(t *testing.T) {
	t.Parallel()
	f := newIssuePriorityFixture(t, "ADVLIVE", testServerOptions{lifetime: t.Context(), relay: true})
	_, issue := f.family(t, "Work watched on a socket")
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=issue-priority-test", asUser(login)).
			servedBy(f.database).read()
	}
	// GET /ws/live refuses a member who is limited already.
	seedMember(t, f.database, f.deps, accessRestricted, "full", "")
	readers := []string{accessRestricted, accessFull}
	live, resuming := map[string]*socketClient{}, map[string]*socketClient{}
	for _, login := range readers {
		live[login], resuming[login] = dial(t, login), dial(t, login)
	}
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", "")
	var since int64
	for _, login := range readers {
		since = subscribeEvents(t, live[login], "events", nil)
	}
	const renamed = "Renamed for the socket"
	requireTaken(t, "rename the issue", f.send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": renamed}, accessOwner), http.StatusOK)
	check := func(t *testing.T, client *socketClient, login string) {
		t.Helper()
		for {
			_, event := eventOfType(t, client, "events", "issue.updated")
			if event.IssueKey != nil && *event.IssueKey == issue && strings.Contains(string(event.Payload), renamed) {
				requirePriorities(t, "the event as "+login, event.Payload, login == accessFull)
				return
			}
		}
	}
	for _, login := range readers {
		t.Run(login+"/live", func(t *testing.T) { check(t, live[login], login) })
		t.Run(login+"/resumed", func(t *testing.T) {
			if start := subscribeEventsStart(t, resuming[login], "events", &since); !start.ReplayComplete {
				t.Fatalf("the resumed read did not replay committed positions: %+v", start)
			}
			check(t, resuming[login], login)
		})
	}
}

func TestNewIssueRankCountsVisibleDescendantsAcrossAHiddenBranch(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "M", nil)
	seedIssueWriteRow(t, database, "PRIV-1", "PUB-1", "triage", "N", nil)
	seedIssueWriteRow(t, database, "PUB-2", "PRIV-1", "triage", "T", nil)
	seedIssueWriteRow(t, database, "PUB-3", "", "triage", "Z", nil)
	seedExec(t, database, "advance project number after seeded descendants", `update projects set next_number = 4 where key = 'PUB'`)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	response := issueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/v2/issues",
		map[string]any{"project": "PUB", "title": "Placed after every open descendant", "parent": "PUB-1", "force": true})
	requireTaken(t, "create below the whole subtree", response, http.StatusCreated)
	issue := decodeBody[model.Issue](t, response)
	if issue.Rank <= "T" || issue.Rank >= "Z" {
		t.Errorf("new child rank = %q, want after descendant T and before Z", issue.Rank)
	}
	if strings.Contains(response.Body.String(), "PRIV-1") {
		t.Errorf("rank placement exposed hidden branch: %s", response.Body)
	}
}

func TestListedIssueCloseKeepsItsAdmittedPrechecks(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	key := rig.issue(t, privateTestProject, "A listed issue to close", nil)
	rig.makePrivate(t)
	token := rig.namingTokenOf(unlistedPerson)
	first := rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"status": "done", "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
	requireTaken(t, "close by its existing listed-project admission", first, http.StatusOK)
	if issue := decodeBody[model.Issue](t, first); issue.Status != "done" || issue.ClosedAt == nil {
		t.Fatalf("listed close did not persist: %s", first.Body)
	}
	read := rig.send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil)
	requireTaken(t, "listed close does not widen ordinary reads", read, http.StatusNotFound)
}

func TestAListedCloseReadsTheChecksThatItsWriteConfirms(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }))
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	setDefaultRepository(t, rig.handler, privateTestProject, closeCheckRepo)
	unpassed := rig.issue(t, privateTestProject, "A merged listed issue with no result", nil)
	passed := rig.issue(t, privateTestProject, "A merged listed issue whose check passes", nil)
	for _, key := range []string{unpassed, passed} {
		closeCheckDocument(t, rig.handler, key, ciCheckBlock("k1", ciCheckOrdinary))
	}
	closeCheckStoredMerge(t, rig.database, unpassed)
	writePullRequestHeads(t, rig.database, pullRequestHead{
		repo: closeCheckRepo, number: 13, state: "merged", issue: passed, mergedAt: &mergedHeadsAt,
	})
	closeCheckResult(t, rig.handler, passed, "k1", "pass", fmt.Sprintf("%040d", 13))
	rig.makePrivate(t)
	token := rig.namingTokenOf(unlistedPerson)
	closeIt := func(key string) *httptest.ResponseRecorder {
		return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"status": "done", "actor": model.Actor{Kind: "session", ID: brokerTestSession}})
	}
	closeCheckRefusal(t, closeIt(unpassed), http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)")
	closeCheckStatus(t, rig.database, unpassed, "triage", false)
	requireTaken(t, "close the issue whose check passes", closeIt(passed), http.StatusOK)
	closeCheckStatus(t, rig.database, passed, "done", true)
}

func TestHiddenIssueEdgesRemainInEventsAndLeaveProjectedChangeAnswers(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
	seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	seedExec(t, database, "seed a hidden blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	renamed := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"title": "Renamed child"})
	requireTaken(t, "rename a child with hidden edges", renamed, http.StatusOK)
	var payload model.IssueEventPayload
	if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PUB-1' and type = 'issue.updated' order by id desc limit 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(payload.BlockedBy, []string{"PRIV-1"}) || payload.Parent == nil || *payload.Parent != "PRIV-1" ||
		!slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool { return ref.Kind == "issue" && ref.ID == "PRIV-1" }) {
		t.Fatalf("stored issue event lost full hidden edges: %+v", payload)
	}
	beforeRemoval := issueBoundaryRevisionOf(t, database, "PUB-1")
	removed := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1",
		map[string]any{"needs_remove": []string{"PRIV-1"}})
	requireTaken(t, "ignore a guessed hidden blocker removal", removed, http.StatusOK)
	change := decodeBody[issuePatchAnswer](t, removed)
	if change.NeedsChange == nil || len(change.NeedsChange.Removed) != 0 || strings.Contains(removed.Body.String(), "PRIV-1") {
		t.Fatalf("needs-change answer exposed a hidden key: %s", removed.Body)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from issue_links where issue_key = 'PUB-1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("hidden blocker removal left %d links, want the held link: %v", count, err)
	}
	if afterRemoval := issueBoundaryRevisionOf(t, database, "PUB-1"); afterRemoval != beforeRemoval {
		t.Fatalf("hidden-only removal changed the issue or its events: before %+v, after %+v", beforeRemoval, afterRemoval)
	}
	detached := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"parent": nil})
	requireTaken(t, "detach from a hidden parent", detached, http.StatusOK)
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = 'PRIV-1' and type = 'child.removed'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("hidden parent has %d removal events, want 1: %v", count, err)
	}
}

func TestAParentTooDeepRefusalCountsNoUnseenIssue(t *testing.T) {
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	chain := func(root string, first, links int) string {
		t.Helper()
		seedIssueWriteRow(t, database, root, "", "triage", "M"+root, nil)
		parent := root
		for number := first; number < first+links; number++ {
			key := fmt.Sprintf("PUB-%d", number)
			seedIssueWriteRow(t, database, key, parent, "triage", "M"+key, nil)
			parent = key
		}
		return parent
	}
	underUnseen := chain("PRIV-1", 101, parentDepthCap)
	underSeen := chain("PUB-200", 201, parentDepthCap)
	seedIssueWriteRow(t, database, "PUB-300", "", "triage", "MPUB-300", nil)
	seedIssueWriteRow(t, database, "PRIV-300", "PUB-300", "triage", "MPRIV-300", nil)
	seedIssueWriteRow(t, database, "PUB-400", "", "triage", "MPUB-400", nil)
	seedIssueWriteRow(t, database, "PUB-401", "PUB-400", "triage", "MPUB-401", nil)
	const counted, withheld = " 33 links below", "more than 32 links below"
	scenarios := []struct {
		name, method, path string
		body               map[string]any
		everyIssue         string
	}{
		{"create below an unseen root", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUB", "title": "Too deep", "parent": underUnseen, "force": true}, withheld},
		{"create below seen issues", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUB", "title": "Too deep", "parent": underSeen, "force": true}, withheld},
		{"move below an unseen root", http.MethodPatch, "/api/v1/issues/PUB-400", map[string]any{"parent": "PUB-131"}, counted},
		{"move with an unseen child", http.MethodPatch, "/api/v1/issues/PUB-300", map[string]any{"parent": "PUB-231"}, counted},
		{"move below seen issues", http.MethodPatch, "/api/v1/issues/PUB-400", map[string]any{"parent": "PUB-231"}, counted},
	}
	requireRefusals := func(stage, person string, seesEveryRow bool) {
		t.Helper()
		for _, scenario := range scenarios {
			text := scenario.everyIssue
			if !seesEveryRow {
				text = withheld
			}
			refused := issueWriteRequest(t, mounted, person, scenario.method, scenario.path, scenario.body)
			if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "PARENT_INPUT") || !strings.Contains(refused.Body.String(), text) {
				t.Errorf("%s, %s as %s: %d %s, want 409 PARENT_INPUT saying %q", stage, scenario.name, person, refused.Code, refused.Body, text)
			}
		}
	}
	requireRefusals("while public", "bob", true)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	requireRefusals("once private", "bob", false)
	requireRefusals("once private", "alice", false)
}
