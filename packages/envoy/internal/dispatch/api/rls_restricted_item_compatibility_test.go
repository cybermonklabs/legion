package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type compatibilityHiddenTuple struct {
	method, pattern, drive, caller string
	sessions, private              bool
}

type compatibilityHiddenCase struct {
	relation string
	status   int
	code     string
}

var compatibilityHiddenCases = map[compatibilityHiddenTuple]compatibilityHiddenCase{
	{http.MethodPost, "/api/v1/search-records/{id}/opened-hits", "POST /api/v1/search-records/{id}/opened-hits", "restricted-member", false, false}: {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v1/search-records/{id}/opened-hits", "POST /api/v1/search-records/{id}/opened-hits", "restricted-member", false, true}:  {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v1/search-records/{id}/opened-hits", "POST /api/v1/search-records/{id}/opened-hits", "restricted-member", true, false}:  {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v1/search-records/{id}/opened-hits", "POST /api/v1/search-records/{id}/opened-hits", "restricted-member", true, true}:   {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v2/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits", "restricted-member", false, false}: {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v2/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits", "restricted-member", false, true}:  {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v2/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits", "restricted-member", true, false}:  {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},
	{http.MethodPost, "/api/v2/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits", "restricted-member", true, true}:   {"search_records", http.StatusForbidden, "SEARCH_RECORD_NOT_YOURS"},

	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept", "restricted-member", false, false}: {"messages", http.StatusForbidden, "ACCEPT_FORBIDDEN"},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept", "restricted-member", false, true}:  {"messages", http.StatusForbidden, "ACCEPT_FORBIDDEN"},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept", "restricted-member", true, false}:  {"messages", http.StatusOK, ""},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept", "restricted-member", true, true}:   {"messages", http.StatusOK, ""},

	{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", "PUT /api/v2/messages/{id}/deliveries/{attempt}/state", "restricted-member", false, false}: {"messages", http.StatusForbidden, "ACCEPT_FORBIDDEN"},
	{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", "PUT /api/v2/messages/{id}/deliveries/{attempt}/state", "restricted-member", false, true}:  {"messages", http.StatusForbidden, "ACCEPT_FORBIDDEN"},
	{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", "PUT /api/v2/messages/{id}/deliveries/{attempt}/state", "restricted-member", true, false}:  {"messages", http.StatusOK, ""},

	{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}: message", "restricted-member", false, false}:                               {"messages", http.StatusOK, ""},
	{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}: message dismissed as the page drew it", "restricted-member", false, false}: {"messages", http.StatusOK, ""},
	{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}: message dismissed as the page drew it", "restricted-member", false, true}:  {"messages", http.StatusOK, ""},
}

func compatibilityHiddenCaseFor(drive compatibilityDrive, caller string, sessions, private bool) (compatibilityHiddenCase, bool) {
	entry, found := compatibilityHiddenCases[compatibilityHiddenTuple{drive.route.Method, drive.route.Pattern, drive.name, caller, sessions, private}]
	return entry, found
}

func requireCompatibilityOwnerOutcome(t *testing.T, answer *httptest.ResponseRecorder, entry compatibilityHiddenCase) {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatalf("read the original owner answer: %v", err)
	}
	if answer.Code != entry.status || body.Code != entry.code {
		t.Fatalf("original owner answer is %d %s, want %d code %q", answer.Code, answer.Body, entry.status, entry.code)
	}
}

func (world *compatibilityWorld) requireHiddenCompatibilityFixture(t *testing.T, drive compatibilityDrive, sent tourRequest, previous, projects []string) {
	t.Helper()
	actor, _, err := world.tour.served.optionalActor(world.tour.request(t, drive.route, sent, ""))
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := access.Resolve(t.Context(), world.tour.database.Pool, actor)
	if err != nil || !viewer.Restricted || viewer.Open || viewer.Person != compatibilityRestricted {
		t.Fatalf("hidden fixture's actual credential resolves to %+v (%v), want the restricted person", viewer, err)
	}
	person := "person:" + viewer.Person
	if strings.Contains(drive.route.Pattern, "/search-records/") {
		var kind, caller, maker string
		var project *string
		var filters []string
		var truncated bool
		err := world.tour.database.Pool.QueryRow(t.Context(), `select caller_kind, caller_id, maker_key,
			maker_project_key, filter_project_keys, filter_projects_truncated
			from search_records where id = $1::uuid`, sent.Path["id"]).Scan(&kind, &caller, &maker, &project, &filters, &truncated)
		if err != nil || kind != "user" || caller != "alice" || maker != "person:alice" || maker == person ||
			project != nil || filters == nil || len(filters) != 0 || truncated {
			t.Fatalf("hidden search fixture: caller=%s/%s maker=%q project=%v filters=%v truncated=%t (%v); want alice's unfiltered projectless search, not %s, grants %v",
				kind, caller, maker, project, filters, truncated, err, person, projects)
		}
		t.Logf("owner fixture: search %s has no project/filter and maker %s, excluding %s despite grants %v", sent.Path["id"], maker, person, projects)
		return
	}
	var project *string
	var owner, writer, authorKind, authorID, authorOwner, target string
	var parties []string
	var direct bool
	err = world.tour.database.Pool.QueryRow(t.Context(), `select project_key, coalesce(owner, ''), coalesce(writer_person, ''),
		author->>'kind', author->>'id', coalesce(author->>'owner', ''), parties, target,
		issue_key is null and broadcast_id is null and in_reply_to is null
		from messages where id = $1::uuid`, sent.Path["id"]).Scan(&project, &owner, &writer, &authorKind, &authorID, &authorOwner, &parties, &target, &direct)
	if err != nil || authorKind != "user" || authorID != "alice" || authorOwner == viewer.Person ||
		writer != "alice" || owner == person || slices.Contains(parties, person) || target != "session:"+tourRecipient || !direct {
		t.Fatalf("hidden message fixture: project=%v owner=%q writer=%q author=%s/%s owner=%q parties=%v target=%q direct=%t (%v); want alice's direct words excluding %s",
			project, owner, writer, authorKind, authorID, authorOwner, parties, target, direct, err, person)
	}
	if project == nil {
		if owner != "person:alice" || !slices.Contains(parties, "person:alice") {
			t.Fatalf("projectless message owner=%q parties=%v, want alice's stamped person ownership", owner, parties)
		}
	} else if *project == "" || slices.Contains(projects, *project) || !slices.Contains(previous, *project) {
		t.Fatalf("message project %q is not a previous fixture project excluded from current grants %v (previous %v); a readable target must retain owner/request equality", *project, projects, previous)
	}
	if strings.Contains(drive.route.Pattern, "/deliveries/") && sent.Path["attempt"] != "1" {
		t.Fatalf("the direct fixture names attempt %q, want its original attempt 1", sent.Path["attempt"])
	}
	t.Logf("owner fixture: message %s project=%v versus current grants %v, writer=%s author=%s/%s parties=%v exclude %s",
		sent.Path["id"], project, projects, writer, authorKind, authorID, parties, person)
}

func (world *compatibilityWorld) requireCompatibilityTargetAbsent(t *testing.T, relation, id string) {
	t.Helper()
	var exists bool
	if err := world.tour.database.Pool.QueryRow(t.Context(), `select exists (select from `+relation+` where id = $1::uuid)`, id).Scan(&exists); err != nil || exists {
		t.Fatalf("missing %s target %s exists=%t (%v), want a fresh absent UUID", relation, id, exists, err)
	}
}

func (world *compatibilityWorld) hiddenCompatibilityState(t *testing.T, relation, id string) string {
	t.Helper()
	var state string
	statement := `select jsonb_build_object(
		'target', (select to_jsonb(r) from search_records r where id = $1::uuid),
		'hits', (select coalesce(jsonb_agg(to_jsonb(h) order by h.id), '[]'::jsonb) from search_opened_hits h where search_id = $1::uuid),`
	if relation == "messages" {
		statement = `with recursive thread as (select id from messages where id = $1::uuid
			union all select m.id from messages m join thread on m.in_reply_to = thread.id)
		select jsonb_build_object(
			'target', (select jsonb_agg(to_jsonb(m) order by m.id) from messages m join thread on m.id = thread.id),
			'deliveries', (select coalesce(jsonb_agg(to_jsonb(d) order by d.message_id, d.attempt), '[]'::jsonb) from message_deliveries d join thread on d.message_id = thread.id),
			'marks', (select coalesce(jsonb_agg(to_jsonb(m) order by m.login, m.message_id), '[]'::jsonb) from user_agent_thread_dismissed m join thread on m.message_id = thread.id),`
	}
	statement += `
		'events', (select coalesce(jsonb_agg(jsonb_build_object('id', e.id, 'type', e.type, 'actor', e.actor,
			'payload', e.payload, 'created_at', e.created_at, 'subject_project', e.subject_project,
			'owner', e.owner, 'parties', e.parties, 'target_project_keys', e.target_project_keys) order by e.id), '[]'::jsonb) from events e),
		'keys', (select coalesce(jsonb_agg(to_jsonb(k) order by k.login, k.idempotency_key), '[]'::jsonb) from request_keys k),
		'key_steps', (select coalesce(jsonb_agg(to_jsonb(k) order by to_jsonb(k)::text), '[]'::jsonb) from request_key_steps k))::text`
	if err := world.tour.database.Pool.QueryRow(t.Context(), statement, id).Scan(&state); err != nil {
		t.Fatalf("read hidden %s state: %v", relation, err)
	}
	return state
}

func (world *compatibilityWorld) requireHiddenCompatibilityState(t *testing.T, relation, id, before string) {
	t.Helper()
	if after := world.hiddenCompatibilityState(t, relation, id); after != before {
		t.Fatalf("the refused request changed hidden %s %s or its effects\nbefore %s\nafter %s", relation, id, before, after)
	}
}

func TestARestrictedMemberOpensOnlyItsOwnReadableSearchAtItsOriginalRank(t *testing.T) {
	t.Parallel()
	world := newCompatibilityWorld(t, true)
	world.makeUnrelatedPrivate(t)
	projects := []string{compatibilityAdmitted}
	world.restrictedCaller(t, projects, false)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			ids := seedSearchRecords(t, world.tour.database,
				seededSearchRecord{callerID: compatibilityRestricted, filters: `{"projects":["ADMITTED"],"project_count":1}`, kinds: []string{"issue", "issue"}, ids: []string{"ADMITTED-7", "ADMITTED-8"}},
				seededSearchRecord{callerID: "alice", filters: `{"projects":["ADMITTED"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{"ADMITTED-7"}},
				seededSearchRecord{callerKind: "token", callerID: compatibilityRestricted, filters: `{"projects":["ADMITTED"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{"ADMITTED-7"}},
			)
			for _, row := range []struct {
				name, search, login, item string
				rank                      int
				code                      apicode.Code
			}{
				{"own hit at another rank", ids[0], compatibilityRestricted, "ADMITTED-8", 1, apicode.OpenedHitNotAtRank},
				{"full member on another person's readable record", ids[1], "bob", "ADMITTED-7", 1, apicode.SearchRecordNotYours},
				{"same person but token kind under user sign-in", ids[2], compatibilityRestricted, "ADMITTED-7", 1, apicode.SearchRecordNotYours},
			} {
				t.Run(row.name, func(t *testing.T) {
					requireOpenedHitRefused(t, row.name, openHit(t, world.tour.handler, version, row.search, row.login, uuid.NewString(),
						map[string]any{"kind": "issue", "id": row.item, "rank": row.rank}), row.code)
					requireOpenedHits(t, world.tour.database, row.name, row.search)
				})
			}
			opened := openHit(t, world.tour.handler, version, ids[0], compatibilityRestricted, uuid.NewString(),
				map[string]any{"kind": "issue", "id": "ADMITTED-8", "rank": 2})
			if opened.Code != http.StatusCreated {
				t.Fatalf("restricted person's own readable hit answers %d %s, want 201", opened.Code, opened.Body)
			}
			answer := decodeBody[searchOpenedHit](t, opened)
			if answer.SearchID != ids[0] || answer.Rank != 2 || answer.Kind != "issue" || answer.ID != "ADMITTED-8" || answer.OpenedAt.IsZero() {
				t.Fatalf("own opened hit is %+v, want its original issue at rank 2", answer)
			}
			requireOpenedHits(t, world.tour.database, "restricted person's original rank", ids[0], storedOpenedHit{Rank: 2, Kind: "issue", ItemID: "ADMITTED-8"})
		})
	}
}

