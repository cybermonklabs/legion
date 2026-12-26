package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func recordSessionTitles(t *testing.T, database *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	ctx := t.Context()
	pool := database.Pool
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ACME-900', 'ACME', 900, 'Titles', 'todo', '{"kind":"system","id":"test"}', 'Z')
			on conflict do nothing`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed titles issue: %v", err)
		}
	}
	sessions := make([]string, 0, len(titles))
	for session := range titles {
		sessions = append(sessions, session)
	}
	slices.Sort(sessions)
	for _, session := range sessions {
		if _, err := pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'ACME-900', coalesce(max(seq), 0) + 1, 'message.created',
				jsonb_build_object('kind', 'session', 'id', $1::text, 'origin', jsonb_build_object('session_title', $2::text)),
				'{}', false, $3
			from events where issue_key = 'ACME-900'
		`, session, titles[session], at); err != nil {
			t.Fatalf("seed title of %s: %v", session, err)
		}
	}
}

func seedSessionTitles(t *testing.T, database *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	recordSessionTitles(t, database, at, titles)
	for session := range titles {
		var number int
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(number), 0) + 1 from delivery_pull_requests where repo = 'acme/titles'`).Scan(&number); err != nil {
			t.Fatalf("next titles PR number: %v", err)
		}
		merged := at
		if err := delivery.UpsertPullRequest(t.Context(), database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/titles", Number: number, Title: "work by " + session, URL: "https://github.com/acme/titles/pull/" + strconv.Itoa(number),
			Author: "octocat", MergedAt: &merged, CreatedAt: &merged, Sessions: []string{session},
		}); err != nil {
			t.Fatalf("seed PR naming %s: %v", session, err)
		}
	}
}

type sessionGroupBody struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Sessions  []string `json:"sessions"`
	CreatedBy struct {
		ID string `json:"id"`
	} `json:"created_by"`
	UpdatedBy struct {
		ID string `json:"id"`
	} `json:"updated_by"`
}

type apiErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func createSessionGroup(t *testing.T, handler http.Handler, name string, sessions ...string) sessionGroupBody {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": name, "sessions": sessions,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create group %q %v: status = %d, body = %s", name, sessions, response.Code, response.Body.String())
	}
	var group sessionGroupBody
	if err := json.Unmarshal(response.Body.Bytes(), &group); err != nil {
		t.Fatalf("decode group: %v", err)
	}
	return group
}

func expectRefusal(t *testing.T, label string, response interface {
	Result() *http.Response
}, status int, code string, names ...string) {
	t.Helper()
	result := response.Result()
	defer result.Body.Close()
	var body apiErrorBody
	if err := json.NewDecoder(result.Body).Decode(&body); err != nil {
		t.Fatalf("%s: decode refusal (status %d): %v", label, result.StatusCode, err)
	}
	if result.StatusCode != status || body.Code != code {
		t.Fatalf("%s: status = %d code = %q (%s), want %d %s", label, result.StatusCode, body.Code, body.Error, status, code)
	}
	for _, name := range names {
		if !strings.Contains(body.Error, name) {
			t.Errorf("%s: message %q does not name %q", label, body.Error, name)
		}
	}
}

func TestCreateSessionGroupRecordsItsActor(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)

	person := createSessionGroup(t, handler, "Release crew", "s1", "s2")
	if person.ID == "" || person.Name != "Release crew" || !slices.Equal(person.Sessions, []string{"s1", "s2"}) {
		t.Fatalf("group = %+v, want an id, its name and both sessions", person)
	}
	if person.CreatedBy.ID != "alice" || person.UpdatedBy.ID != "alice" {
		t.Errorf("person's group created_by = %q updated_by = %q, want alice", person.CreatedBy.ID, person.UpdatedBy.ID)
	}

	response := agentRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "Agents' crew", "sessions": []string{"s3"},
		"actor": map[string]string{"kind": "session", "id": "agent-groups"},
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("agent create: status = %d, body = %s", response.Code, response.Body.String())
	}
	var agent sessionGroupBody
	if err := json.Unmarshal(response.Body.Bytes(), &agent); err != nil {
		t.Fatalf("decode agent group: %v", err)
	}
	if agent.CreatedBy.ID != "agent-groups" {
		t.Errorf("agent's group created_by = %q, want agent-groups", agent.CreatedBy.ID)
	}

	anonymous := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "Nobody's", "sessions": []string{"s4"},
	}, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("anonymous create: status = %d, body = %s, want 401", anonymous.Code, anonymous.Body.String())
	}
}

func TestCreateSessionGroupRefusesBadInput(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	for label, body := range map[string]map[string]any{
		"a blank name":       {"name": "  ", "sessions": []string{"s1"}},
		"no sessions":        {"name": "Empty", "sessions": []string{}},
		"a blank session id": {"name": "Blank", "sessions": []string{" "}},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", body, "alice")
		expectRefusal(t, label, response, http.StatusBadRequest, "SESSION_GROUP_INPUT")
	}
}

func TestCreateSessionGroupIgnoresAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "Extra", "sessions": []string{"s1"}, "colour": "red",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create with a colour: status = %d, body = %s, want 201", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "colour") || strings.Contains(response.Body.String(), "red") {
		t.Fatalf("the created group %s carries the colour the route does not declare", response.Body.String())
	}
	var group sessionGroupBody
	if err := json.Unmarshal(response.Body.Bytes(), &group); err != nil {
		t.Fatalf("decode group: %v", err)
	}
	if group.Name != "Extra" || !slices.Equal(group.Sessions, []string{"s1"}) {
		t.Fatalf("group = %+v, want Extra holding s1", group)
	}
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(g)::text from delivery_session_groups g where id = $1::uuid`, group.ID).Scan(&stored); err != nil {
		t.Fatalf("read the stored group: %v", err)
	}
	if strings.Contains(stored, "red") {
		t.Fatalf("the stored group %s keeps the colour", stored)
	}
}

