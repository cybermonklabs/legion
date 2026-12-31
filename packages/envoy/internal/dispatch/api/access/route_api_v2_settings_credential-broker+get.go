package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings/credential-broker", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI,
		Read:  s.DeclaredRead("GET /api/v1/credentials/capabilities"),
		Description: "What the credential pages may offer against this deployment's secrets broker, relayed from the " +
			"broker's own RFC 8414 metadata rather than from any Dispatch setting: " +
			"machine_code_page whether the broker still serves the device grant, so whether a machine ever prints a " +
			"code for a person to type, and dispatch_sign_in whether it serves a Dispatch sign-in " +
			"(BROKER_DISPATCH_SIGNIN=on), so whether a page offers a sign-in's guidance; each false for a Dispatch " +
			"with no broker. Needs the person scope.",
		Handler:  s.GetCredentialCapabilities,
		Resource: "credential-broker", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.CredentialCapabilities{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
