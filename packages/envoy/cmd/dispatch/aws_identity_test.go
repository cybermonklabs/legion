package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConfigCheckKeepsAWSRolesBesideARefusedProjectedIssuer(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/team=blue,green/cipherd=reader"
	env := map[string]string{
		"DISPATCH_OIDC_ISSUER":       "cluster=not-a-url",
		"DISPATCH_OIDC_AUDIENCE":     "dispatch-projected",
		"DISPATCH_OIDC_AWS_ISSUER":   "https://aws-identity.example.com",
		"DISPATCH_OIDC_AWS_AUDIENCE": "dispatch-aws",
		"DISPATCH_ACCESS_ACCOUNTS":   `["` + role + `","system:serviceaccount:stores:reader=cluster"]`,
		"DISPATCH_PRIVACY_STORES":    `["archive/` + role + `"]`,
	}
	names := configCheckNames(t, env)
	if !names["DISPATCH_OIDC_ISSUER"] || names["DISPATCH_OIDC_AWS_ISSUER"] ||
		names["DISPATCH_ACCESS_ACCOUNTS"] || names["DISPATCH_PRIVACY_STORES"] {
		t.Fatalf("config check named %v; want the projected issuer refused while the AWS accounts remain valid", names)
	}
}

func TestDispatchProjectAccessAcceptsOnlyTheListedAWSRole(t *testing.T) {
	for _, tc := range []struct{ name, role, access string }{
		{"plain comma list", "arn:aws:iam::123456789012:role/workloads/cipherd", "arn:aws:iam::123456789012:role/workloads/cipherd, system:serviceaccount:stores:reader=cluster"},
		{"equals in a plain list", "arn:aws:iam::123456789012:role/team=blue/cipherd=reader", "arn:aws:iam::123456789012:role/team=blue/cipherd=reader"},
		{"JSON list with a literal comma", "arn:aws:iam::123456789012:role/teams,example/cipherd=blue,green", `["arn:aws:iam::123456789012:role/teams,example/cipherd=blue,green","system:serviceaccount:stores:reader=cluster"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDispatchAWSProjectAccess(t, tc.role, tc.access)
		})
	}
}

func testDispatchAWSProjectAccess(t *testing.T, role, access string) {
	t.Helper()
	const (
		otherRole = "arn:aws:iam::123456789012:role/workloads/other"
		audience  = "dispatch-aws"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws")
	projected := oidctest.New(t)
	projectedKey := projected.PublishKey(t, "cluster")
	token := func(subject, principal, aud string) string {
		claims := issuer.Claims(subject, aud)
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": principal}
		return issuer.Mint(t, key, claims)
	}
	boot := resolveWith(t, map[string]string{
		"DISPATCH_OIDC_AWS_ISSUER":   issuer.URL(),
		"DISPATCH_OIDC_AWS_AUDIENCE": audience,
		"DISPATCH_ACCESS_ACCOUNTS":   access,
		"DISPATCH_OIDC_ISSUER":       "cluster=" + projected.URL(),
		"DISPATCH_OIDC_AUDIENCE":     audience,
	})
	database := storetest.Open(t)
	options := routes.AppContextOptions{Store: database}
	if verifier := serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t))); verifier != nil {
		options.OIDC = verifier
	}
	handler := routerFor(t, boot, options)
	listed := token(role, role, audience)
	for _, test := range []struct {
		name, token, path string
		want              int
	}{
		{"listed role", listed, "/api/v1/access/person?person=someone@example.com", http.StatusOK},
		{"role unlisted by the same issuer", token(otherRole, otherRole, audience), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"listed role signed by the projected issuer", projected.Mint(t, projectedKey, projected.Claims(role, audience)), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"different requesting role", token(role, otherRole, audience), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"token for another service", token(role, role, "envoy"), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"listed role outside its route", listed, "/api/v1/whoami", http.StatusUnauthorized},
		{"listed role after the refusals", listed, "/api/v1/access/person?person=someone@example.com", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+test.token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("status %d, want %d: %s", response.Code, test.want, response.Body)
			}
		})
	}
}

func TestDispatchAWSRoleWithCommaCanReadOnlyItsPrivacyStoreRoutes(t *testing.T) {
	const (
		role = "arn:aws:iam::123456789012:role/team=blue,green/archive=reader"
		path = "/api/v2/projects/GONE/privacy-state"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws")
	boot := resolveWith(t, map[string]string{
		"DISPATCH_OIDC_AWS_ISSUER":   issuer.URL(),
		"DISPATCH_OIDC_AWS_AUDIENCE": "dispatch",
		"DISPATCH_PRIVACY_STORES":    `["archive/arn:aws:iam::123456789012:role/team=blue,green/archive=reader"]`,
	})
	handler := routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t), OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))})
	call := func(role, path string) *httptest.ResponseRecorder {
		t.Helper()
		claims := issuer.Claims(role, "dispatch")
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]string{"principal_id": role}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, claims))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := call(role, path); response.Code != http.StatusNotFound || errorCode(response) != "PROJECT_NOT_FOUND" {
		t.Fatalf("the listed role's privacy-state response = %d %s, want the route's project lookup", response.Code, response.Body)
	}
	if response := call("arn:aws:iam::123456789012:role/team=blue,green/archive=writer", path); response.Code != http.StatusUnauthorized {
		t.Fatalf("the unlisted role's privacy-state response = %d %s, want 401", response.Code, response.Body)
	}
	if response := call(role, "/api/v1/access/person?person=someone@example.com"); response.Code != http.StatusUnauthorized {
		t.Fatalf("the privacy role's person access response = %d %s, want 401", response.Code, response.Body)
	}
}
