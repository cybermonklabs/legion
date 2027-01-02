package api_test

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hubsLoginAccount = "system:serviceaccount:example-ns:example-login"
	hubsLoginPath    = "/v1/nats/login/introspect"
)

func hubsLoginOf(provider *oauth.Provider) *api.NATSLogin {
	return &api.NATSLogin{
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			return provider.IntrospectReading(ctx, token, config.NATSAuthReader(), func(error) {})
		},
		Database: func() string { return "example-database" },
	}
}

func (ts *testServer) askAsTheHubsLogin(t *testing.T, account string, form url.Values) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+hubsLoginPath, strings.NewReader(form.Encode()), map[string]string{
		"Authorization": "Bearer " + ts.accountToken(t, account, "", time.Hour), "Content-Type": "application/x-www-form-urlencoded",
	}))
}

func TestTheHubsLoginReadsWhatCiphersOwnLoginReads(t *testing.T) {
	t.Parallel()
	moment := time.Now()
	ts := newTestServerWith(t, func(d *api.Deps) {
		withProvider(t, func(c *oauth.Config) { c.IntrospectionNow = func() time.Time { return moment } })(d)
		d.APIAccounts[inCluster(hubsLoginAccount)] = api.NATSLoginAccount()
		d.NATSLogin = hubsLoginOf(d.OAuth)
	})
	reader, err := ciphertoken.NewLoginReader(ts.URL, bearer(ts.accountToken(t, hubsLoginAccount, "", time.Hour)), nil, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	const ada = "ada@example.com"
	for _, row := range []struct {
		name   string
		claims *oauthwire.Claims
		live   bool
	}{
		{"a person's session", &oauthwire.Claims{Person: ada}, true},
		{"a machine's session held for a person", &oauthwire.Claims{Service: "example-fleet", HeldFor: ada}, true},
		{"a session that was told its path", &oauthwire.Claims{Person: ada, Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"}}, true},
		{"a session whose program runs no path", &oauthwire.Claims{Person: ada, Programs: []string{}}, true},
		{"a token for the hub alone", &oauthwire.Claims{Person: ada, Introspectors: []string{"nats:auth"}}, true},
		{"a token for another reader", &oauthwire.Claims{Person: ada, Introspectors: []string{"kubernetes:" + dispatchAccount}}, false},
		{"a token that nobody issued", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, token := testwait.Context(t), "example-unknown-token"
			if row.claims != nil {
				claims := *row.claims
				claims.Session, claims.ProjectScope, claims.Projects = "example-session", oauthwire.ProjectScopePerson, []string{"ACME"}
				var err error
				token, err = ts.deps.OAuth.MintGrantToken(ctx, storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
					Session: claims.Session, Principal: ada, Subject: ada, ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
				}), "example-key")
				if err != nil {
					t.Fatalf("mint the token: %v", err)
				}
			}
			want, err := ts.deps.NATSLogin.Introspect(ctx, token)
			if err != nil || want.Active != row.live || row.live && want.HoldPerson != ada {
				t.Fatalf("the login in the broker reads %+v, %v; want a token that is live: %t, with the hold of %s", want, err, row.live, ada)
			}
			got, database, err := reader.Read(ctx, token)
			if err != nil || database != "example-database" || !reflect.DeepEqual(got, want) {
				t.Errorf("the login outside the broker reads %+v from the database %q, %v; want %+v from example-database", got, database, err, want)
			}
		})
	}
}

func TestOnlyTheHubsLoginMayAsk(t *testing.T) {
	t.Parallel()
	accountOf := func(caller string) string { return "system:serviceaccount:example-ns:example-" + caller }
	ts := newTestServerWith(t, func(d *api.Deps) {
		for _, caller := range api.KnownCallers() {
			d.APIAccounts[inCluster(accountOf(caller))] = ciphertest.Caller(t, caller)
		}
		d.APIAccounts[inCluster(hubsLoginAccount)] = api.NATSLoginAccount()
	})
	refused := func(who string, got answered) {
		t.Helper()
		if got.status != http.StatusForbidden || decode[wireError](t, got.body).Code != "ACCOUNT_LACKS_POWER" {
			t.Errorf("%s = %d %s, want 403 ACCOUNT_LACKS_POWER", who, got.status, got.body)
		}
	}
	form := url.Values{"token": {"example-unknown-token"}, "left_ms": {"30000"}}
	for _, caller := range api.KnownCallers() {
		refused(caller+" asking as the hub's login", ts.askAsTheHubsLogin(t, accountOf(caller), form))
	}
	if got := ts.askAsTheHubsLogin(t, hubsLoginAccount, form); got.status != http.StatusOK {
		t.Errorf("the hub's login asking = %d %s, want 200", got.status, got.body)
	}
	token := map[string]string{"Authorization": "Bearer " + ts.accountToken(t, hubsLoginAccount, "", time.Hour)}
	for _, route := range api.KeySetRoutes() {
		if route.Class != api.KeySetAccount || route.Pattern == hubsLoginPath {
			continue
		}
		refused("the hub's login at "+route.Method+" "+route.Pattern, send(t, http.DefaultClient, request(t, route.Method, ts.URL+concretePath(route.Pattern), nil, token)))
	}
}

func TestTheHubsLoginsTimeBoundsTheQuestion(t *testing.T) {
	t.Parallel()
	deadlines := make(chan time.Time, 1)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(hubsLoginAccount)] = api.NATSLoginAccount()
		d.NATSLogin.Introspect = func(ctx context.Context, _ string) (oauthwire.Introspection, error) {
			deadline, _ := ctx.Deadline()
			deadlines <- deadline
			return oauthwire.Introspection{}, nil
		}
	})
	const left = 700 * time.Millisecond
	asked := time.Now()
	got := ts.askAsTheHubsLogin(t, hubsLoginAccount, url.Values{"token": {"example-token"}, "left_ms": {"700"}})
	took := time.Since(asked)
	if got.status != http.StatusOK {
		t.Fatalf("a question with 700 ms left = %d %s, want 200", got.status, got.body)
	}
	if deadline := <-deadlines; deadline.Before(asked.Add(left)) || deadline.After(asked.Add(took+left)) {
		t.Errorf("the question ends at %v, want %s after it began, between %v and %v", deadline, left, asked, asked.Add(took))
	}
	for _, wrong := range []string{"0", "-1", "30001", "soon", ""} {
		got := ts.askAsTheHubsLogin(t, hubsLoginAccount, url.Values{"token": {"example-token"}, "left_ms": {wrong}})
		if got.status != http.StatusBadRequest || decode[wireError](t, got.body).Code != "INVALID_REQUEST" {
			t.Errorf("a question with left_ms=%s = %d %s, want 400 INVALID_REQUEST", wrong, got.status, got.body)
		}
	}
}
