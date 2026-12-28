package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func tokenOwnerBoundaryServer(t *testing.T) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	deps.Store = served.deps.Store
	if !deps.Store.Pool.IsRequest() {
		t.Fatal("token management is not using the request pool")
	}
	seedExec(t, database, "the isolated token Server policy", `
		alter table agent_tokens enable row level security;
		create policy token_owner_boundary_false on agent_tokens as restrictive to dispatch_app
		using (false) with check (false)
	`)
	return handler, database, deps, served
}

func TestPersonalTokenOwnerBoundaryServesBothAPIs(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			handler, database, deps, _ := tokenOwnerBoundaryServer(t)
			checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := store.WithBeforeCommit(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
					var role string
					var visible int
					if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from agent_tokens)`).Scan(&role, &visible); err != nil {
						return err
					}
					if role != store.RequestRole || visible != 0 {
						return fmt.Errorf("token commit runs as %q and sees %d Server rows, want dispatch_app and none", role, visible)
					}
					return nil
				})
				handler.ServeHTTP(w, r.WithContext(ctx))
			})
			path := version + "/me/agent-tokens"
			require := func(what string, responseCode int, body string, want int) {
				t.Helper()
				if responseCode != want {
					t.Fatalf("%s: status=%d body=%s, want %d", what, responseCode, body, want)
				}
			}
			mint := func() agentTokenResponse {
				t.Helper()
				response := keyedRequest(t, checked, http.MethodPost, path, map[string]any{"name": "writer"}, "alice", "owner-token-mint")
				require("mint the writer", response.Code, response.Body.String(), http.StatusCreated)
				return decodeBody[agentTokenResponse](t, response)
			}
			writer := mint()
			if len(writer.Token) != len("dsp_")+43 || !strings.HasPrefix(writer.Token, "dsp_") || writer.Prefix != writer.Token[len("dsp_"):len("dsp_")+8] ||
				!slices.Equal(writer.Scopes, []string{model.ScopePerson, model.ScopeApprove}) || writer.ExpiresAt.IsZero() {
				t.Fatalf("minted writer metadata = %+v", writer)
			}
			again := keyedRequest(t, checked, http.MethodPost, path, map[string]any{"name": "writer"}, "alice", "owner-token-mint")
			require("repeat the keyed mint", again.Code, again.Body.String(), http.StatusConflict)
			if decodeBody[refusalAnswer](t, again).Code != contracts.IdempotencyKeyCommitted || strings.Contains(again.Body.String(), writer.Token) {
				t.Fatalf("the keyed mint replayed its secret: %s", again.Body.String())
			}
			expires := databaseNow(t, database.Pool).Add(24 * time.Hour)
			reader := mintTokenAt(t, checked, path, "alice", "reader", []string{model.ScopeRead, model.ScopePerson}, &expires)
			other := mintTokenAt(t, checked, path, "bob", "other-owner", []string{model.ScopePerson}, nil)
			listed := listedTokens(t, checked, version, "alice")
			if len(listed) != 2 || listed[0].ID != reader.ID || listed[1].ID != writer.ID || !listed[0].ExpiresAt.Equal(expires) {
				t.Fatalf("own token list = %+v, want reader then writer and no other owner's token", listed)
			}
			for _, token := range []agentTokenResponse{writer, reader} {
				response := agentRequest(t, checked, http.MethodGet, path, nil, token.Token)
				require("list through a personal token", response.Code, response.Body.String(), http.StatusOK)
				if strings.Contains(response.Body.String(), writer.Token) || strings.Contains(response.Body.String(), reader.Token) {
					t.Fatal("the token list returned a plaintext token")
				}
			}
			for _, method := range []string{http.MethodPost, http.MethodPatch} {
				target := path
				body := map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}}
				if method == http.MethodPatch {
					target += "/" + writer.ID
				} else {
					body["name"] = "escalated"
				}
				response := agentRequest(t, checked, method, target, body, writer.Token)
				require("a token cannot grant a scope it lacks", response.Code, response.Body.String(), http.StatusForbidden)
				if decodeBody[refusalAnswer](t, response).Code != "OAUTH_SCOPE_REQUIRED" {
					t.Fatalf("scope refusal = %s", response.Body.String())
				}
			}
			for _, test := range []struct {
				id     string
				scopes []string
			}{
				{writer.ID, []string{model.ScopeRead}},
				{reader.ID, []string{model.ScopePerson}},
			} {
				response := dispatchRequest(t, checked, http.MethodPatch, path+"/"+test.id, map[string]any{"scopes": test.scopes}, "alice")
				require("read-only conversion stays refused", response.Code, response.Body.String(), http.StatusBadRequest)
				if decodeBody[refusalAnswer](t, response).Code != "TOKEN_SCOPES_INPUT" {
					t.Fatalf("read-only refusal = %s", response.Body.String())
				}
			}
			for _, id := range []string{other.ID, "00000000-0000-4000-8000-000000000000"} {
				for _, method := range []string{http.MethodPatch, http.MethodDelete} {
					var body any
					if method == http.MethodPatch {
						body = map[string]any{"scopes": []string{model.ScopePerson}}
					}
					response := dispatchRequest(t, checked, method, path+"/"+id, body, "alice")
					require("an unheld token stays missing", response.Code, response.Body.String(), http.StatusNotFound)
					want := "NOT_FOUND"
					if version == "/api/v2" {
						want = "AGENT_TOKEN_NOT_FOUND"
					}
					if decodeBody[refusalAnswer](t, response).Code != want {
						t.Fatalf("missing-token refusal = %s, want %s", response.Body.String(), want)
					}
				}
			}
			patch := func() agentTokenRow {
				t.Helper()
				response := keyedRequest(t, checked, http.MethodPatch, path+"/"+writer.ID,
					map[string]any{"scopes": []string{model.ScopePerson}}, "alice", "owner-token-scopes")
				require("change scopes", response.Code, response.Body.String(), http.StatusOK)
				if strings.Contains(response.Body.String(), writer.Token) {
					t.Fatal("the scope update returned the plaintext token")
				}
				return decodeBody[agentTokenRow](t, response)
			}
			for range 2 {
				changed := patch()
				if changed.ID != writer.ID || !slices.Equal(changed.Scopes, []string{model.ScopePerson}) || !changed.ExpiresAt.Equal(writer.ExpiresAt) {
					t.Fatalf("scope update = %+v, want the writer with person and unchanged expiry", changed)
				}
			}
			refused := agentRequest(t, checked, http.MethodPost, path, map[string]any{"name": "after-narrowing"}, writer.Token)
			require("the narrowed token loses approve immediately", refused.Code, refused.Body.String(), http.StatusForbidden)
			if decodeBody[refusalAnswer](t, refused).Code != "OAUTH_SCOPE_REQUIRED" {
				t.Fatalf("narrowed-token refusal = %s", refused.Body.String())
			}
			for _, token := range []agentTokenResponse{reader, writer} {
				var first time.Time
				for attempt := range 2 {
					response := dispatchRequest(t, checked, http.MethodDelete, path+"/"+token.ID, nil, "alice")
					require("revoke an own token", response.Code, response.Body.String(), http.StatusNoContent)
					revoked := listedToken(t, checked, version, "alice", token.ID)
					if revoked.RevokedAt == nil || (attempt > 0 && !revoked.RevokedAt.Equal(first)) {
						t.Fatalf("revoke attempt %d: metadata=%+v, first revocation=%s", attempt, revoked, first)
					}
					first = *revoked.RevokedAt
				}
				response := agentRequest(t, checked, http.MethodGet, "/api/v1/whoami", nil, token.Token)
				require("the revoked token fails authentication", response.Code, response.Body.String(), http.StatusUnauthorized)
				if decodeBody[refusalAnswer](t, response).Code != "TOKEN_REVOKED" {
					t.Fatalf("revoked-token refusal = %s", response.Body.String())
				}
			}
			ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "alice"})
			var role string
			var visible, stored, secrets int
			if err := deps.Store.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from agent_tokens)`).Scan(&role, &visible); err != nil || role != store.RequestRole || visible != 0 {
				t.Fatalf("unwrapped request read: role=%q visible=%d err=%v, want dispatch_app and zero rows", role, visible, err)
			}
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from agent_tokens),
				(select count(*) from request_keys where position(convert_to($1, 'UTF8') in coalesce(response, ''::bytea)) > 0
					or position($1 in coalesce(recovery::text, '')) > 0)
			`, writer.Token).Scan(&stored, &secrets); err != nil || stored != 2 || secrets != 0 {
				t.Fatalf("stored writer count=%d cached secrets=%d err=%v, want two writers and no plaintext", stored, secrets, err)
			}
		})
	}
}

func TestPersonalTokenOwnerBoundaryKeepsProjectChecks(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := tokenOwnerBoundaryServer(t)
	seedMember(t, database, deps, "alice", "restricted", "")
	seedExec(t, database, "projects and restricted membership", `
		insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', 'bob'), ('HIDDEN', 'Hidden', 'bob');
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SEEN', 'person', 'alice', '{"kind":"user","id":"bob"}')
	`)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/me/agent-tokens"
		for _, test := range []struct {
			projects []string
			scopes   []string
			code     string
		}{
			{nil, []string{model.ScopePerson}, "PROJECTS_REQUIRED"},
			{[]string{"HIDDEN"}, []string{model.ScopePerson}, "TOKEN_PROJECTS_INPUT"},
			{[]string{"SEEN"}, []string{model.ScopeRead}, "TOKEN_PROJECTS_INPUT"},
		} {
			response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"name": "refused", "projects": test.projects, "scopes": test.scopes,
			}, "alice")
			if response.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, response).Code != test.code {
				t.Fatalf("restricted mint of %v with %v: status=%d body=%s, want 400 %s", test.projects, test.scopes, response.Code, response.Body.String(), test.code)
			}
		}
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "permitted", "projects": []string{"SEEN", "SEEN"}, "scopes": []string{model.ScopePerson},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("restricted mint listing SEEN: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := decodeBody[createAgentTokenResponse](t, response); !slices.Equal(got.Projects, []string{"SEEN"}) {
			t.Fatalf("restricted token projects=%v, want SEEN once", got.Projects)
		}
	}
	var refused int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from agent_tokens where name = 'refused'`).Scan(&refused); err != nil || refused != 0 {
		t.Fatalf("stored %d refused tokens: %v", refused, err)
	}
}

