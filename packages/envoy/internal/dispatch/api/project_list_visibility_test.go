package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type projectListVisibilityItem struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

func TestProjectListsUseCurrentProjectGrants(t *testing.T) {
	t.Parallel()
	const (
		owner          = "project-list-owner@example.com"
		member         = "project-list-member@example.com"
		snapshotMember = "project-list-snapshot@example.com"
		restricted     = "project-list-restricted@example.com"
	)
	first := projectListVisibilityItem{Key: "PLALPHA", Name: "Open Workshop"}
	private := projectListVisibilityItem{Key: "PLPRIVATE", Name: "Reserved Archive"}
	last := projectListVisibilityItem{Key: "PLZULU", Name: "Open Library"}
	all := []projectListVisibilityItem{first, private, last}
	public := []projectListVisibilityItem{first, last}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
			sessions := peoplestore.NewPgSessionStore(database.Pool)
			hook := &afterTheViewerRead{}
			handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{
				store: database, tracer: hook,
				identity: identity.CookieIdentity{
					SigningKey: testSigningKey, Sessions: sessions,
					Membership: &identity.Membership{People: people, Sessions: sessions},
				},
			})
			if !served.deps.Store.Pool.IsRequest() {
				t.Fatal("fixture setup: the registered API has no request-role pool")
			}
			seedExec(t, database, "seed project-list members", `insert into people (email, member_kind) values
				($1, 'full'), ($2, 'full'), ($3, 'full'), ($4, 'restricted')`, owner, member, snapshotMember, restricted)
			seedExec(t, database, "seed two public projects and a private project between them by key", `
				insert into projects (key, name, owner, default_assignee, visibility) values
				($1, $2, $7, $7, 'public'), ($3, $4, $7, $7, 'private'), ($5, $6, $7, $7, 'public')`,
				first.Key, first.Name, private.Key, private.Name, last.Key, last.Name, owner)
			seedExec(t, database, "seed three explicit grants", `
				insert into project_access (project_key, principal_kind, principal, added_by) values
				($1, 'person', $3, jsonb_build_object('kind', 'user', 'id', $6::text)),
				($1, 'person', $4, jsonb_build_object('kind', 'user', 'id', $6::text)),
				($2, 'person', $5, jsonb_build_object('kind', 'user', 'id', $6::text))`,
				private.Key, last.Key, member, snapshotMember, restricted, owner)

			cookies := make(map[string]*http.Cookie)
			for _, login := range []string{owner, member, snapshotMember, restricted} {
				if err := people.SignIn(t.Context(), login, "fixture-refresh-token", login); err != nil {
					t.Fatalf("fixture setup: sign in %s: %v", login, err)
				}
				generation, err := sessions.EnsureSession(t.Context(), login)
				if err != nil {
					t.Fatalf("fixture setup: create session for %s: %v", login, err)
				}
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
				if err != nil {
					t.Fatalf("fixture setup: parse session cookie for %s: %v", login, err)
				}
				cookies[login] = cookie
			}
			send := func(t *testing.T, method, path, login string) *httptest.ResponseRecorder {
				t.Helper()
				request := newDispatchRequest(t, method, path, nil, "").WithContext(t.Context())
				request.AddCookie(cookies[login])
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			path := "/api/" + version + "/projects"
			laterPage := path + "?limit=1&offset=1"
			privateAccess := "/api/v2/projects/" + private.Key + "/access"

			t.Run("first_request_after_revocation", func(t *testing.T) {
				wantStatus(t, "fixture setup: member reads the granted private project",
					send(t, http.MethodGet, privateAccess, member), http.StatusOK)
				assertProjectListVisibility(t, version, "before revocation", send(t, http.MethodGet, path, member), 3, all)
				if version == "v2" {
					assertProjectListVisibility(t, version, "offset page before revocation",
						send(t, http.MethodGet, laterPage, member), 3, []projectListVisibilityItem{private})
				}
				wantStatus(t, "fixture setup: owner removes the member's private-project grant",
					send(t, http.MethodDelete, privateAccess+"/persons/"+member, owner), http.StatusOK)
				assertProjectListVisibility(t, version, "first fresh list after revocation",
					send(t, http.MethodGet, path, member), 2, public)
				if version == "v2" {
					assertProjectListVisibility(t, version, "offset page after revocation",
						send(t, http.MethodGet, laterPage, member), 2, []projectListVisibilityItem{last})
				}
				wantAccess(t, "the same member loses access to the private project", send(t, http.MethodGet, privateAccess, member),
					http.StatusNotFound, apicode.ProjectNotFound)
				if kind, err := access.MemberKind(t.Context(), database.Pool, member); err != nil || kind != model.MemberFull {
					t.Errorf("the signed caller after revocation has membership %q, %v, want full membership", kind, err)
				}
				assertProjectListVisibility(t, version, "owner still sees the private project", send(t, http.MethodGet, path, owner), 3, all)
			})

			t.Run("restricted_member", func(t *testing.T) {
				wantStatus(t, "fixture setup: restricted member reads the explicitly granted public project",
					send(t, http.MethodGet, "/api/v2/projects/"+last.Key+"/access", restricted), http.StatusOK)
				response := send(t, http.MethodGet, path, restricted)
				if response.Code == http.StatusForbidden {
					wantAccess(t, "restricted project-list refusal", response, http.StatusForbidden, apicode.RestrictedMember)
					if body := response.Body.String(); strings.Contains(body, private.Key) || strings.Contains(body, private.Name) {
						t.Errorf("restricted project-list refusal exposes the private project: %s", body)
					}
					t.Log("restricted project-list response: 403 (baseline gate)")
					return
				}
				assertProjectListVisibility(t, version, "restricted member's filtered list", response, 1, []projectListVisibilityItem{last})
			})

			t.Run("revocation_after_initial_viewer_read", func(t *testing.T) {
				wantStatus(t, "fixture setup: snapshot reader starts with the private-project grant",
					send(t, http.MethodGet, privateAccess, snapshotMember), http.StatusOK)
				awaitBackgroundWrites(t, served)
				hook.act = func() {
					accessWrite(t, database, "revoke the snapshot reader's grant", func(tx pgx.Tx) error {
						_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, private.Key,
							access.PrincipalPerson, snapshotMember, model.BrowserActor(owner))
						return err
					})
				}
				hook.armed.Store(true)
				response := send(t, http.MethodGet, path, snapshotMember)
				if !hook.ran.Load() {
					t.Fatalf("fixture setup: the initial viewer read did not trigger revocation, got %d %s", response.Code, response.Body)
				}
				assertProjectListVisibility(t, version, "revocation after the initial viewer read", response, 2, public)
			})
		})
	}
}

func assertProjectListVisibility(t *testing.T, version, when string, response *httptest.ResponseRecorder, total int, want []projectListVisibilityItem) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: HTTP %d, want 200; body %s", when, response.Code, response.Body)
	}
	var items []projectListVisibilityItem
	if version == "v1" {
		items = decodeBody[[]projectListVisibilityItem](t, response)
	} else {
		result := decodeBody[struct {
			Items []projectListVisibilityItem `json:"items"`
			Total int                         `json:"total"`
		}](t, response)
		items = result.Items
		if result.Total != total {
			t.Errorf("%s: total = %d, want %d", when, result.Total, total)
		}
	}
	if !slices.Equal(items, want) {
		t.Errorf("%s: %d projects %v, want %d projects %v", when, len(items), items, len(want), want)
	}
}
