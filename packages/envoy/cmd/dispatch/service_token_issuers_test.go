package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each subject DISPATCH_PROJECT_REPOSITORY_READERS lists is bound to the issuer its entry names
// among the issuers DISPATCH_OIDC_ISSUER trusts. Two trusted clusters can each run a service
// account of the same name, so the listed subject's token from the other cluster is 401
// UNAUTHORIZED at the read of a project's repositories, the answer of a bearer Dispatch does not
// know, while the named cluster's token reads it (404 PROJECT_NOT_FOUND for a key no project
// holds). The control: with one bare issuer URL and an entry that names no issuer, the listed
// subject's token reads it as before, and the same subject from an issuer Dispatch does not trust
// is 401 OIDC_TOKEN_INVALID.
func TestEachListedSubjectIsAdmittedOnlyFromItsOwnIssuer(t *testing.T) {
	const reader, audience = "system:serviceaccount:cipher:cipherd", "dispatch"
	cipher, dispatch := oidctest.New(t), oidctest.New(t)
	fromCipher := cipher.Mint(t, cipher.PublishKey(t, "cipher-key"), cipher.Claims(reader, audience))
	fromDispatch := dispatch.Mint(t, dispatch.PublishKey(t, "dispatch-key"), dispatch.Claims(reader, audience))
	database := storetest.Open(t)
	read := func(t *testing.T, settings map[string]string, token string) (int, string) {
		t.Helper()
		boot := resolveWith(t, settings)
		request := httptest.NewRequest(http.MethodGet, "/api/v2/access/projects/GONE/repositories", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))}).ServeHTTP(response, request)
		return response.Code, errorCode(response)
	}
	for _, c := range []struct {
		name           string
		settings       map[string]string
		cipherStatus   int
		cipherCode     string
		dispatchStatus int
		dispatchCode   string
	}{
		{
			name: "two issuers, the entry naming the cipher cluster's",
			settings: map[string]string{
				"DISPATCH_OIDC_ISSUER":                "cipher=" + cipher.URL() + ",dispatch=" + dispatch.URL(),
				"DISPATCH_OIDC_AUDIENCE":              audience,
				"DISPATCH_PROJECT_REPOSITORY_READERS": reader + "=cipher",
			},
			cipherStatus: http.StatusNotFound, cipherCode: "PROJECT_NOT_FOUND",
			dispatchStatus: http.StatusUnauthorized, dispatchCode: "UNAUTHORIZED",
		},
		{
			name: "two issuers, the entry naming the dispatch cluster's",
			settings: map[string]string{
				"DISPATCH_OIDC_ISSUER":                "cipher=" + cipher.URL() + ",dispatch=" + dispatch.URL(),
				"DISPATCH_OIDC_AUDIENCE":              audience,
				"DISPATCH_PROJECT_REPOSITORY_READERS": reader + "=dispatch",
			},
			cipherStatus: http.StatusUnauthorized, cipherCode: "UNAUTHORIZED",
			dispatchStatus: http.StatusNotFound, dispatchCode: "PROJECT_NOT_FOUND",
		},
		{
			name: "the control: one bare issuer URL",
			settings: map[string]string{
				"DISPATCH_OIDC_ISSUER":                cipher.URL(),
				"DISPATCH_OIDC_AUDIENCE":              audience,
				"DISPATCH_PROJECT_REPOSITORY_READERS": reader,
			},
			cipherStatus: http.StatusNotFound, cipherCode: "PROJECT_NOT_FOUND",
			dispatchStatus: http.StatusUnauthorized, dispatchCode: "OIDC_TOKEN_INVALID",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if status, code := read(t, c.settings, fromCipher); status != c.cipherStatus || code != c.cipherCode {
				t.Errorf("the cipher cluster's token answered %d %s, want %d %s", status, code, c.cipherStatus, c.cipherCode)
			}
			if status, code := read(t, c.settings, fromDispatch); status != c.dispatchStatus || code != c.dispatchCode {
				t.Errorf("the dispatch cluster's token answered %d %s, want %d %s", status, code, c.dispatchStatus, c.dispatchCode)
			}
		})
	}

	// DISPATCH_ACCESS_ACCOUNTS's entries are bound the same way (serviceSubjects): the secrets
	// broker's account of the named cluster reads a person's access answer, and the same subject's
	// token from the other cluster is 401 UNAUTHORIZED there, a bearer Dispatch does not know.
	t.Run("two issuers, the access account naming the cipher cluster's", func(t *testing.T) {
		const broker = "system:serviceaccount:agent-secrets:broker"
		settings := map[string]string{
			"DISPATCH_OIDC_ISSUER":     "cipher=" + cipher.URL() + ",dispatch=" + dispatch.URL(),
			"DISPATCH_OIDC_AUDIENCE":   audience,
			"DISPATCH_ACCESS_ACCOUNTS": broker + "=cipher",
		}
		person := func(token string) (int, string) {
			boot := resolveWith(t, settings)
			request := httptest.NewRequest(http.MethodGet, "/api/v1/access/person?person=someone@example.com", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)}).ServeHTTP(response, request)
			return response.Code, errorCode(response)
		}
		brokerOf := func(issuer *oidctest.Issuer, kid string) string {
			return issuer.Mint(t, issuer.PublishKey(t, kid), issuer.Claims(broker, audience))
		}
		if status, code := person(brokerOf(cipher, "cipher-broker-key")); status != http.StatusOK {
			t.Errorf("the cipher cluster's access account answered %d %s, want 200", status, code)
		}
		if status, code := person(brokerOf(dispatch, "dispatch-broker-key")); status != http.StatusUnauthorized || code != "UNAUTHORIZED" {
			t.Errorf("the dispatch cluster's token of the access account's subject answered %d %s, want 401 UNAUTHORIZED", status, code)
		}
	})

	// Beside named issuers a token is admitted only as an entry of a subject list, so with none
	// listed neither cluster's token is a caller anywhere: an unscoped caller of two clusters would
	// let a service account of one name in either act as the other's, since an actor a write
	// records names its subject alone. The control: one bare issuer URL and no list keeps today's
	// unscoped caller.
	whoami := func(t *testing.T, settings map[string]string, token string) (int, string) {
		t.Helper()
		boot := resolveWith(t, settings)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))}).ServeHTTP(response, request)
		return response.Code, errorCode(response)
	}
	t.Run("two issuers and no list", func(t *testing.T) {
		settings := map[string]string{"DISPATCH_OIDC_ISSUER": "cipher=" + cipher.URL() + ",dispatch=" + dispatch.URL(), "DISPATCH_OIDC_AUDIENCE": audience}
		for name, token := range map[string]string{"the cipher cluster's": fromCipher, "the dispatch cluster's": fromDispatch} {
			if status, code := whoami(t, settings, token); status != http.StatusUnauthorized || code != "UNAUTHORIZED" {
				t.Errorf("GET /api/v1/whoami with %s token answered %d %s, want 401 UNAUTHORIZED", name, status, code)
			}
		}
	})
	t.Run("the control: one bare issuer URL and no list", func(t *testing.T) {
		if status, code := whoami(t, map[string]string{"DISPATCH_OIDC_ISSUER": cipher.URL(), "DISPATCH_OIDC_AUDIENCE": audience}, fromCipher); status != http.StatusOK {
			t.Errorf("GET /api/v1/whoami answered %d %s, want 200, the unscoped caller of one issuer", status, code)
		}
	})
}
