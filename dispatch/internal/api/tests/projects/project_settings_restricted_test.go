//go:build testhooks

package projects_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestARestrictedMemberChangesNoProjectSetting(t *testing.T) {
	t.Parallel()
	const repo = "sample/guide"
	f := testserver.NewAccessFixture(t, testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake(repo)))
	type settingWrite struct {
		name, version, method, suffix string
		body                          any
		status                        int
		seed                          func(*testing.T, string, string)
	}
	put, patch, del := http.MethodPut, http.MethodPatch, http.MethodDelete
	ok, gone := http.StatusOK, http.StatusNoContent
	seedBy := func(method string, input any) func(*testing.T, string, string) {
		return func(t *testing.T, path, _ string) {
			t.Helper()
			res := f.Send(t, method, path, input, apitest.AccessOwner)
			if res.Code != ok {
				t.Fatalf("seed %s: %d %s", path, res.Code, res.Body.String())
			}
		}
	}
	branch := map[string]any{"branch": "main"}
	daemon := map[string]any{"state_url": "https://daemon.example.com"}
	seedController := func(t *testing.T, _, project string) {
		t.Helper()
		apitest.SeedExec(t, f.Database, "seed a controller that can be cleared", `insert into project_controllers
			(project_key, session, written_at) values ($1, 'controller-session', now())`, project)
	}
	seedSource := func(t *testing.T, path, project string) {
		t.Helper()
		seedBy(put, branch)(t, path, project)
		syncPath := apitest.SourceSyncPath(project, repo)
		synced := f.Send(t, http.MethodPost, syncPath, nil, apitest.AccessOwner)
		if synced.Code != http.StatusOK {
			t.Fatalf("seed import %s: %d %s", syncPath, synced.Code, synced.Body.String())
		}
		source := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, synced)
		if source.LastSyncAt == nil {
			t.Fatalf("seed import %s did not record a sync: %s", syncPath, source)
		}
	}
	writes := []settingWrite{
		{"gated-steps", "v1", put, "/gated-steps", map[string]any{"steps": []string{"criteria"}}, ok, nil},
		{"patch-default-assignee", "v2", patch, "", map[string]any{"default_assignee": apitest.AccessFull}, ok, nil},
		{"patch-default-repository", "v2", patch, "", map[string]any{"default_repository": repo}, ok, nil},
		{"patch-gated-steps", "v2", patch, "", map[string]any{"gated_steps": []string{"criteria"}}, ok, nil},
		{"patch-proven-sessions", "v2", patch, "", map[string]any{"proven_sessions": true}, ok, nil},
		{"patch-proven-sessions-off", "v2", patch, "", map[string]any{"proven_sessions": false}, ok, seedBy(patch, map[string]any{"proven_sessions": true})},
	}
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes,
			settingWrite{"add-architecture-source", version, put, "/architecture-sources/" + repo, branch, ok, nil},
			settingWrite{"remove-architecture-source", version, del, "/architecture-sources/" + repo, nil, gone, seedSource},
			settingWrite{"add-spec-source", version, put, "/spec-sources/" + repo, branch, ok, nil},
			settingWrite{"remove-spec-source", version, del, "/spec-sources/" + repo, nil, gone, seedBy(put, branch)},
			settingWrite{"set-daemon", version, put, "/legion/daemon", daemon, ok, nil},
			settingWrite{"clear-daemon", version, del, "/legion/daemon", nil, gone, seedBy(put, daemon)},
			settingWrite{"clear-controller", version, put, "/controller", map[string]any{"session": nil}, ok, seedController},
		)
	}
	mint := func(t *testing.T, login, project string, scopes ...string) string {
		t.Helper()
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": "settings probe", "scopes": scopes, "projects": []string{project},
		}, login)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint token listing %s: %d %s", project, minted.Code, minted.Body.String())
		}
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
		if token == "" {
			t.Fatal("mint returned an empty token")
		}
		return token
	}
	for i, row := range writes {
		t.Run(row.version+"/"+row.name, func(t *testing.T) {
			for a, caller := range []string{"owner", "sign-in", "agent-token"} {
				t.Run(caller, func(t *testing.T) {
					project := fmt.Sprintf("SET%dX%d", i, a)
					f.Project(t, project)
					path := "/api/" + row.version + "/projects/" + project + row.suffix
					if row.seed != nil {
						row.seed(t, path, project)
					}
					if listed := f.Send(t, put, "/api/v2/projects/"+project+"/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner); listed.Code != ok {
						t.Fatalf("list limited member: %d %s", listed.Code, listed.Body.String())
					}
					f.MakePrivate(t, project)
					var token string
					if caller == "agent-token" {
						token = mint(t, apitest.AccessRestricted, project, model.ScopePerson, model.ScopeSettings)
					}
					before := projectSettingsSnapshot(t, f, project)
					var response *httptest.ResponseRecorder
					switch caller {
					case "owner":
						response = f.Send(t, row.method, path, row.body, apitest.AccessOwner)
					case "sign-in":
						response = f.Send(t, row.method, path, row.body, apitest.AccessRestricted)
					case "agent-token":
						fields := map[string]any{"actor": apitest.SessionActor()}
						if original, ok := row.body.(map[string]any); ok {
							for k, v := range original {
								fields[k] = v
							}
						}
						response = apitest.AgentRequest(t, f.Handler, row.method, path, fields, token)
					}
					after := projectSettingsSnapshot(t, f, project)
					if caller == "owner" {
						apitest.WantAccess(t, "owner control", response, row.status, apicode.Code{})
						if before == after {
							t.Error("owner control did not change the setting")
						}
						return
					}
					apitest.WantAccess(t, "limited member", response, http.StatusForbidden, apicode.RestrictedMember)
					if before != after {
						t.Errorf("limited member changed a setting or its event log: before %s; after %s", before, after)
					}
				})
			}
		})
	}
	const scopeProject = "NOCFG"
	f.Project(t, scopeProject)
	if listed := f.Send(t, put, "/api/v2/projects/"+scopeProject+"/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner); listed.Code != ok {
		t.Fatalf("list limited member for scope control: %d %s", listed.Code, listed.Body.String())
	}
	f.MakePrivate(t, scopeProject)
	for _, row := range []struct {
		login string
		code  apicode.Code
	}{
		{apitest.AccessOwner, apicode.OAuthScopeRequired},
		{apitest.AccessRestricted, apicode.RestrictedMember},
	} {
		t.Run(row.login+" without settings scope", func(t *testing.T) {
			token := mint(t, row.login, scopeProject, model.ScopeP0)
			before := projectSettingsSnapshot(t, f, scopeProject)
			response := apitest.AgentRequest(t, f.Handler, patch, "/api/v2/projects/"+scopeProject,
				map[string]any{"default_assignee": apitest.AccessFull}, token)
			apitest.WantAccess(t, "write without settings scope", response, http.StatusForbidden, row.code)
			if after := projectSettingsSnapshot(t, f, scopeProject); after != before {
				t.Error("the token without settings scope changed the project")
			}
		})
	}
	t.Run("settings refusal precedes the history query", func(t *testing.T) {
		path := "/api/v1/projects/" + scopeProject + "/gated-steps?as_of=2026-01-01T00:00:00Z"
		body := map[string]any{"steps": []string{"criteria"}}
		token := mint(t, apitest.AccessRestricted, scopeProject, model.ScopePerson)
		before := projectSettingsSnapshot(t, f, scopeProject)
		apitest.WantAccess(t, "owner control", f.Send(t, put, path, body, apitest.AccessOwner), http.StatusBadRequest, apicode.AsOfNotServed)
		apitest.WantAccess(t, "limited sign-in", f.Send(t, put, path, body, apitest.AccessRestricted), http.StatusForbidden, apicode.RestrictedMember)
		apitest.WantAccess(t, "limited token", apitest.AgentRequest(t, f.Handler, put, path, body, token), http.StatusForbidden, apicode.RestrictedMember)
		if after := projectSettingsSnapshot(t, f, scopeProject); after != before {
			t.Error("a request with as_of changed the project")
		}
	})
}

func projectSettingsSnapshot(t *testing.T, f testserver.AccessFixture, project string) string {
	t.Helper()
	var state string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'project', to_jsonb(p),
			'architecture_sources', (select jsonb_agg(to_jsonb(a) order by a.repo) from architecture_sources a where a.project_key = p.key),
			'spec_sources', (select jsonb_agg(to_jsonb(s) order by s.repo) from spec_sources s where s.project_key = p.key),
			'daemon', (select to_jsonb(l) from legion_settings l where l.project = p.key),
			'controller', (select to_jsonb(c) from project_controllers c where c.project_key = p.key),
			'events', (select jsonb_agg(jsonb_build_array(e.id, e.seq, e.type, e.actor, e.payload) order by e.id)
				from events e where e.project_key = p.key)
		)::text from projects p where p.key = $1`, project).Scan(&state); err != nil {
		t.Fatalf("read settings and events of %s: %v", project, err)
	}
	return state
}
