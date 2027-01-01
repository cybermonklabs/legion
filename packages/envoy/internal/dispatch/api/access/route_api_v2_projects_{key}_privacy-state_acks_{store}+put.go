package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Caller: core.CallerRule{Kind: core.CallerPrivacyStoreForAPI}, Versions: core.OnlyV2ForAPI,
		Internal: core.InternalAddress{Programs: []core.Program{core.PrivacyStore}, Pattern: "/projects/{key}/privacy/acks/{store}"},
		Sight:    core.SightPathForAPI, PrivacyStoresReach: true,
		Description: "Record a listed store's acknowledgement at the project's open privacy revision. " +
			"Send held when access is held, or none when the store holds no data for the project. " +
			"A listed store can acknowledge only for itself. If the project has no open preparation at that revision, Dispatch returns 409 PRIVACY_REVISION_STALE and records nothing.",
		Handler: (&Server{Server: s}).putProjectPrivacyAck,
		Body:    core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: projectPrivacyAckInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: projectPrivacyAck{}},
		Scope:   core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Resource: "acks", Kind: core.KindItemForAPI, Key: "{store}",
		NoRequestKey: true,
		GoingExempt:  "a listed store acknowledges the project's privacy revision itself, which no agent's command does",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal, privacyRevisionRefusal,
			{Condition: apicode.PrivacyAckHeldInvalid, Code: apicode.InvalidBody},
		},
		RefusalForm: core.RefusalProblem,
	}
})
