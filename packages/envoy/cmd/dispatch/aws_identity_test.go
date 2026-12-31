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

func TestDispatchProjectAccessAcceptsOnlyTheListedAWSRole(t *testing.T) {
	const (
		role      = "arn:aws:iam::123456789012:role/workloads/cipherd"
		otherRole = "arn:aws:iam::123456789012:role/workloads/other"
		audience  = "dispatch-aws"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "aws")
	token := func(subject, principal, aud string) string {
		claims := issuer.Claims(subject, aud)
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": principal}
		return issuer.Mint(t, key, claims)
	}
	boot := resolveWith(t, map[string]string{
		"DISPATCH_OIDC_AWS_ISSUER":   issuer.URL(),
		"DISPATCH_OIDC_AWS_AUDIENCE": audience,
		"DISPATCH_ACCESS_ACCOUNTS":   role,
	})
	database := storetest.Open(t)
	options := routes.AppContextOptions{Store: database}
	if verifier := serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t))); verifier != nil {
		options.OIDC = verifier
	}
	handler := routerFor(t, boot, options)
	for _, test := range []struct {
		name, token, path string
		want              int
	}{
		{"listed role", token(role, role, audience), "/api/v1/access/person?person=someone@example.com", http.StatusOK},
		{"role unlisted by the same issuer", token(otherRole, otherRole, audience), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"different requesting role", token(role, otherRole, audience), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"token for another service", token(role, role, "envoy"), "/api/v1/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"listed role outside its route", token(role, role, audience), "/api/v1/whoami", http.StatusUnauthorized},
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