func TestARestrictedMessagePartyAcceptsAndWritesBothMessageMarks(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			world := newCompatibilityWorld(t, true)
			caller := world.restrictedCaller(t, []string{compatibilityAdmitted}, true)
			root := createdID(t, dispatchRequest(t, world.tour.handler, http.MethodPost, "/api/v1/agents/"+tourRecipient+"/messages",
				map[string]any{"body": "The restricted person's own direct message.", "delivery": "aside"}, compatibilityRestricted))
			var project *string
			var parties []string
			if err := world.tour.database.Pool.QueryRow(t.Context(), `select project_key, parties from messages where id = $1::uuid`, root).Scan(&project, &parties); err != nil ||
				project != nil || !slices.Contains(parties, "person:"+compatibilityRestricted) {
				t.Fatalf("authorized message project=%v parties=%v (%v), want a projectless message with its restricted person party", project, parties, err)
			}
			method, path := http.MethodPost, version+"/messages/"+root+"/deliveries/1/accept"
			body := map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}}
			if version == "/api/v2" {
				method, path, body["state"] = http.MethodPut, version+"/messages/"+root+"/deliveries/1/state", "accepted"
			}
			accepted := agentRequest(t, world.tour.handler, method, path, body, caller.Token)
			if accepted.Code != http.StatusOK {
				t.Fatalf("restricted person party accepting delivery answers %d %s, want 200", accepted.Code, accepted.Body)
			}
			var acceptedAs string
			var acceptedAt bool
			if err := world.tour.database.Pool.QueryRow(t.Context(), `select accepted_at is not null, accepted_as from message_deliveries where message_id = $1::uuid and attempt = 1`, root).Scan(&acceptedAt, &acceptedAs); err != nil || !acceptedAt || acceptedAs != acceptedAsUserTurn {
				t.Fatalf("stored authorized delivery accepted=%t as=%q (%v)", acceptedAt, acceptedAs, err)
			}
			reply := createdID(t, agentRequest(t, world.tour.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply",
				map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "A reply for the person party."}, caller.Token))
			markPath := "/api/v2/me/marks/message/" + root
			for _, row := range []struct {
				name      string
				body      map[string]any
				dismissed bool
			}{
				{"message dismissed as the page drew it", map[string]any{"dismissed": true, "newest_reply": reply, "unread_replies": []string{reply}}, true},
				{"message", map[string]any{"dismissed": false}, false},
			} {
				t.Run(row.name, func(t *testing.T) {
					written := dispatchRequest(t, world.tour.handler, http.MethodPatch, markPath, row.body, compatibilityRestricted)
					if written.Code != http.StatusOK {
						t.Fatalf("authorized %s answers %d %s, want 200", row.name, written.Code, written.Body)
					}
					mark := decodeBody[markV2](t, written)
					if mark.Kind != "message" || mark.ID != root || mark.Dismissed == nil || *mark.Dismissed != row.dismissed || (mark.DismissedAt != nil) != row.dismissed {
						t.Fatalf("authorized %s answers %+v, want dismissed=%t", row.name, mark, row.dismissed)
					}
					var stored bool
					if err := world.tour.database.Pool.QueryRow(t.Context(), `select exists (select from user_agent_thread_dismissed where login = $1 and message_id = $2::uuid)`, compatibilityRestricted, root).Scan(&stored); err != nil || stored != row.dismissed {
						t.Fatalf("authorized %s stored dismissed=%t (%v), want %t", row.name, stored, err, row.dismissed)
					}
				})
			}
		})
	}
}

