package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheBrokersAccountReadsThePersonAnswer(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each row starts Dispatch against Postgres", storetest.DatabaseURLEnv)
	}

	cluster := newClusterIssuer(t)
	for _, row := range []struct{ name, repositoryReader string }{
		{"no repository reader", ""},
		{"with a repository reader", "system:serviceaccount:cipher:cipherd"},
	} {
		t.Run(row.name, func(t *testing.T) {
			google := newProcessGoogle(t)
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), domainSignInOptions(google, dispatchOptions{Env: map[string]string{
				"DISPATCH_OIDC_ISSUER":                cluster.issuer.URL(),
				"DISPATCH_OIDC_AUDIENCE":              brokerAccountAudience,
				"DISPATCH_ACCESS_ACCOUNTS":            brokerAccountSubject,
				"DISPATCH_PROJECT_REPOSITORY_READERS": row.repositoryReader,
			}}))
			process.waitHealthy(t)
			process.waitForHealth(t, 30*time.Second, "service-token issuer discovered", func(health healthBody) bool {
				return health.ServiceTokens != nil && *health.ServiceTokens
			})

			cookie := processSignIn(t, process, google, rigAda, googleSubject(rigAda))
			personal := processMintPersonalToken(t, process, cookie)
			if reply := processBearerGet(t, process, personal, "/api/v1/whoami"); reply.status != http.StatusOK {
				t.Fatalf("Ada's personal token at whoami: %s, want 200 before testing its refusal at the person route", reply)
			}

			account := ciphertoken.NewAccountToken(brokerAccountTokenFile, cluster.tokenFile(t, brokerAccountSubject, brokerAccountAudience))
			client := projectaccess.New(process.url(""), account, nil)
			person, err := client.Person(t.Context(), rigAda)
			if err != nil {
				t.Errorf("broker client reading Ada at /api/v1/access/person: %v (ErrBrokerRefused=%t), want an answer", err, errors.Is(err, dispatchread.ErrBrokerRefused))
			} else if person.MemberKind != "full" || person.Held || person.AsOf.IsZero() {
				t.Errorf("broker client reading Ada: %+v, want a full member who is not held with a nonzero as_of", person)
			}

			// The deployed client calls v1. Ask the v2 mount with the same projected credential.
			broker, err := account.Read()
			if err != nil {
				t.Fatal(err)
			}
			v2 := processBearerGet(t, process, broker, "/api/v2/access/person?person="+rigAda)
			var wire struct {
				Person         string    `json:"person"`
				MemberKind     string    `json:"member_kind"`
				MemberKindAsOf time.Time `json:"member_kind_as_of"`
				Held           *bool     `json:"held"`
				AsOf           time.Time `json:"as_of"`
			}
			if v2.status != http.StatusOK || json.Unmarshal([]byte(v2.body), &wire) != nil || wire.Person != rigAda || wire.MemberKind != "full" || wire.MemberKindAsOf.IsZero() || wire.Held == nil || *wire.Held || wire.AsOf.IsZero() {
				t.Errorf("broker account reading Ada at /api/v2/access/person: %s, want 200 with Ada's full member kind, held=false and both read times", v2)
			}

			for _, caller := range []struct {
				name, token string
				status      int
				code        string
			}{
				{"another workload", cluster.token(t, "system:serviceaccount:dispatch:other", brokerAccountAudience), http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"},
				{"Ada's personal token", personal, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"},
				{"broker for another audience", cluster.token(t, brokerAccountSubject, "other-audience"), http.StatusUnauthorized, "OIDC_TOKEN_INVALID"},
			} {
				for _, prefix := range []string{"/api/v1", "/api/v2"} {
					path := prefix + "/access/person?person=" + rigAda
					if reply := processBearerGet(t, process, caller.token, path); reply.status != caller.status || reply.code != caller.code {
						t.Errorf("%s at %s: %s, want %d %s", caller.name, path, reply, caller.status, caller.code)
					}
				}
			}
		})
	}
}
