package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestOnlyAListedServiceAccountIsACaller(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each row starts Dispatch against Postgres", storetest.DatabaseURLEnv)
	}
	const (
		audience          = "dispatch"
		broker            = "system:serviceaccount:dispatch:envoy-broker"
		reader            = "system:serviceaccount:cipher:cipherd"
		other             = "system:serviceaccount:dispatch:other"
		personRoute       = "/api/v1/access/person?person=ada@example.com"
		repositoriesRoute = "/api/v2/access/projects/ACME/repositories"
		rumRoute          = "/api/v2/rum/forward"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "service-token-key")
	for _, configuration := range []struct{ name, repositoryReader string }{
		{"no repository reader", ""},
		{"with a repository reader", reader},
	} {
		t.Run(configuration.name, func(t *testing.T) {
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
				"DISPATCH_OIDC_ISSUER":                issuer.URL(),
				"DISPATCH_OIDC_AUDIENCE":              audience,
				"DISPATCH_ACCESS_ACCOUNTS":            broker,
				"DISPATCH_PROJECT_REPOSITORY_READERS": configuration.repositoryReader,
			}})
			process.waitHealthy(t)
			process.waitForHealth(t, 30*time.Second, "service-token issuer discovered", func(health healthBody) bool {
				return health.ServiceTokens != nil && *health.ServiceTokens
			})
			process.createProject(t, "ACME", "Acme")
			browser := process.send(t, http.MethodPost, rumRoute, "", asUser(dispatchTestLogin))
			if browser.status != http.StatusServiceUnavailable || browser.code() != "RUM_DISABLED" {
				t.Fatalf("signed-in POST %s answered %s, want 503 RUM_DISABLED", rumRoute, browser)
			}

			for _, retired := range []struct{ method, path, body string }{
				{http.MethodGet, "/api/v1/projects/ACME/privacy-state", ""},
				{http.MethodPut, "/api/v1/projects/ACME/privacy-state/acks/archive", `{"revision":1,"held":"held"}`},
			} {
				answer := process.send(t, retired.method, retired.path, retired.body, asUser(dispatchTestLogin))
				if answer.status != http.StatusGone || answer.code() != "API_V1_ENDED" {
					t.Errorf("retired %s %s answered %s, want 410 API_V1_ENDED", retired.method, retired.path, answer)
				}
			}

			for _, caller := range []struct {
				name, subject                    string
				personStatus, repositoriesStatus int
			}{
				{"broker", broker, http.StatusOK, http.StatusForbidden},
				{"unlisted subject", other, http.StatusForbidden, http.StatusForbidden},
				{"repository reader", reader, http.StatusForbidden, http.StatusOK},
			} {
				if caller.subject == reader && configuration.repositoryReader == "" {
					continue
				}
				t.Run(caller.name, func(t *testing.T) {
					token := issuer.Mint(t, key, issuer.Claims(caller.subject, audience))
					header := http.Header{"Authorization": {"Bearer " + token}}
					for _, path := range []string{personRoute, repositoriesRoute, "/api/v1/whoami", "/api/v2", "/api/v2/covered-repositories", "/ws/live", rumRoute} {
						t.Run(path, func(t *testing.T) {
							status, code := http.StatusUnauthorized, "UNAUTHORIZED"
							switch path {
							case personRoute:
								status, code = caller.personStatus, "ACCESS_ACCOUNT_REQUIRED"
							case repositoriesRoute:
								status, code = caller.repositoriesStatus, "PROJECT_REPOSITORY_READER_REQUIRED"
							}
							if status == http.StatusOK {
								code = ""
							}
							method := http.MethodGet
							if path == rumRoute {
								method = http.MethodPost
							}
							answer := process.send(t, method, path, "", header)
							if answer.status != status || answer.code() != code {
								t.Errorf("%s %s answered %s, want %d %s", method, path, answer, status, code)
							}
						})
					}
				})
			}
		})
	}
}

