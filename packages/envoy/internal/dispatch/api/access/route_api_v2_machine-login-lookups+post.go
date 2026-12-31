package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/machine-login-lookups", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Read a machine login by its typed confirmation code: " +
			"a direct link can never approve a machine login. Writes nothing. Answers 200 the request as the secrets " +
			"broker records it. The broker answers a missing code " +
			"400 CODE_REQUIRED and a code no machine login has 404 NO_SUCH_CODE, relayed. Needs the person and " +
			"approve scopes; a credential scoped to one project is refused. " + core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).lookupMachineLoginV2,
		Resource: "machine-login-lookups", Kind: core.KindComputationForAPI,
		Body:              core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: wire.MachineLookupRequest{}},
		Shape:             core.RouteShape{Status: http.StatusOK, Response: wire.RecordResponse{}, Refusals: core.BrokerRefusalAnswers(core.BrokerLookupCall)},
		CreatesCredential: true,
		ApproveOnly:       true,
		Scope:             core.ScopeDeploymentForAPI,
		Refusals:          core.BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, core.BrokerLookupCall),
		RefusalForm:       core.RefusalProblem,
	}
})
