package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func requireClosedToTheRequest(t *testing.T, ctx context.Context, tx pgx.Tx, when string, tables ...string) {
	t.Helper()
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("%s the request runs as %q, %v, want %s", when, role, err, store.RequestRole)
	}
	for _, table := range tables {
		err := pgx.BeginFunc(ctx, tx, func(read pgx.Tx) error {
			_, err := read.Exec(ctx, `select from `+table)
			return err
		})
		if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s the request's own read of %s: %v, want SQLSTATE %s", when, table, err, pgerrcode.InsufficientPrivilege)
		}
	}
}

type refreshingProvider struct{ revoked []string }

func (*refreshingProvider) Refresh(context.Context, string) (githuboauth.Tokens, error) {
	return githuboauth.Tokens{AccessToken: "second_not_a_secret", RefreshToken: "second_refresh_not_a_secret", AccessExpiresIn: time.Hour, RefreshExpiresIn: 24 * time.Hour}, nil
}

func (p *refreshingProvider) Revoke(_ context.Context, token string) error {
	p.revoked = append(p.revoked, token)
	return nil
}

// TestAGitHubAccountIsLinkedReadRefreshedAndUnlinkedWithItsTablesClosed holds what the server's assembly gives its
// GitHub connections: with the pool of its requests in place of its own, no step of an account works.
func TestAGitHubAccountIsLinkedReadRefreshedAndUnlinkedWithItsTablesClosed(t *testing.T) {
	t.Parallel()
	_, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	onRequests := store.NewGitHubConnections(storetest.Request(t, database).Pool, testSigningKey)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	const nonce, person = "nonce-1", "alice"
	user := githuboauth.User{ID: 77, Login: "octo-alice"}
	first := githuboauth.Tokens{AccessToken: "first_not_a_secret", RefreshToken: "first_refresh_not_a_secret", AccessExpiresIn: time.Hour, RefreshExpiresIn: 24 * time.Hour}
	provider := &refreshingProvider{}
	var claim store.GitHubLinkClaim
	var linked store.GitHubConnection
	for _, step := range []struct {
		name string
		take func(*store.GitHubConnections) error
	}{
		{"start the link", func(connections *store.GitHubConnections) error {
			return connections.StartLink(ctx, nonce, person, principal, time.Minute)
		}},
		{"claim the link", func(connections *store.GitHubConnections) error {
			taken, err := connections.ClaimLink(ctx, nonce, person, principal, time.Minute)
			if err == nil {
				claim = taken
			}
			return err
		}},
		{"complete the link", func(connections *store.GitHubConnections) error {
			return connections.CompleteLink(ctx, claim, user, first, provider)
		}},
		{"read the account", func(connections *store.GitHubConnections) error {
			read, err := connections.Get(ctx, principal)
			if err == nil {
				linked = read
			}
			return err
		}},
		{"refresh its token", func(connections *store.GitHubConnections) error {
			next, err := connections.Refresh(ctx, linked, provider)
			if err == nil {
				linked = next
			}
			return err
		}},
		{"open its token", func(connections *store.GitHubConnections) error {
			token, err := connections.AccessToken(ctx, linked)
			if err == nil && token != "second_not_a_secret" {
				t.Errorf("the account's token reads %q, want the refreshed one", token)
			}
			return err
		}},
		{"unlink the account", func(connections *store.GitHubConnections) error {
			ended, err := connections.Unlink(ctx, principal, provider)
			if err == nil && ended.State != store.GitHubUnlinked {
				t.Errorf("after the unlink the account is %q", ended.State)
			}
			return err
		}},
	} {
		if err := step.take(onRequests); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: %s on the pool of requests: %v, want SQLSTATE %s", step.name, err, pgerrcode.InsufficientPrivilege)
		}
		if err := step.take(deps.GitHubConnections); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}
	if len(provider.revoked) != 1 || provider.revoked[0] != "second_not_a_secret" {
		t.Errorf("the unlink revoked %q, want the refreshed token", provider.revoked)
	}
}

func TestTheGitHubTestRoutesReachTheServersRecordsForARequest(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	seedExec(t, rig.database, "an open link and a held claim", `
		insert into github_pending_links (nonce, person, issuer, subject, connection_generation) values ('nonce-1', 'bob', 'https://issuer.example', 'bob', 0);
		insert into github_read_claims (read_key, repository, claimant, lease_until) values ('held', '`+snippetRepository+`', gen_random_uuid(), now() + interval '1 hour')`)
	deps := rig.servers[0].deps
	deps.Store = storetest.Request(t, rig.database)
	served := directServer(deps)
	send := func(handler http.HandlerFunc, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, method, target, body, "alice")
		response := httptest.NewRecorder()
		handler(response, request.WithContext(store.WithViewer(request.Context(), store.Viewer{Person: "alice", Open: true})))
		return response
	}
	for _, input := range []map[string]any{
		{"kind": "visibility", "repository": snippetRepository, "age_ms": 1000},
		{"kind": "proof", "repository": snippetRepository, "github_user_id": "10", "age_ms": 1000},
		{"kind": "token", "github_user_id": "10", "expires_in_ms": 1000},
		{"kind": "pending_link", "person": "bob", "age_ms": 1000},
		{"kind": "read_claim", "repository": snippetRepository},
	} {
		if response := send(served.ageGitHubState, http.MethodPost, "/api/v1/github/_test/age", input); response.Code != http.StatusNoContent {
			t.Errorf("age the %s as a request: %d %s, want %d", input["kind"], response.Code, response.Body, http.StatusNoContent)
		}
	}
	for _, query := range []string{"kind=generation", "kind=visibility", "kind=proof&github_user_id=10"} {
		if response := send(served.getGitHubAuthority, http.MethodGet, "/api/v1/github/_test/authority?repository="+snippetRepository+"&"+query, nil); response.Code != http.StatusOK {
			t.Errorf("read %s as a request: %d %s, want %d", query, response.Code, response.Body, http.StatusOK)
		}
	}
}
