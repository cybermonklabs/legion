package main

import (
	"net/http"
	"os"
	"testing"
	"time"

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
					for _, path := range []string{personRoute, repositoriesRoute, "/api/v1/whoami", "/api/v2", "/api/v1/covered-repositories", "/api/v2/covered-repositories", "/ws/live", rumRoute} {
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
