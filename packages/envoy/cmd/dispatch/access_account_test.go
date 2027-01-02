package main

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestTheBrokersAccountReadsThePersonAnswer(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each row starts Dispatch against Postgres", storetest.DatabaseURLEnv)
	}
	const (
		ada      = "ada@example.test"
		audience = "dispatch"
		broker   = "system:serviceaccount:dispatch:envoy-broker"
	)
	cluster := oidctest.New(t)
	key := cluster.PublishKey(t, "workload-signing-key")
	mint := func(t *testing.T, subject, audience string) string {
		return cluster.Mint(t, key, cluster.Claims(subject, audience))
	}
	for _, row := range []struct{ name, reader string }{
		{"no repository reader", ""},
		{"with a repository reader", "system:serviceaccount:cipher:cipherd"},
	} {
		t.Run(row.name, func(t *testing.T) {
			issuer := oidctest.New(t)
			issuer.EnableCodeFlow(issuer.PublishKey(t, "sign-in-key"), cookieClientID, cookieClientSecret, loopbackCallback)
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
				"DISPATCH_IDENTITY":                   "cookie",
				"DISPATCH_SIGNIN_ISSUER":              issuer.URL(),
				"DISPATCH_SIGNIN_CLIENT_ID":           cookieClientID,
				"DISPATCH_SIGNIN_CLIENT_SECRET":       cookieClientSecret,
				"DISPATCH_SIGNIN_GROUP":               cookieGroup,
				"DISPATCH_INSECURE_COOKIE":            "1",
				"DISPATCH_OIDC_ISSUER":                cluster.URL(),
				"DISPATCH_OIDC_AUDIENCE":              audience,
				"DISPATCH_ACCESS_ACCOUNTS":            broker,
				"DISPATCH_PROJECT_REPOSITORY_READERS": row.reader,
			}, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}})
			process.waitHealthy(t)
			process.waitForHealth(t, 30*time.Second, "service-token issuer discovered", func(health healthBody) bool {
				return health.ServiceTokens != nil && *health.ServiceTokens
			})
			session := signInThroughAs(t, process, issuer, ada)
			minted := process.send(t, http.MethodPost, "/api/v2/me/agent-tokens", `{"name":"access-answer probe","scopes":["person"]}`, http.Header{
				"Cookie":         {session.Name + "=" + session.Value},
				"Sec-Fetch-Site": {"same-origin"},
			})
			var personal struct{ Token string }
			if err := json.Unmarshal(minted.body, &personal); err != nil || minted.status != http.StatusCreated || personal.Token == "" {
				t.Fatalf("mint Ada's personal token: status %d, code %q, JSON error %v", minted.status, minted.code(), err)
			}
			get := func(token, path string) httpAnswer {
				return process.send(t, http.MethodGet, path, "", http.Header{"Authorization": {"Bearer " + token}})
			}
			if reply := get(personal.Token, "/api/v1/whoami"); reply.status != http.StatusOK {
				t.Fatalf("Ada's personal token at whoami: %s, want 200", reply)
			}

			brokerToken := mint(t, broker, audience)
			account := ciphertoken.NewAccountToken("DISPATCH_TEST_ACCESS_ACCOUNT_TOKEN_FILE", writeFile(t, "access-account", brokerToken+"\n"))
			client := projectaccess.New(process.url(""), account, nil)
			person, err := client.Person(t.Context(), ada)
			if err != nil || person.MemberKind != "full" || person.Held || person.AsOf.IsZero() {
				t.Errorf("broker client reading Ada at /api/v2/access/person: %+v, %v; want full, held=false, and a nonzero as_of", person, err)
			}
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				path := prefix + "/access/person?person=" + ada
				reply := get(brokerToken, path)
				var wire struct {
					Person     string    `json:"person"`
					MemberKind string    `json:"member_kind"`
					Held       *bool     `json:"held"`
					AsOf       time.Time `json:"as_of"`
				}
				if err := json.Unmarshal(reply.body, &wire); err != nil || reply.status != http.StatusOK || wire.Person != ada || wire.MemberKind != "full" || wire.Held == nil || *wire.Held || wire.AsOf.IsZero() {
					t.Errorf("broker account reading Ada at %s: %s, want 200 with Ada's full member kind, held=false and a nonzero as_of", path, reply)
				}
			}
			for _, caller := range []struct {
				name, token string
				status      int
				code        string
			}{
				{"another workload", mint(t, "system:serviceaccount:dispatch:other", audience), http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"},
				{"Ada's personal token", personal.Token, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"},
				{"broker for another audience", mint(t, broker, "other-audience"), http.StatusUnauthorized, "OIDC_TOKEN_INVALID"},
			} {
				for _, prefix := range []string{"/api/v1", "/api/v2"} {
					path := prefix + "/access/person?person=" + ada
					if reply := get(caller.token, path); reply.status != caller.status || reply.code() != caller.code {
						t.Errorf("%s at %s: %s, want %d %s", caller.name, path, reply, caller.status, caller.code)
					}
				}
			}
		})
	}
}