func requireHiddenCompatibilityOrder(t *testing.T, route apiRoute, worlds []*compatibilityWorld, sent [2]tourRequest, relation, missingID string) {
	t.Helper()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing-order-keyed=%t", keyed), func(t *testing.T) {
			var answers [3]*httptest.ResponseRecorder
			for index := range answers {
				key := ""
				if keyed {
					key = uuid.NewString()
				}
				worldIndex := min(index, 1)
				world := worlds[worldIndex]
				request := sent[worldIndex]
				request.Path = maps.Clone(request.Path)
				if index < 2 {
					request.Path["id"] = missingID
				}
				request.Header = request.Header.Clone()
				if request.Header == nil {
					request.Header = http.Header{}
				}
				request.Header.Set("Expect", "100-continue")
				request.Key = key
				before := world.hiddenCompatibilityState(t, relation, sent[worldIndex].Path["id"])
				sending := world.tour.request(t, route, request, "")
				body := &countingBody{Reader: sending.Body}
				sending.Body = io.NopCloser(body)
				answers[index] = world.server.serve(t, sending)
				world.server.awaitWork(t)
				world.requireHiddenCompatibilityState(t, relation, sent[worldIndex].Path["id"], before)
				if answers[index].Code < 400 || answers[index].Code >= 500 {
					t.Errorf("execution %d answers %d %s, want a missing refusal", index, answers[index].Code, answers[index].Body)
				}
				if body.read.Load() != 0 {
					t.Errorf("execution %d consumed %d body bytes before its missing refusal", index, body.read.Load())
				}
				if keyed {
					var claims int
					if err := world.tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&claims); err != nil || claims != 0 {
						t.Errorf("execution %d claimed %d keys (%v), want none", index, claims, err)
					}
				}
			}
			requireCompatibleAnswer(t, route, answers[0], answers[1])
			requireCompatibleAnswer(t, route, answers[1], answers[2])
		})
	}
}