func TestASessionIsInOneGroup(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	first := createSessionGroup(t, handler, "First", "s1")

	second := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "Second", "sessions": []string{"s1"},
	}, "alice")
	expectRefusal(t, "a create naming s1", second, http.StatusConflict, "SESSION_IN_GROUP", "s1", first.Name)

	other := createSessionGroup(t, handler, "Other", "s2")
	added := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/delivery/session-groups/"+other.ID, map[string]any{
		"add": []string{"s1"},
	}, "alice")
	expectRefusal(t, "adding s1 to another group", added, http.StatusConflict, "SESSION_IN_GROUP", "s1", first.Name)
}

func TestGroupNamesAreUniqueIgnoringCase(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createSessionGroup(t, handler, "Alpha", "s1")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "alpha", "sessions": []string{"s2"},
	}, "alice")
	expectRefusal(t, "a second Alpha", response, http.StatusConflict, "SESSION_GROUP_NAME_TAKEN", "Alpha")
}

func TestAGroupMayTakeATitleItHoldsWhole(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedSessionTitles(t, database, time.Now().Add(-time.Hour), map[string]string{"s1": "Planner", "s2": "Planner"})
	group := createSessionGroup(t, handler, "planner", "s1", "s2")
	if group.Name != "planner" {
		t.Fatalf("group name = %q, want planner", group.Name)
	}
}

func TestAGroupNameRefusesATitleOutsideIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedSessionTitles(t, database, time.Now().Add(-time.Hour), map[string]string{
		"s1": "Planner", "s2": "Planner", "s3": "Planner", "s4": "Reviewer",
	})

	partial := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "Planner", "sessions": []string{"s1", "s2"},
	}, "alice")
	expectRefusal(t, "a Planner group leaving s3 out", partial, http.StatusConflict, "SESSION_GROUP_NAME_IS_SESSION_TITLE", "s3")

	planner := createSessionGroup(t, handler, "Planner", "s1", "s2", "s3")
	removed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/delivery/session-groups/"+planner.ID, map[string]any{
		"remove": []string{"s3"},
	}, "alice")
	expectRefusal(t, "removing s3 from Planner", removed, http.StatusConflict, "SESSION_GROUP_NAME_IS_SESSION_TITLE", "s3")

	other := createSessionGroup(t, handler, "Night shift", "s9")
	taken := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/delivery/session-groups/"+other.ID, map[string]any{
		"name": "PLANNER",
	}, "alice")
	expectRefusal(t, "renaming to another group's name", taken, http.StatusConflict, "SESSION_GROUP_NAME_TAKEN", "Planner")

	titled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/delivery/session-groups/"+other.ID, map[string]any{
		"name": "REVIEWER",
	}, "alice")
	expectRefusal(t, "renaming to an ungrouped session's title", titled, http.StatusConflict, "SESSION_GROUP_NAME_IS_SESSION_TITLE", "s4")
}

