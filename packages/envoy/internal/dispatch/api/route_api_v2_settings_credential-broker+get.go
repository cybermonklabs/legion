package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/credential-broker", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/credentials/capabilities"),
		Description: "What the credential pages may offer against this deployment's secrets broker, relayed from the " +
			"broker's own RFC 8414 metadata rather than from any Dispatch setting: " +
			"machine_code_page whether the broker still serves the device grant, so whether a machine ever prints a " +
			"code for a person to type, and dispatch_sign_in whether it serves a Dispatch sign-in " +
			"(BROKER_DISPATCH_SIGNIN=on), so whether a page offers a sign-in's guidance; each false for a Dispatch " +
			"with no broker. Needs the credentials scope.",
		Handler:  s.getCredentialCapabilities,
		Resource: "credential-broker", Kind: kindSingleton,
		Shape:       routeShape{Status: http.StatusOK, Response: credentialCapabilities{}},
		OAuthScopes: routeScopeSet{model.ScopeCredentials},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
	}
})
