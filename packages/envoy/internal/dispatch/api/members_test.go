package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestLimitedMemberPreRegistrationAndGroupAccess(t *testing.T) {
	t.Parallel()
	const (
		admin   = "admin@example.com"
		owner   = "owner@example.com"
		target  = "recruit@other.example"
		members = "/api/v1/members"
		listed  = "/api/v1/projects/LISTED/access"
		open    = "/api/v1/projects/OPEN/access"
	)
	memberPath := members + "/" + target
	handler, database, _ := newTestServer(t, testServerOptions{admins: []string{admin}})
	seedPeople(t, database, admin, owner)
	check := func(response *httptest.ResponseRecorder, method, path string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		if got, _ := answerCode(response); response.Code != status || got != code {
			t.Fatalf("%s %s: got %d %s, want %d %s", method, path, response.Code, response.Body, status, code)
		}
		return response
	}
	call := func(method, path string, body any, login string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		return check(dispatchRequest(t, handler, method, path, body, login), method, path, status, code)
	}
	set := func(path, kind string, signedIn bool) {
		t.Helper()
		got := decodeBody[model.Member](t, call(http.MethodPut, path, memberInput{MemberKind: kind}, admin, http.StatusOK, ""))
		want := model.Member{Email: target, MemberKind: kind, SignedIn: signedIn}
		if got != want {
			t.Fatalf("PUT %s answered %+v, want %+v", path, got, want)
		}
	}
	readPage := func(query string) page[model.Member] {
		t.Helper()
		return decodeBody[page[model.Member]](t, call(http.MethodGet, members+query, nil, admin, http.StatusOK, ""))
	}
	requireMember := func(kind string, signedIn bool) {
		t.Helper()
		listed := readPage("")
		want := model.Member{Email: target, MemberKind: kind, SignedIn: signedIn}
		if !slices.Contains(listed.Items, want) {
			t.Fatalf("GET %s answered %+v, want it to include %+v", members, listed, want)
		}
	}
	userListed := func(want bool) {
		t.Helper()
		users := decodeBody[listUsersResponse](t, call(http.MethodGet, "/api/v1/users", nil, owner, http.StatusOK, ""))
		if slices.Contains(users.Users, dispatchUser{Login: target}) != want {
			t.Fatalf("GET /api/v1/users: %+v, want %s present=%t", users, target, want)
		}
	}

	set(members+"/Recruit@Other.Example", "limited", false)
	first := readPage("?limit=2")
	if len(first.Items) != 2 || first.Items[0].Email != admin || first.Items[1].Email != "alice" || first.Total != 5 || first.Limit != 2 || first.Offset != 0 {
		t.Fatalf("first member page = %+v, want %s then the fixture's legacy login alice", first, admin)
	}
	middle := readPage("?limit=2&offset=2")
	if len(middle.Items) != 2 || middle.Items[0].Email != "bob" || middle.Items[1].Email != owner || middle.Total != 5 || middle.Limit != 2 || middle.Offset != 2 {
		t.Fatalf("second member page = %+v, want bob then %s", middle, owner)
	}
	last := readPage("?limit=2&offset=4")
	if want := []model.Member{{Email: target, MemberKind: "limited"}}; !slices.Equal(last.Items, want) || last.Total != 5 || last.Limit != 2 || last.Offset != 4 {
		t.Fatalf("last member page = %+v, want %+v at offset 4 of 5", last, want)
	}
	call(http.MethodGet, members, nil, owner, http.StatusForbidden, "ADMIN_REQUIRED")
	call(http.MethodPut, memberPath, memberInput{MemberKind: "full"}, owner, http.StatusForbidden, "ADMIN_REQUIRED")
	personOnly := personalTokenOwnedBy(t, database, admin, model.ScopePerson)
	for _, row := range []struct{ method, path, body string }{
		{http.MethodGet, members, ""}, {http.MethodPut, memberPath, `{"member_kind":"full"}`},
	} {
		request := httptest.NewRequest(row.method, row.path, strings.NewReader(row.body))
		request.Header.Set("Authorization", "Bearer "+personOnly)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		check(response, row.method, row.path, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		if got := response.Header().Get("WWW-Authenticate"); got != insufficientScopeChallenge(model.ScopeApprove) {
			t.Fatalf("%s challenge = %q, want it to name approve", row.method, got)
		}
	}
	call(http.MethodPut, memberPath, memberInput{MemberKind: "restricted"}, admin, http.StatusBadRequest, "MEMBER_INPUT")
	call(http.MethodPut, members+"/not-email", memberInput{MemberKind: "full"}, admin, http.StatusBadRequest, "MEMBER_INPUT")
	for _, invalid := range []string{"?limit=0", "?limit=101", "?limit=1&limit=2"} {
		call(http.MethodGet, members+invalid, nil, admin, http.StatusBadRequest, "INVALID_LIMIT")
	}
	call(http.MethodGet, members+"?after=not-email", nil, admin, http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	call(http.MethodGet, members+"?offset=-1", nil, admin, http.StatusBadRequest, "INVALID_OFFSET")
	requireMember("limited", false)

	for _, key := range []string{"LISTED", "OPEN"} {
		call(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key, "default_assignee": owner}, owner, http.StatusCreated, "")
	}
	call(http.MethodPut, listed+"/people/"+target, nil, owner, http.StatusOK, "")
	readAccess := func() model.ProjectAccess {
		t.Helper()
		return decodeBody[model.ProjectAccess](t, call(http.MethodGet, listed, nil, owner, http.StatusOK, ""))
	}
	if got := readAccess(); !slices.Equal(got.NotSignedIn, []string{target}) {
		t.Fatalf("LISTED not_signed_in before sign-in = %v, want [%s]", got.NotSignedIn, target)
	}
	group := decodeBody[model.AccessGroup](t, call(http.MethodPut, "/api/v1/access-groups/crew", map[string]any{"members": []string{target}}, owner, http.StatusOK, ""))
	if !slices.Equal(group.NotSignedIn, []string{target}) {
		t.Fatalf("group not_signed_in = %v, want [%s]", group.NotSignedIn, target)
	}
	call(http.MethodPut, listed+"/groups/crew", nil, owner, http.StatusOK, "")
	userListed(false)
	call(http.MethodPost, "/api/v1/issues", map[string]string{"project": "LISTED", "title": "Cannot assign before sign-in", "assignee": target}, owner, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")

	people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	if err := people.Record(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	requireMember("limited", true)
	userListed(true)
	if got := readAccess(); len(got.NotSignedIn) != 0 {
		t.Fatalf("LISTED not_signed_in after sign-in = %v, want none", got.NotSignedIn)
	}
	// LISTED now admits the member only through the group.
	call(http.MethodDelete, listed+"/people/"+target, nil, owner, http.StatusOK, "")
	call(http.MethodGet, listed, nil, target, http.StatusOK, "")
	call(http.MethodGet, open, nil, target, http.StatusNotFound, "PROJECT_NOT_FOUND")
	for _, want := range []struct {
		login, kind string
		admin       bool
	}{
		{admin, "full", true}, {owner, "full", false}, {target, "limited", false},
	} {
		type whoamiAnswer struct {
			Admin      *bool  `json:"admin"`
			MemberKind string `json:"member_kind"`
		}
		got := decodeBody[whoamiAnswer](t, call(http.MethodGet, "/api/v1/whoami", nil, want.login, http.StatusOK, ""))
		if got.Admin == nil || *got.Admin != want.admin || got.MemberKind != want.kind {
			t.Fatalf("whoami as %s = %+v, want admin %t and kind %s", want.login, got, want.admin, want.kind)
		}
	}
	set(memberPath, "full", true)
	call(http.MethodGet, open, nil, target, http.StatusOK, "")
	requireMember("full", true)

	call(http.MethodPost, "/api/v1/projects", map[string]string{"key": "HIDDEN", "name": "Hidden", "default_assignee": target}, owner, http.StatusCreated, "")
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HIDDEN'`); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPatch, open, map[string]string{"owner": target}, owner, http.StatusOK, "")
	const memberGroup = "/api/v1/access-groups/member-crew"
	call(http.MethodPut, memberGroup, map[string]any{"members": []string{}}, target, http.StatusOK, "")
	const secondMemberGroup = "/api/v1/access-groups/release-crew"
	call(http.MethodPut, secondMemberGroup, map[string]any{"members": []string{}}, target, http.StatusOK, "")
	call(http.MethodGet, "/api/v1/projects/HIDDEN/access", nil, admin, http.StatusNotFound, "PROJECT_NOT_FOUND")
	refused := call(http.MethodPut, memberPath, memberInput{MemberKind: "limited"}, admin, http.StatusConflict, "MEMBER_OWNS")
	ownership := decodeBody[memberOwnsBody](t, refused)
	if !slices.Equal(ownership.Projects, []string{"OPEN"}) || !slices.Equal(ownership.Groups, []string{"member-crew", "release-crew"}) {
		t.Errorf("owner downgrade refusal names projects %v and groups %v", ownership.Projects, ownership.Groups)
	}
	message := ownership.Error
	for _, want := range []string{"OPEN", "member-crew", "release-crew", "and 1 project you cannot see", "another full member"} {
		if !strings.Contains(message, want) {
			t.Errorf("owner downgrade refusal %q does not contain %q", message, want)
		}
	}
	if strings.Contains(message, "HIDDEN") {
		t.Errorf("owner downgrade refusal names a hidden project: %q", message)
	}
	requireMember("full", true)

	call(http.MethodPut, members+"/"+admin, memberInput{MemberKind: "limited"}, admin, http.StatusOK, "")
	call(http.MethodGet, open, nil, admin, http.StatusNotFound, "PROJECT_NOT_FOUND")
	call(http.MethodGet, "/api/v1/access-groups", nil, admin, http.StatusForbidden, "FULL_MEMBER_REQUIRED")
	refused = call(http.MethodPut, memberPath, memberInput{MemberKind: "limited"}, admin, http.StatusConflict, "MEMBER_OWNS")
	ownership = decodeBody[memberOwnsBody](t, refused)
	if ownership.Projects == nil || len(ownership.Projects) > 0 || ownership.Groups == nil || len(ownership.Groups) > 0 {
		t.Errorf("limited admin's refusal lists projects %v and groups %v, want empty lists", ownership.Projects, ownership.Groups)
	}
	message = ownership.Error
	if !strings.Contains(message, "2 projects you cannot see and 2 groups you cannot list") {
		t.Errorf("limited admin's refusal does not count hidden ownership: %q", message)
	}
	for _, hidden := range []string{"HIDDEN", "OPEN", "member-crew", "release-crew"} {
		if strings.Contains(message, hidden) {
			t.Errorf("limited admin's refusal names %q: %q", hidden, message)
		}
	}
	requireMember("full", true)
	call(http.MethodPatch, open, map[string]string{"owner": owner}, target, http.StatusOK, "")
	call(http.MethodPatch, "/api/v1/projects/HIDDEN/access", map[string]string{"owner": owner}, target, http.StatusOK, "")
	call(http.MethodPut, memberGroup, map[string]any{"owner": owner, "members": []string{}}, target, http.StatusOK, "")
	call(http.MethodPut, secondMemberGroup, map[string]any{"owner": owner, "members": []string{}}, target, http.StatusOK, "")

	// The target's session keeps only the project the downgrade takes from it, even when the
	// admin cannot see that project. The downgrade records a new machine-login revocation.
	if err := access.TieSession(t.Context(), database.Pool, "ses_recruit", target); err != nil {
		t.Fatal(err)
	}
	var revocationsBefore int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select generation from machine_login_revocations where email = $1), 0)`, target).Scan(&revocationsBefore); err != nil {
		t.Fatalf("read the revocation generation before downgrade: %v", err)
	}
	if revocationsBefore != 0 {
		t.Fatalf("person removal left a revocation generation of %d despite the remaining group grant", revocationsBefore)
	}
	set(memberPath, "limited", true)
	set(memberPath, "limited", true)
	var reached []string
	var revocationsAfter int64
	if err := database.Pool.QueryRow(t.Context(), `select
		array(select project_key from session_reached_projects where session_id = 'ses_recruit' order by project_key),
		(select generation from machine_login_revocations where email = $1)`, target).Scan(&reached, &revocationsAfter); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reached, []string{"OPEN"}) || revocationsAfter != revocationsBefore+1 {
		t.Fatalf("after downgrade and repeated PUT: reached %v, revocation generation %d → %d; want [OPEN] and one new revocation", reached, revocationsBefore, revocationsAfter)
	}
}