func TestPatchRenamesAddsRemoves(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	group := createSessionGroup(t, handler, "Crew", "s1", "s2")
	path := "/api/v1/delivery/session-groups/" + group.ID

	response := dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{
		"name": "Release crew", "add": []string{"s4"}, "remove": []string{"s1"},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch: status = %d, body = %s", response.Code, response.Body.String())
	}
	var edited sessionGroupBody
	if err := json.Unmarshal(response.Body.Bytes(), &edited); err != nil {
		t.Fatalf("decode patched group: %v", err)
	}
	if edited.ID != group.ID || edited.Name != "Release crew" || !slices.Equal(edited.Sessions, []string{"s2", "s4"}) {
		t.Fatalf("patched group = %+v, want Release crew holding s2 and s4", edited)
	}

	emptied := dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{
		"remove": []string{"s2", "s4"},
	}, "alice")
	expectRefusal(t, "removing every session", emptied, http.StatusBadRequest, "SESSION_GROUP_INPUT")
}

func TestAPatchThatChangesNothingKeepsTheLiveViewEqualToTheRead(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	group := createSessionGroup(t, handler, "Crew", "s1", "s2")
	path := "/api/v1/delivery/session-groups/" + group.ID
	changes := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes where kind = 'session_group'`).Scan(&count); err != nil {
			t.Fatalf("count session_group changes: %v", err)
		}
		return count
	}
	updatedAt := func(label string, response interface{ Result() *http.Response }) time.Time {
		t.Helper()
		result := response.Result()
		defer result.Body.Close()
		var body struct {
			UpdatedAt time.Time `json:"updated_at"`
		}
		if result.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", label, result.StatusCode)
		}
		if err := json.NewDecoder(result.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode group: %v", label, err)
		}
		return body.UpdatedAt
	}

	first := updatedAt("first rename", dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"name": "Release crew"}, "alice"))
	for _, nothing := range []struct {
		label string
		body  map[string]any
	}{
		{"the same name again", map[string]any{"name": "Release crew"}},
		{"a held session added", map[string]any{"add": []string{"s1"}}},
		{"an unheld session removed", map[string]any{"remove": []string{"s9"}}},
	} {
		before := changes()
		again := updatedAt(nothing.label, dispatchRequest(t, handler, http.MethodPatch, path, nothing.body, "alice"))
		if logged := changes() - before; !again.Equal(first) || logged != 0 {
			t.Errorf("%s: a PATCH that changes nothing answered updated_at %s, was %s, and logged %d session_group change rows, want the same updated_at and none",
				nothing.label, again.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano), logged)
		}
	}
	before := changes()
	renamed := updatedAt("a rename", dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"name": "Crew B"}, "alice"))
	if logged := changes() - before; renamed.Equal(first) || logged != 1 {
		t.Errorf("a rename answered updated_at %s, was %s, and logged %d session_group change rows, want a moved updated_at and one",
			renamed.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano), logged)
	}
}

func TestDeleteSessionGroup(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	group := createSessionGroup(t, handler, "Crew", "s1", "s2")
	path := "/api/v1/delivery/session-groups/" + group.ID

	if response := dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s, want 204", response.Code, response.Body.String())
	}
	var members int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_session_group_members`).Scan(&members); err != nil {
		t.Fatalf("count members: %v", err)
	}
	if members != 0 {
		t.Errorf("members after delete = %d, want 0", members)
	}
	expectRefusal(t, "a second delete", dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice"), http.StatusNotFound, "NOT_FOUND")
	expectRefusal(t, "a patch of a deleted group", dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"name": "Gone"}, "alice"), http.StatusNotFound, "NOT_FOUND")
	expectRefusal(t, "a non-uuid id", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/delivery/session-groups/nope", nil, "alice"), http.StatusBadRequest, "SESSION_GROUP_ID_INPUT")

	createSessionGroup(t, handler, "Crew again", "s1", "s2")
}

func TestAGroupGoneMidRequestIsAMissingGroup(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, statement := range []string{
		`create function keep_session_groups() returns trigger language plpgsql as $$ begin return null; end $$`,
		`create trigger keep_session_groups before delete on delivery_session_groups for each row execute function keep_session_groups()`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("keep the groups from their delete: %v", err)
		}
	}
	v2 := createSessionGroup(t, handler, "Kept two", "s-kept-2")
	expectRefusal(t, "a v2 delete of a group gone after the route read it",
		dispatchRequest(t, handler, http.MethodDelete, "/api/v2/session-groups/"+v2.ID, nil, "alice"),
		http.StatusNotFound, "SESSION_GROUP_NOT_FOUND")
	v1 := createSessionGroup(t, handler, "Kept one", "s-kept-1")
	expectRefusal(t, "a v1 delete of a group its delete finds gone",
		dispatchRequest(t, handler, http.MethodDelete, "/api/v1/delivery/session-groups/"+v1.ID, nil, "alice"),
		http.StatusNotFound, "NOT_FOUND")
}

