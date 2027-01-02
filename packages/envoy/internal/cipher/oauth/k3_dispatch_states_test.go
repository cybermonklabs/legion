package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testport"
)

// If this test fails because it is brittle, delete it.
func TestK3TradesByDispatchState(t *testing.T) {
	t.Parallel()
	const full, outside = "ada@example.com", "erin@other.example"
	admits := func(t *testing.T) projectaccess.Access {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			person := r.URL.Query().Get("person")
			kind := projectaccess.MemberFull
			if person == outside {
				kind = projectaccess.MemberRestricted
			}
			switch r.URL.Path {
			case "/api/internal/access/person":
				_ = json.NewEncoder(w).Encode(map[string]string{"person": person, "member_kind": kind})
			case "/api/internal/projects/ACC/membership":
				_ = json.NewEncoder(w).Encode(map[string]any{"project": "ACC", "visibility": "private", "person": person, "member_kind": kind, "visible": true})
			case "/api/internal/projects/OPEN/membership":
				_ = json.NewEncoder(w).Encode(map[string]any{"project": "OPEN", "visibility": "public", "person": person, "member_kind": kind, "visible": true})
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"NOT_FOUND"}`))
			}
		}))
		t.Cleanup(server.Close)
		return projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	}
	refuses := func(t *testing.T) projectaccess.Access {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"ACCESS_ACCOUNT_REQUIRED"}`))
		}))
		t.Cleanup(server.Close)
		return projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	}
	unreachable := func(t *testing.T) projectaccess.Access {
		return projectaccess.New("http://"+testport.Refused(t), projectaccesstest.StaticAccount("token"), nil)
	}
	states := []struct {
		name   string
		access func(*testing.T) projectaccess.Access
	}{
		{"no check", func(*testing.T) projectaccess.Access { return nil }},
		{"(a) admits the broker", admits},
		{"(b) answers 403", refuses},
		{"(c) cannot be reached", unreachable},
	}
	registry, err := identity.NewRegistry(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const minted = ""
	trades := []struct {
		name      string
		tokenType string
		person    string
		scope     string
		projects  []string
		want      []string
		wantScope string
	}{
		{name: "named entry, project ACC", tokenType: oauthwire.SubjectTokenTypeKubernetes, person: full, scope: oauthwire.ProjectScopeNamed, projects: []string{"ACC"},
			want: []string{minted, minted, "server_error", "temporarily_unavailable"}},
		{name: "full member's sign-in, no project", tokenType: oauthwire.SubjectTokenTypePerson, person: full, scope: oauthwire.ProjectScopePerson,
			want: []string{minted, minted, minted, minted}},
		{name: "full member's sign-in, project ACC", tokenType: oauthwire.SubjectTokenTypePerson, person: full, scope: oauthwire.ProjectScopePerson, projects: []string{"ACC"},
			want: []string{"invalid_request", minted, "server_error", "temporarily_unavailable"}},
		{name: "full member's machine, no project", tokenType: tokenTypeAccessToken, person: full,
			want: []string{minted, minted, "server_error", "temporarily_unavailable"}, wantScope: oauthwire.ProjectScopePerson},
		{name: "full member's machine, project ACC", tokenType: tokenTypeAccessToken, person: full, projects: []string{"ACC"},
			want: []string{"invalid_request", minted, "server_error", "temporarily_unavailable"}, wantScope: oauthwire.ProjectScopePerson},
		{name: "restricted member's machine, no project", tokenType: tokenTypeAccessToken, person: outside,
			want: []string{minted, "invalid_request", "server_error", "temporarily_unavailable"}, wantScope: oauthwire.ProjectScopePerson},
		{name: "restricted member's machine, private project ACC", tokenType: tokenTypeAccessToken, person: outside, projects: []string{"ACC"},
			want: []string{"invalid_request", "invalid_request", "server_error", "temporarily_unavailable"}},
		{name: "restricted member's machine, public project OPEN", tokenType: tokenTypeAccessToken, person: outside, projects: []string{"OPEN"},
			want: []string{"invalid_request", minted, "server_error", "temporarily_unavailable"}, wantScope: oauthwire.ProjectScopeNamed},
	}
	for _, trade := range trades {
		for i, state := range states {
			t.Run(trade.name+"/"+state.name, func(t *testing.T) {
				ctx := context.Background()
				p := &Provider{exchange: ExchangeConfig{Registry: registry, Projects: state.access(t)}}
				session := oauthstore.NewExchangeSession()
				var decided oauthwire.Claims
				var err error
				if trade.tokenType == tokenTypeAccessToken {
					request := oauth2.NewAccessRequest(session)
					request.Form = url.Values{
						FormSubjectTokenType:   {trade.tokenType},
						oauthwire.FormSession:  {"agent-1"},
						oauthwire.FormProjects: {oauthwire.JoinProjects(trade.projects)},
					}
					token := map[string]any{oauthwire.ExtraCredentialID: "credential-1", "sub": trade.person}
					claims, readErr := oauthwire.ReadClaims(token)
					if readErr != nil {
						t.Fatalf("read the machine access token's claims: %v", readErr)
					}
					_, err = p.decide(ctx, request, token, claims)
					decided = session.Decided
				} else {
					decided = oauthwire.Claims{Person: trade.person, ProjectScope: trade.scope, Session: "agent-1",
						Projects: storedProjects(trade.projects)}
				}
				if err == nil {
					err = p.projectAccess(ctx, trade.tokenType, session.Principal, decided)
				}
				got := minted
				if err != nil {
					var refusal *oauth2.RFC6749Error
					if !errors.As(err, &refusal) {
						t.Fatalf("the trade answered %v, not an OAuth error", err)
					}
					got = refusal.ErrorField
				}
				answer := got
				if answer == minted {
					answer = "minted " + decided.ProjectScope
				}
				t.Logf("ANSWER %-44s | %-22s | %s", trade.name, state.name, answer)
				if got != trade.want[i] {
					t.Fatalf("the trade answered %q, want %q", answer, trade.want[i])
				}
				if got == minted && trade.wantScope != "" && decided.ProjectScope != trade.wantScope {
					t.Fatalf("the trade minted project scope %v, want %s", decided.ProjectScope, trade.wantScope)
				}
			})
		}
	}
}
