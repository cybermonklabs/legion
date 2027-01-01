package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/credentials/capabilities",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightDeployment,
	Description: "What the credential pages may offer against this deployment's secrets broker, relayed from the broker's own RFC 8414 metadata rather than from any Dispatch setting: machine_code_page says whether the broker still serves the device grant, so whether a machine ever prints a code for a person to type, and dispatch_sign_in whether it serves a Dispatch sign-in (BROKER_DISPATCH_SIGNIN=on), so whether a page offers a sign-in's guidance.",
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetCredentialCapabilities(w, r) },
	Successor:   core.SuccessorIs(http.MethodGet, "/settings/credential-broker"),
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: CredentialCapabilities{}},
})