func TestSessionGroupsRequireCompleteVisibleMembership(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	for _, row := range []struct{ id, project string }{
		{"group-visible-session", brokerTestProject},
		{"group-visible-spare", brokerTestProject},
		{"group-hidden-session", privateTestProject},
	} {
		seedExec(t, rig.database, "a group's canonical session", `
			insert into agent_sessions (id, project_key, placed_by_broker, person)
			values ($1, $2, true, 'alice')`, row.id, row.project)
	}
	shared := createSessionGroup(t, rig.handler, "Hidden shared crew", "group-visible-session", "group-hidden-session")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "limited-groups@example.com", "restricted", brokerTestProject)
	requests := storetest.Request(t, rig.database)
	for _, reader := range []struct {
		person string
		open   bool
	}{{"bob", true}, {"limited-groups@example.com", false}} {
		ctx := store.WithViewer(t.Context(), store.Viewer{
			Person: reader.person, Open: reader.open, Sees: []string{brokerTestProject},
		})
		groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if len(groups) != 0 {
			t.Fatalf("%s reads incomplete groups %+v; want none", reader.person, groups)
		}
		for _, prefix := range []string{"/api/v1/delivery/session-groups/", "/api/v2/session-groups/"} {
			for _, method := range []string{http.MethodPatch, http.MethodDelete} {
				var answers []apiErrorBody
				for _, id := range []string{shared.ID, missingResult} {
					response := dispatchRequest(t, rig.handler, method, prefix+id, map[string]any{"actor": map[string]string{"kind": "user", "id": reader.person}}, reader.person)
					if response.Code != http.StatusNotFound {
						t.Fatalf("%s %s as %s: %d %s; want 404", method, prefix+id, reader.person, response.Code, response.Body)
					}
					body := decodeBody[apiErrorBody](t, response)
					body.Error = strings.ReplaceAll(body.Error, id, "<group>")
					answers = append(answers, body)
				}
				if answers[0] != answers[1] {
					t.Errorf("%s %s as %s: hidden=%+v missing=%+v", method, prefix, reader.person, answers[0], answers[1])
				}
			}
		}
	}
	var name string
	var members []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select g.name, array_agg(m.session_id order by m.session_id)
		from delivery_session_groups g join delivery_session_group_members m on m.group_id = g.id
		where g.id = $1::uuid group by g.id`, shared.ID).Scan(&name, &members); err != nil {
		t.Fatal(err)
	}
	if name != "Hidden shared crew" || !slices.Equal(members, []string{"group-hidden-session", "group-visible-session"}) {
		t.Fatalf("refused writes changed the complete group to %q %v", name, members)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{
		Person: "alice", Open: true, Sees: []string{brokerTestProject, privateTestProject},
	})
	groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
	if err != nil || len(groups) != 1 || len(groups[0].Sessions) != 2 {
		t.Fatalf("authorized group reader gets %+v, %v; want the complete group", groups, err)
	}
}

func TestSessionGroupWritesAdmitVisibleLimitedMembers(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"/api/v1/delivery/session-groups", "/api/v2/session-groups"} {
		t.Run(prefix, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, "limited-groups@example.com", "restricted", brokerTestProject)
			for _, id := range []string{"limited-group-first", "limited-group-second"} {
				seedExec(t, rig.database, "a limited member's visible session", `
					insert into agent_sessions (id, project_key, placed_by_broker, person)
					values ($1, $2, true, 'alice')`, id, brokerTestProject)
			}
			rig.makePrivate(t)
			created := dispatchRequest(t, rig.handler, http.MethodPost, prefix, map[string]any{
				"name": "Visible crew", "sessions": []string{"limited-group-first"},
			}, "limited-groups@example.com")
			requireTaken(t, "create a visible group as a limited member", created, http.StatusCreated)
			group := decodeBody[sessionGroupBody](t, created)
			patched := dispatchRequest(t, rig.handler, http.MethodPatch, prefix+"/"+group.ID, map[string]any{
				"name": "Visible renamed crew", "add": []string{"limited-group-second"},
			}, "limited-groups@example.com")
			requireTaken(t, "edit a visible group as a limited member", patched, http.StatusOK)
			edited := decodeBody[sessionGroupBody](t, patched)
			if edited.Name != "Visible renamed crew" || !slices.Equal(edited.Sessions, []string{"limited-group-first", "limited-group-second"}) {
				t.Fatalf("limited edit = %+v", edited)
			}
			requireTaken(t, "delete a visible group as a limited member",
				dispatchRequest(t, rig.handler, http.MethodDelete, prefix+"/"+group.ID, nil, "limited-groups@example.com"), http.StatusNoContent)
		})
	}
}

func TestSessionGroupConflictsWithholdHiddenMembers(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	for _, row := range []struct{ id, project string }{
		{"conflict-visible", brokerTestProject},
		{"conflict-spare", brokerTestProject},
		{"conflict-hidden", privateTestProject},
	} {
		seedExec(t, rig.database, "a conflict's session", `
			insert into agent_sessions (id, project_key, placed_by_broker, person)
			values ($1, $2, true, 'alice')`, row.id, row.project)
	}
	secret := createSessionGroup(t, rig.handler, "Secret Mixed Name", "conflict-visible", "conflict-hidden")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "limited-groups@example.com", "restricted", brokerTestProject)
	open := createSessionGroup(t, rig.handler, "Open crew", "conflict-spare")
	for _, prefix := range []string{"/api/v1/delivery/session-groups", "/api/v2/session-groups"} {
		for _, person := range []string{"bob", "limited-groups@example.com"} {
			for _, write := range []struct {
				method, path string
				body         map[string]any
				status       int
			}{
				{http.MethodPost, prefix, map[string]any{"name": "Another crew", "sessions": []string{"conflict-visible"}}, http.StatusNotFound},
				{http.MethodPost, prefix, map[string]any{"name": "Another crew", "sessions": []string{"conflict-hidden"}}, http.StatusNotFound},
				{http.MethodPatch, prefix + "/" + open.ID, map[string]any{"add": []string{"conflict-visible"}}, http.StatusNotFound},
				{http.MethodPatch, prefix + "/" + open.ID, map[string]any{"add": []string{"conflict-hidden"}}, http.StatusNotFound},
				{http.MethodPatch, prefix + "/" + open.ID, map[string]any{"remove": []string{"conflict-hidden"}}, http.StatusNotFound},
				{http.MethodPatch, prefix + "/" + open.ID, map[string]any{"name": "secret mixed name"}, http.StatusNotFound},
			} {
				label := write.method + " " + write.path + " as " + person
				response := dispatchRequest(t, rig.handler, write.method, write.path, write.body, person)
				if response.Code != write.status {
					t.Errorf("%s %v: %d %s; want %d", label, write.body, response.Code, response.Body, write.status)
				}
				for _, hidden := range []string{"Secret Mixed Name", secret.ID, "conflict-hidden", "alice"} {
					if strings.Contains(response.Body.String(), hidden) {
						t.Errorf("%s discloses %q: %s", label, hidden, response.Body)
					}
				}
			}
		}
	}
	expectRefusal(t, "a visible group is still named", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/session-groups",
		map[string]any{"name": "Another crew", "sessions": []string{"conflict-spare"}}, "bob"), http.StatusConflict, "SESSION_IN_GROUP", "Open crew")
	rows, err := rig.database.Pool.Query(t.Context(), `select g.name || ':' || m.session_id
		from delivery_session_groups g join delivery_session_group_members m on m.group_id = g.id order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(held, []string{"Open crew:conflict-spare", "Secret Mixed Name:conflict-hidden", "Secret Mixed Name:conflict-visible"}) {
		t.Fatalf("refused writes left memberships %v, %v", held, err)
	}
}

func TestSessionGroupTitleClashesIgnoreHiddenSessionIdentities(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedExec(t, rig.database, "a hidden title's session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('title-hidden-session', $1, true, 'alice')`, privateTestProject)
	seedExec(t, rig.database, "a visible group member", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('title-visible-session', $1, true, 'alice')`, brokerTestProject)
	seedSessionTitles(t, rig.database, time.Now().Add(-time.Hour), map[string]string{
		"title-hidden-session": "Unstated hidden session title",
	})
	rig.makePrivate(t)
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/session-groups", map[string]any{
		"name": "Unstated hidden session title", "sessions": []string{"title-visible-session"},
	}, "bob")
	requireTaken(t, "a hidden session cannot create a title-clash diagnostic", response, http.StatusCreated)
}