func TestCompiledDispatchAdmitsOnlyTheBrokerRosterReader(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the compiled server needs Postgres", storetest.DatabaseURLEnv)
	}
	const (
		account    = "system:serviceaccount:receipt:reader"
		service    = "receipt-worker"
		member     = "roster-member@example.org"
		outsider   = "roster-outsider@example.org"
		restricted = "roster-restricted@example.org"
		origin     = "http://127.0.0.1"
		path       = "/api/v2/projects/ACME/exclusion-roster"
	)
	broker := ciphertest.NewRig(t, ciphertest.WithExchangeReadAccounts(account+"="+service+"="+service))
	proof := ciphertest.NewSigningKey(t)
	pod := broker.MintSubjectToken(t, account, "roster-reader-pod")
	trade := ciphertest.TokenForm(t, broker.URL, proof, ciphertest.PodExchangeForm(pod, ""))
	if trade.Status != http.StatusOK || trade.AccessToken == "" {
		t.Fatalf("the roster pod's exchange answered %d, want a broker token", trade.Status)
	}
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "dispatch-service")
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "broker-account", broker.UIToken+"\n"),
		"DISPATCH_EXCLUSION_ROSTER_READERS":         "ACME=" + service,
		"DISPATCH_SERVER_URL":                       origin,
		"DISPATCH_OIDC_ISSUER":                      issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":                    "dispatch",
		"DISPATCH_ACCESS_ACCOUNTS":                  account,
	}})
	process.waitHealthy(t)
	process.waitForHealth(t, 30*time.Second, "service-token issuer discovered", func(health healthBody) bool {
		return health.ServiceTokens != nil && *health.ServiceTokens
	})
	process.createProject(t, "ACME", "Acme")
	if _, err := database.Pool.Exec(t.Context(), `
		with people_seed as (
			insert into people (email, member_kind)
			values ($1, 'full'), ($2, 'full'), ($3, 'restricted') returning email
		)
		update projects set visibility = 'private', owner = (select email from people_seed where email = $1)
		where key = 'ACME'`, member, outsider, restricted); err != nil {
		t.Fatalf("prepare private roster: %v", err)
	}
	request := ciphertokentest.NewCallerWith(t, proof).Signed(t, http.MethodGet, origin+path, trade.AccessToken)
	response := process.send(t, http.MethodGet, path, "", request.Header)

	var roster struct {
		Project string
		Emails  []string
	}
	if err := json.Unmarshal(response.body, &roster); err != nil || response.status != http.StatusOK || roster.Project != "ACME" || !slices.Equal(roster.Emails, []string{member}) {
		t.Fatalf("broker token's private roster = %s, decoded %+v (%v); want 200 with ACME's member", response, roster, err)
	}
	if response.header.Get("Cache-Control") != "no-store" {
		t.Fatal("the private roster did not set Cache-Control: no-store")
	}
	for _, caller := range []struct {
		name, code string
		header     http.Header
		status     int
	}{
		{"project owner", "SERVICE_CALLER_REQUIRED", asUser(member), http.StatusForbidden},
		{"full member outside the private project", "PROJECT_NOT_FOUND", asUser(outsider), http.StatusNotFound},
		{"restricted member outside the project", "RESTRICTED_MEMBER", asUser(restricted), http.StatusForbidden},
		{"Kubernetes bearer listed for access answers", "UNAUTHORIZED",
			http.Header{"Authorization": {"Bearer " + issuer.Mint(t, key, issuer.Claims(account, "dispatch"))}}, http.StatusUnauthorized},
		{"unlisted Kubernetes bearer", "UNAUTHORIZED",
			http.Header{"Authorization": {"Bearer " + issuer.Mint(t, key, issuer.Claims("system:serviceaccount:receipt:other", "dispatch"))}}, http.StatusUnauthorized},
	} {
		t.Run(caller.name, func(t *testing.T) {
			answer := process.send(t, http.MethodGet, path, "", caller.header)
			if answer.status != caller.status || answer.code() != caller.code {
				t.Errorf("roster answered %s, want %d %s", answer, caller.status, caller.code)
			}
		})
	}
	t.Run("full member outside the project", func(t *testing.T) {
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'ACME'`); err != nil {
			t.Fatalf("make the project visible to full members: %v", err)
		}
		answer := process.send(t, http.MethodGet, path, "", asUser(outsider))
		if answer.status != http.StatusForbidden || answer.code() != "SERVICE_CALLER_REQUIRED" {
			t.Errorf("public roster answered %s, want 403 SERVICE_CALLER_REQUIRED", answer)
		}
	})
}
