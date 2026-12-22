package api

import (
	"net/http"
	"slices"
	"testing"
)

func TestIdentityNamesOnlyEffectiveAgentTokenProjects(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice", "bob")
	for _, key := range []string{"KEPT", "UNLISTED"} {
		createReferenceAPIProject(t, handler, key)
	}
	seedExec(t, db, "restrict the token's person", `update people set member_kind = 'restricted' where email = 'bob'`)
	seedExec(t, db, "list the person on two projects", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('KEPT', 'person', 'bob', '{"kind":"user","id":"alice"}'),
		       ('UNLISTED', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "edge proof", "projects": []string{"KEPT"},
	}, "Bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint token: status=%d", minted.Code)
	}
	token := decodeBody[agentTokenResponse](t, minted)
	if token.ID == "" || token.Token == "" {
		t.Fatal("mint did not return an id and a bearer")
	}
	read := func(bearer, id string, want []string) {
		t.Helper()
		for _, route := range []string{"/api/v1/whoami", "/api/v2/me"} {
			res := agentRequest(t, handler, http.MethodGet, route, nil, bearer)
			if res.Code != http.StatusOK {
				t.Fatalf("%s: status=%d, want 200", route, res.Code)
			}
			got := decodeBody[struct {
				TokenID  string   `json:"token_id"`
				Projects []string `json:"projects"`
			}](t, res)
			if got.TokenID != id || (got.Projects == nil) != (want == nil) || !slices.Equal(got.Projects, want) {
				t.Errorf("%s: token_id=%q projects=%#v, want %q and %#v", route, got.TokenID, got.Projects, id, want)
			}
		}
	}
	read(token.Token, token.ID, []string{"KEPT"})
	seedExec(t, db, "remove the person from the project's list", `delete from project_access where project_key = 'KEPT' and principal = 'bob'`)
	read(token.Token, token.ID, []string{})
	read("agent-token", "", nil)
}
