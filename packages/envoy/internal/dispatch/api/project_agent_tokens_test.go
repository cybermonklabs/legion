package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestMultiProjectAgentTokens(t *testing.T) {
	t.Parallel()
	world := newRLSWorld(t)
	alice, bob := world.browser(rlsOwner), world.browser(rlsMember)
	const mine = "/api/v1/me/agent-tokens"
	projectList := "/api/v1/projects/" + rlsHush + "/access/tokens"
	checkProjects := func(label string, got, want []string) {
		t.Helper()
		if got == nil || !slices.Equal(got, want) {
			t.Fatalf("%s projects = %#v, want %#v", label, got, want)
		}
	}
	mint := func(send rlsSend, name string, projects, scopes []string, want ...string) createAgentTokenResponse {
		t.Helper()
		body := map[string]any{"name": name}
		if projects != nil {
			body["projects"] = projects
		}
		if scopes != nil {
			body["scopes"] = scopes
		}
		res := send(t, http.MethodPost, mine, body)
		requireAccessTokenStatus(t, res, http.StatusCreated, "")
		out := decodeBody[createAgentTokenResponse](t, res)
		checkProjects(name, out.Projects, want)
		if out.Token == "" || out.ID == "" {
			t.Fatalf("mint %s did not return a token and an id", name)
		}
		return out
	}
	sees := func(token createAgentTokenResponse, private ...string) {
		t.Helper()
		res := world.bearer(t, token.Token, http.MethodGet, "/api/v1/projects", nil)
		requireAccessTokenStatus(t, res, http.StatusOK, "")
		projects := decodeBody[[]model.Project](t, res)
		var keys []string
		for _, project := range projects {
			keys = append(keys, project.Key)
		}
		slices.Sort(keys)
		want := append([]string{rlsOpen, rlsList}, private...)
		slices.Sort(want)
		checkProjects(token.Name+" sees", keys, want)
	}
	ownList := func(send rlsSend) map[string]model.AgentToken {
		t.Helper()
		res := send(t, http.MethodGet, mine, nil)
		requireAccessTokenStatus(t, res, http.StatusOK, "")
		out := make(map[string]model.AgentToken)
		for _, token := range decodeBody[[]model.AgentToken](t, res) {
			out[token.ID] = token
		}
		return out
	}

	none := mint(alice, "none", nil, nil)
	one := mint(alice, "one", []string{rlsHush}, nil, rlsHush)
	both := mint(alice, "both", []string{rlsVeil, rlsHush, rlsHush}, nil, rlsHush, rlsVeil)
	veil := mint(alice, "veil only", []string{rlsVeil}, nil, rlsVeil)
	read := mint(alice, "read only", []string{rlsHush}, []string{model.ScopeRead}, rlsHush)
	sees(none)
	sees(one, rlsHush)
	sees(both, rlsHush, rlsVeil)
	sees(read, rlsHush)

	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("KEY%d", i)
	}
	badMint := func(send rlsSend, projects []string) *httptest.ResponseRecorder {
		t.Helper()
		res := send(t, http.MethodPost, mine, map[string]any{"name": "refused", "projects": projects})
		requireAccessTokenStatus(t, res, http.StatusBadRequest, apicode.TokenProjectsInput.V1Name())
		return res
	}
	hidden := badMint(bob, []string{rlsHush})
	missing := badMint(bob, []string{rlsMissingProject})
	answeredAsMissing(t, "mint with an unseen project", hidden, missing, rlsHush, rlsMissingProject)
	badMint(alice, tooMany)
	oneCaller := world.personal(one.Token)
	badMint(oneCaller, []string{rlsVeil})
	if len(ownList(alice)) != 5 || len(ownList(bob)) != 0 {
		t.Fatal("a refused mint changed a person's token count")
	}

	patch := func(send rlsSend, token createAgentTokenResponse, body map[string]any) *httptest.ResponseRecorder {
		return send(t, http.MethodPatch, mine+"/"+token.ID, body)
	}
	hiddenEdit := patch(oneCaller, one, map[string]any{"projects": []string{rlsHush, rlsVeil}})
	missingEdit := patch(oneCaller, one, map[string]any{"projects": []string{rlsHush, rlsMissingProject}})
	requireAccessTokenStatus(t, hiddenEdit, http.StatusBadRequest, apicode.TokenProjectsInput.V1Name())
	requireAccessTokenStatus(t, missingEdit, http.StatusBadRequest, apicode.TokenProjectsInput.V1Name())
	answeredAsMissing(t, "edit with an unseen project", hiddenEdit, missingEdit, rlsVeil, rlsMissingProject)
	for _, edit := range []struct {
		name string
		body map[string]any
	}{
		{"scopes only", map[string]any{"scopes": []string{model.ScopePerson}}},
		{"replace", map[string]any{"projects": []string{rlsHush}}},
		{"clear", map[string]any{"projects": []string{}}},
	} {
		t.Run(edit.name, func(t *testing.T) {
			res := oneCaller(t, http.MethodPatch, mine+"/"+both.ID, edit.body)
			requireAccessTokenStatus(t, res, http.StatusBadRequest, apicode.TokenProjectsInput.V1Name())
			body := res.Body.String()
			if strings.Contains(body, rlsHush) || strings.Contains(body, rlsVeil) {
				t.Fatalf("refusal names a project: %s", body)
			}
		})
	}
	unchanged := ownList(alice)[both.ID]
	checkProjects("both after refused edits", unchanged.Projects, []string{rlsHush, rlsVeil})
	if !slices.Equal(unchanged.Scopes, both.Scopes) {
		t.Fatalf("both after refused edits scopes = %v, want %v", unchanged.Scopes, both.Scopes)
	}
	sees(both, rlsHush, rlsVeil)
	requireAccessTokenStatus(t, patch(alice, one, map[string]any{}), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
	requireAccessTokenStatus(t, patch(alice, read, map[string]any{"scopes": []string{model.ScopePerson}}), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
	sees(one, rlsHush)
	changed := patch(alice, none, map[string]any{"projects": []string{rlsVeil, rlsHush}})
	requireAccessTokenStatus(t, changed, http.StatusOK, "")
	checkProjects("patched token", decodeBody[model.AgentToken](t, changed).Projects, []string{rlsHush, rlsVeil})
	sees(none, rlsHush, rlsVeil)
	kept := patch(alice, none, map[string]any{"scopes": []string{model.ScopePerson}})
	requireAccessTokenStatus(t, kept, http.StatusOK, "")
	checkProjects("omitted projects", decodeBody[model.AgentToken](t, kept).Projects, []string{rlsHush, rlsVeil})
	cleared := patch(alice, none, map[string]any{"projects": []string{}, "scopes": []string{model.ScopePerson}})
	requireAccessTokenStatus(t, cleared, http.StatusOK, "")
	checkProjects("cleared token", decodeBody[model.AgentToken](t, cleared).Projects, []string{})
	sees(none)
	changed = patch(alice, read, map[string]any{"projects": []string{rlsHush, rlsVeil}})
	requireAccessTokenStatus(t, changed, http.StatusOK, "")
	readAnswer := decodeBody[model.AgentToken](t, changed)
	checkProjects("patched read-only token", readAnswer.Projects, []string{rlsHush, rlsVeil})
	if !slices.Equal(readAnswer.Scopes, []string{model.ScopeRead}) {
		t.Fatalf("read-only token scopes changed: %v", readAnswer.Scopes)
	}
	sees(read, rlsHush, rlsVeil)
	requireAccessTokenStatus(t, patch(oneCaller, read, map[string]any{"projects": []string{rlsHush}}), http.StatusBadRequest, apicode.TokenProjectsInput.V1Name())
	requireAccessTokenStatus(t, patch(oneCaller, read, map[string]any{"scopes": []string{model.ScopePerson}}), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
	listed := ownList(alice)
	checkProjects("own list none", listed[none.ID].Projects, []string{})
	checkProjects("own list one", listed[one.ID].Projects, []string{rlsHush})
	checkProjects("own list both", listed[both.ID].Projects, []string{rlsHush, rlsVeil})
	checkProjects("own list read only", listed[read.ID].Projects, []string{rlsHush, rlsVeil})
	cut := ownList(oneCaller)[both.ID]
	checkProjects("own list through HUSH token", cut.Projects, []string{rlsHush})
	if cut.ProjectsHidden {
		t.Fatal("a personal token learns that a sibling lists a project it cannot see")
	}

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		path := projectList
		if method == http.MethodDelete {
			path += "/" + one.ID
		}
		requireAccessTokenStatus(t, bob(t, method, path, nil), http.StatusNotFound, "PROJECT_NOT_FOUND")
	}
	listOnProject(t, world.database, rlsHush, access.PrincipalPerson, rlsMember)
	other := mint(bob, "bob's token", []string{rlsHush}, nil, rlsHush)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		path := projectList
		if method == http.MethodDelete {
			path += "/" + other.ID
		}
		requireAccessTokenStatus(t, bob(t, method, path, nil), http.StatusForbidden, "PROJECT_OWNER_REQUIRED")
	}
	ownerList := func(send rlsSend) []model.ProjectAgentToken {
		t.Helper()
		res := send(t, http.MethodGet, projectList, nil)
		requireAccessTokenStatus(t, res, http.StatusOK, "")
		page := decodeBody[page[model.ProjectAgentToken]](t, res)
		if page.Items == nil || page.Total != len(page.Items) || page.Limit != 100 || page.Offset != 0 {
			t.Fatalf("project token envelope: %+v", page)
		}
		return page.Items
	}
	rows := ownerList(alice)
	wantIDs := []string{other.ID, read.ID, both.ID, one.ID}
	if len(rows) != len(wantIDs) {
		t.Fatalf("project token list = %+v, want %d live tokens naming HUSH", rows, len(wantIDs))
	}
	for i, row := range rows {
		person := rlsOwner
		if i == 0 {
			person = rlsMember
		}
		if row.ID != wantIDs[i] || row.Person != person || row.Prefix == "" || row.CreatedAt.IsZero() || row.Name == "" {
			t.Fatalf("project token %d = %+v, want id=%s person=%s and metadata", i, row, wantIDs[i], person)
		}
	}
	second := alice(t, http.MethodGet, projectList+"?limit=1&offset=1", nil)
	requireAccessTokenStatus(t, second, http.StatusOK, "")
	if got := decodeBody[page[model.ProjectAgentToken]](t, second); got.Total != 4 || got.Limit != 1 ||
		got.Offset != 1 || len(got.Items) != 1 || got.Items[0].ID != read.ID {
		t.Fatalf("second page of project tokens = %+v", got)
	}
	for _, row := range ownerList(oneCaller) {
		checkProjects("project list through HUSH token", row.Projects, []string{rlsHush})
	}
	revoke := func(token createAgentTokenResponse) *httptest.ResponseRecorder {
		return alice(t, http.MethodDelete, projectList+"/"+token.ID, nil)
	}
	requireAccessTokenStatus(t, revoke(veil), http.StatusNotFound, "NOT_FOUND")
	for _, token := range []createAgentTokenResponse{other, read} {
		requireAccessTokenStatus(t, revoke(token), http.StatusNoContent, "")
		requireAccessTokenStatus(t, revoke(token), http.StatusNotFound, "NOT_FOUND")
		requireAccessTokenStatus(t, world.bearer(t, token.Token, http.MethodGet, "/api/v1/projects", nil), http.StatusUnauthorized, "TOKEN_REVOKED")
	}
	if rows := ownerList(alice); len(rows) != 2 || rows[0].ID != both.ID || rows[1].ID != one.ID {
		t.Fatalf("project list after revocation = %+v, want only the two still live", rows)
	}

	live := mint(bob, "bob's live token", []string{rlsHush}, []string{model.ScopePerson, model.ScopeApprove}, rlsHush)

	// A browser whose person lost access knows that the stored list is not empty.
	if _, err := world.database.Pool.Exec(t.Context(), `delete from project_access where project_key = $1 and principal = $2`, rlsHush, rlsMember); err != nil {
		t.Fatal(err)
	}
	cut = ownList(bob)[other.ID]
	checkProjects("own browser after access removal", cut.Projects, []string{})
	if !cut.ProjectsHidden {
		t.Fatal("browser was not told the list omits projects")
	}
	edited := patch(bob, live, map[string]any{"scopes": []string{model.ScopePerson}})
	requireAccessTokenStatus(t, edited, http.StatusOK, "")
	browserEdit := decodeBody[model.AgentToken](t, edited)
	checkProjects("browser patch after access removal", browserEdit.Projects, []string{})
	if !browserEdit.ProjectsHidden || !slices.Equal(browserEdit.Scopes, []string{model.ScopePerson}) {
		t.Fatalf("browser patch after access removal = %+v, want hidden projects and person scope", browserEdit)
	}

	t.Run("v2 shares project validation and visibility", func(t *testing.T) {
		const v2 = "/api/v2/me/agent-tokens"
		res := bob(t, http.MethodPost, v2, map[string]any{"name": "refused", "projects": []string{rlsHush}})
		requireAccessTokenStatus(t, res, http.StatusBadRequest, apicode.TokenProjectsInput.Name())
		res = alice(t, http.MethodPost, v2, map[string]any{"name": "v2 token", "projects": []string{rlsHush}})
		requireAccessTokenStatus(t, res, http.StatusCreated, "")
		token := decodeBody[createAgentTokenResponse](t, res)
		checkProjects("v2 mint", token.Projects, []string{rlsHush})

		path := v2 + "/" + token.ID
		res = alice(t, http.MethodPatch, path, map[string]any{})
		requireAccessTokenStatus(t, res, http.StatusBadRequest, apicode.TokenScopesInput.Name())
		res = alice(t, http.MethodPatch, path, map[string]any{"projects": []string{rlsVeil}})
		requireAccessTokenStatus(t, res, http.StatusOK, "")
		changed := decodeBody[model.AgentToken](t, res)
		if !slices.Equal(changed.Projects, []string{rlsVeil}) || !slices.Equal(changed.Scopes, token.Scopes) {
			t.Fatalf("v2 projects-only patch = %+v, want VEIL and unchanged scopes %v", changed, token.Scopes)
		}

		res = alice(t, http.MethodPost, v2, map[string]any{
			"name": "v2 read-only token", "scopes": []string{model.ScopeRead}, "projects": []string{rlsHush},
		})
		requireAccessTokenStatus(t, res, http.StatusCreated, "")
		readToken := decodeBody[createAgentTokenResponse](t, res)
		res = alice(t, http.MethodPatch, v2+"/"+readToken.ID, map[string]any{"projects": []string{rlsVeil}})
		requireAccessTokenStatus(t, res, http.StatusOK, "")
		changed = decodeBody[model.AgentToken](t, res)
		if !slices.Equal(changed.Projects, []string{rlsVeil}) || !slices.Equal(changed.Scopes, []string{model.ScopeRead}) {
			t.Fatalf("v2 read-only projects patch = %+v, want VEIL and read scope", changed)
		}

		find := func(send rlsSend, id string) model.AgentToken {
			t.Helper()
			res := send(t, http.MethodGet, v2, nil)
			requireAccessTokenStatus(t, res, http.StatusOK, "")
			for _, row := range decodeBody[page[model.AgentToken]](t, res).Items {
				if row.ID == id {
					return row
				}
			}
			t.Fatalf("v2 list did not include token %s", id)
			return model.AgentToken{}
		}
		cut := find(oneCaller, token.ID)
		checkProjects("v2 list through HUSH token", cut.Projects, []string{})
		if cut.ProjectsHidden {
			t.Error("v2 list tells a personal token about another hidden project")
		}
		cut = find(bob, other.ID)
		checkProjects("v2 browser list after access removal", cut.Projects, []string{})
		if !cut.ProjectsHidden {
			t.Error("v2 list did not tell the browser that projects were omitted")
		}
	})
}

func requireAccessTokenStatus(t *testing.T, res *httptest.ResponseRecorder, want int, wantCode string) {
	t.Helper()
	if res.Code != want {
		t.Fatalf("response = %d %s, want %d %s", res.Code, cutBody(res.Body.String()), want, wantCode)
	}
	if wantCode != "" {
		if code, _ := answerCode(res); code != wantCode {
			t.Fatalf("response = %d %s, want code %s", res.Code, cutBody(res.Body.String()), wantCode)
		}
	}
}