func TestHiddenRestrictedSearchAndMessageMarksRefuseBeforeBodyAndKeyClaim(t *testing.T) {
	t.Parallel()
	worlds := []*compatibilityWorld{newCompatibilityWorld(t, false), newCompatibilityWorld(t, true)}
	projects := []string{compatibilityAdmitted}
	var targets [2]map[string]string
	var callers [2]tourCaller
	for index, world := range worlds {
		search := seedSearchRecords(t, world.tour.database, seededSearchRecord{
			callerID: "alice",
			kinds:    []string{"issue"},
			ids:      []string{"ADMITTED-7"},
		})[0]
		targets[index] = map[string]string{"search_records": search, "messages": world.tour.directMessage(t)}
		callers[index] = world.restrictedCaller(t, projects, false)
		world.server.awaitWork(t)
	}
	for _, row := range []struct {
		pattern, relation string
	}{
		{"/api/v1/search-records/{id}/opened-hits", "search_records"},
		{"/api/v2/search-records/{id}/opened-hits", "search_records"},
		{"/api/v2/me/marks/{kind}/{id}", "messages"},
	} {
		t.Run(row.pattern, func(t *testing.T) {
			method := http.MethodPost
			if row.relation == "messages" {
				method = http.MethodPatch
			}
			var route apiRoute
			for _, mounted := range worlds[1].tour.served.routes() {
				if mounted.Method == method && mounted.Pattern == row.pattern {
					route = mounted
					break
				}
			}
			if route.Pattern == "" {
				t.Fatalf("no mounted %s %s", method, row.pattern)
			}
			missing := uuid.NewString()
			for index, world := range worlds {
				world.requireCompatibilityTargetAbsent(t, row.relation, missing)
				world.requireHiddenCompatibilityFixture(t, compatibilityDrive{route: route},
					tourRequest{Path: map[string]string{"id": targets[index][row.relation], "kind": "message"}, As: callers[index]},
					world.projects(t, false), projects)
			}
			for _, keyed := range []bool{false, true} {
				t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) {
					var answers [3]*httptest.ResponseRecorder
					for index := range answers {
						worldIndex := min(index, 1)
						world := worlds[worldIndex]
						id := targets[worldIndex][row.relation]
						if index < 2 {
							id = missing
						}
						sent := tourRequest{Path: map[string]string{"id": id, "kind": "message"}, As: callers[worldIndex],
							Header: http.Header{"Expect": {"100-continue"}}}
						if keyed {
							sent.Key = uuid.NewString()
						}
						before := world.hiddenCompatibilityState(t, row.relation, targets[worldIndex][row.relation])
						sending := world.tour.request(t, route, sent, "")
						body := &countingBody{Reader: strings.NewReader("{")}
						sending.Body, sending.ContentLength = io.NopCloser(body), 1
						answers[index] = world.server.serve(t, sending)
						world.server.awaitWork(t)
						world.requireHiddenCompatibilityState(t, row.relation, targets[worldIndex][row.relation], before)
						wantCode := apicode.SearchRecordNotFound.Name()
						if row.relation == "messages" {
							wantCode = apicode.MessageNotFound.Name()
						}
						if got, _ := refusalOf(t, answers[index]); answers[index].Code != http.StatusNotFound || got != wantCode || body.read.Load() != 0 {
							t.Errorf("execution %d answers %d %q (%s) after reading %d malformed-body bytes, want 404 %s before any body read",
								index, answers[index].Code, got, answers[index].Body, body.read.Load(), wantCode)
						}
						if keyed {
							var claims int
							if err := world.tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, sent.Key).Scan(&claims); err != nil || claims != 0 {
								t.Errorf("execution %d claimed %d keys (%v), want none", index, claims, err)
							}
						}
					}
					requireCompatibleAnswer(t, route, answers[0], answers[1])
					requireCompatibleAnswer(t, route, answers[1], answers[2])
				})
			}
		})
	}
}