func TestPersonalTokenOwnerBoundaryRefusesAnUndeclaredRule(t *testing.T) {
	t.Parallel()
	handler, database, _, served := tokenOwnerBoundaryServer(t)
	writer := mintPersonalToken(t, handler, "alice", "kept", []string{model.ScopePerson})
	without := http.NewServeMux()
	for _, route := range served.routes() {
		if route.Pattern != "/api/v1/me/agent-tokens" && route.Pattern != "/api/v1/me/agent-tokens/{id}" &&
			route.Pattern != "/api/v2/me/agent-tokens" && route.Pattern != "/api/v2/me/agent-tokens/{id}" {
			continue
		}
		route.OwnerRules = slices.DeleteFunc(slices.Clone(route.OwnerRules), func(rule store.OwnerRule) bool {
			return rule == store.OwnerManagesPersonalTokens
		})
		without.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/me/agent-tokens"
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete} {
			target := path
			var body any
			switch method {
			case http.MethodPost:
				body = map[string]any{"name": "must-not-mint"}
			case http.MethodPatch:
				target += "/" + writer.ID
				body = map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
			case http.MethodDelete:
				target += "/" + writer.ID
			}
			response := dispatchRequest(t, refusingRule(t, without, store.OwnerManagesPersonalTokens), method, target, body, "alice")
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("%s %s without its token rule: status=%d body=%s, want 500", method, target, response.Code, response.Body.String())
			}
		}
	}
	var tokens int
	var scopes []string
	var revoked *time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from agent_tokens), scopes, revoked_at from agent_tokens where id = $1`, writer.ID).Scan(&tokens, &scopes, &revoked); err != nil || tokens != 1 || !slices.Equal(scopes, []string{model.ScopePerson}) || revoked != nil {
		t.Fatalf("undeclared-rule control changed tokens: count=%d scopes=%v revoked=%v err=%v", tokens, scopes, revoked, err)
	}
}
