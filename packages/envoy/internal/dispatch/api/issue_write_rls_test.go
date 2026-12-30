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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestAStatusChangesAnswerAsksOnceWhichIssuesItsCallerSees(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	counter := &statementCounter{}
	mounted := newRLSServer(t, database, true, testServerOptions{tracer: counter})
	hidden, visible := "PRIV-1", "PUB-1"
	for rank, key := range map[string]string{"A": hidden, "B": visible, "C": "PUB-2", "D": "PUB-3"} {
		seedIssueWriteRow(t, database, key, "", "triage", rank, nil)
	}
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	mounted.awaitWork(t)
	ctx := withRequestViewer(mounted.served.requestContext(t.Context()), model.BrowserActor("bob"))
	if _, err := mounted.served.requestViewer(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(key string, parent *string) *model.Issue {
		return &model.Issue{Key: key, Parent: parent, Needs: []string{hidden, visible}, UnmetBlockers: []string{hidden}}
	}
	named := read(visible, &hidden)
	entries := []statusChangeEntry{
		{Key: visible, Parent: &hidden, Issue: named},
		{Key: hidden, Parent: &visible, Issue: read(hidden, &visible)},
		{Key: "PUB-2", Parent: &visible, Issue: read("PUB-2", &visible)},
		{Key: "PUB-3", Parent: &hidden},
	}
	since := counter.mark()
	changed := mounted.served.projectStatusChangeKeys(ctx, named, entries)
	asked := 0
	counter.mu.Lock()
	for _, statement := range counter.sent[since:] {
		if strings.Contains(statement.sql, `from unnest($1::text[]) with ordinality k(key, ordinality)`) {
			asked++
		}
	}
	counter.mu.Unlock()
	if asked != 1 {
		t.Errorf("the answer of a status change that changed %d issues asks %d times which issues its caller sees, want once", len(entries), asked)
	}
	keys := make([]string, len(changed))
	for index, entry := range changed {
		keys[index] = entry.Key
		if entry.Parent != nil && *entry.Parent != visible {
			t.Errorf("the entry of %s names the parent %s, which its caller does not see", entry.Key, *entry.Parent)
		}
	}
	if want := []string{visible, "PUB-2", "PUB-3"}; !slices.Equal(keys, want) {
		t.Fatalf("the answer names the changed issues %v, want the visible ones, %v", keys, want)
	}
	if changed[1].Parent == nil {
		t.Error("the entry of PUB-2 lost its visible parent")
	}
	for _, issue := range []*model.Issue{named, changed[1].Issue} {
		if issue.Parent != nil && *issue.Parent != visible || !slices.Equal(issue.Needs, []string{visible}) || len(issue.UnmetBlockers) != 0 {
			t.Errorf("the answer's issue %s names parent %q, needs %v and unmet blockers %v, want its visible ones alone", issue.Key, deref(issue.Parent), issue.Needs, issue.UnmetBlockers)
		}
	}
	if entries[0].Parent != &hidden || len(entries) != 4 || entries[1].Key != hidden {
		t.Errorf("the answer changed the entries that its caller holds: %+v", entries)
	}
}

func TestARankOrdersEventIsAppendedAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	for rank, key := range map[string]string{"Y": "PRIV-1", "P": "PRIV-2", "X": "PUB-1", "C": "PUB-2"} {
		seedIssueWriteRow(t, database, key, "", "todo", rank, new(3))
	}
	seedExec(t, database, "the ranked issues and a hidden blocker", `
		update issues set labels = '{legion}';
		insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
	seedExec(t, database, "a note of the role that appends each event of a project", `
		create table project_event_roles (project text not null, role text not null);
		grant insert on project_event_roles to dispatch_app;
		create function note_project_event_role() returns trigger language plpgsql as $$
		begin
			insert into project_event_roles values (new.project_key, current_user);
			return new;
		end $$;
		create trigger note_project_event_role after insert on events
			for each row when (new.type = 'project.updated') execute function note_project_event_role()`)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	mounted.awaitWork(t)
	seedExec(t, database, "forget the events before the write", `truncate project_event_roles`)
	moved := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"rank": map[string]string{"before": "PUB-2"}})
	requireTaken(t, "move an issue whose hidden blocker takes its rank", moved, http.StatusOK)
	var owner string
	var projects, roles []string
	if err := database.Pool.QueryRow(t.Context(), `select current_user::text, coalesce(array_agg(distinct project), '{}'), coalesce(array_agg(distinct role), '{}') from project_event_roles`).Scan(&owner, &projects, &roles); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(projects, "PRIV") {
		t.Fatalf("the move appended rank orders of %v, want one of the hidden project PRIV", projects)
	}
	if !slices.Equal(roles, []string{owner}) {
		t.Errorf("the rank orders of %v were appended as %v, want the tables' owner %s alone", projects, roles, owner)
	}
}

func requireProvenSessions(t *testing.T, rig *privateProjectRig, projects ...string) {
	t.Helper()
	for _, project := range projects {
		requireTaken(t, "require proven sessions in "+project, rig.asPerson(t, http.MethodPut,
			"/api/v1/projects/"+project+"/proven-sessions", map[string]any{}), http.StatusOK)
	}
}

func TestARefusedParentChangeTellsNothingOfAnUnseenParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const unseenTitle = "Private parent"
	unseen := rig.issue(t, privateTestProject, unseenTitle, nil)
	seen := rig.issue(t, brokerTestProject, "Public parent", nil)
	target := rig.issue(t, brokerTestProject, "Another parent", nil)
	requireProvenSessions(t, rig, brokerTestProject)
	refused := func(version, under string, parent any) string {
		t.Helper()
		fields := map[string]any{"labels": []string{"legion"}}
		if under != "" {
			fields["parent"] = under
		}
		key := rig.issue(t, brokerTestProject, "Legion issue", fields)
		response := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"parent": parent})
		requireRefused(t, response, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
		return strings.ReplaceAll(response.Body.String(), key, "KEY")
	}
	versions := []string{"v1", "v2"}
	roots, children := map[string]string{}, map[string]string{}
	for _, version := range versions {
		roots[version], children[version] = refused(version, "", target), refused(version, seen, target)
	}
	rig.makePrivate(t)
	for _, version := range versions {
		if got := refused(version, "", target); got != roots[version] || !strings.Contains(got, "KEY stays a root: ") {
			t.Errorf("%s: once another project is private a root's refusal reads %s, want %s", version, got, roots[version])
		}
		if got := refused(version, seen, target); got != children[version] || !strings.Contains(got, "KEY keeps its parent: ") {
			t.Errorf("%s: under a parent the writer sees the refusal reads %s, want %s", version, got, children[version])
		}
		for what, parent := range map[string]any{"moving": target, "clearing": nil} {
			got := refused(version, unseen, parent)
			if !strings.Contains(got, "KEY keeps its place in the tree: ") {
				t.Errorf("%s: %s an issue under an unseen parent reads %s", version, what, got)
			}
			for _, secret := range []string{unseen, unseenTitle, brokerTestPerson} {
				if strings.Contains(got, secret) {
					t.Errorf("%s: %s an issue under an unseen parent tells %q of it: %s", version, what, secret, got)
				}
			}
		}
	}
}

func TestUnlinkingChildrenJudgesNoUnseenLegionChild(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Public parent", nil)
	unseen := rig.issue(t, privateTestProject, "Private Legion child", map[string]any{"parent": parent, "labels": []string{"legion"}})
	rig.makePrivate(t)
	unlink := func(what string) string {
		t.Helper()
		response := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
			map[string]any{"status": "done", "unlink_children": true, "dry_run": true})
		if body := response.Body.String(); strings.Contains(body, unseen) || strings.Contains(body, "keeps its parent") {
			t.Errorf("%s: closing %s tells of its unseen child: status=%d %s", what, parent, response.Code, body)
		}
		return fmt.Sprintf("%d %s", response.Code, response.Body)
	}
	before := unlink("before proven sessions")
	requireProvenSessions(t, rig, brokerTestProject, privateTestProject)
	if after := unlink("with proven sessions"); after != before {
		t.Errorf("with proven sessions the close answers %s, want %s as before", after, before)
	}
	inside := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
		map[string]any{"status": "done", "unlink_children": true, "dry_run": true})
	if !strings.Contains(inside.Body.String(), unseen) {
		t.Fatalf("a member's close does not list the child, so the test shows nothing: status=%d %s", inside.Code, inside.Body)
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
