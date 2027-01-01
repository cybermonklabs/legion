package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/machine-login-lookups", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Read a machine login by its typed confirmation code: " +
			"a direct link can never approve a machine login. Writes nothing. Answers 200 the request as the secrets " +
			"broker records it. The broker answers a missing code " +
			"400 CODE_REQUIRED and a code no machine login has 404 NO_SUCH_CODE, relayed. Needs the person and " +
			"approve scopes; a credential scoped to one project is refused. " + BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).lookupMachineLoginV2,
		Resource: "machine-login-lookups", Kind: routing.KindComputation,
		Body:              routing.RequestBody{Kind: routing.BodyJSON, Type: cipherwire.MachineLookupRequest{}},
		Shape:             core.RouteShape{Status: http.StatusOK, Response: cipherwire.RecordResponse{}, Refusals: BrokerRefusalAnswers(BrokerLookupCall)},
		CreatesCredential: true,
		ApproveOnly:       true,
		Scope:             routing.ScopeDeployment,
		Refusals:          BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, BrokerLookupCall),
		Going:             goingapi.Declared{Own: goingapi.OwnAccess},
		RefusalForm:       routing.RefusalProblem,
	}
})
