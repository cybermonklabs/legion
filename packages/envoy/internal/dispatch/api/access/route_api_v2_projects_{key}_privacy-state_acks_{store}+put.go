package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Caller: routing.Caller{Kind: routing.CallerPrivacyStore}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.PrivacyStore}, Pattern: "/projects/{key}/privacy/acks/{store}"},
		Sight:    routing.SightPath, PrivacyStoresReach: true,
		Description: "Record a listed store's acknowledgement at the project's open privacy revision. " +
			"Send held when access is held, or none when the store holds no data for the project. " +
			"A listed store can acknowledge only for itself. If the project has no open preparation at that revision, Dispatch returns 409 PRIVACY_REVISION_STALE and records nothing.",
		Handler: (&Server{Server: s}).putProjectPrivacyAck,
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: projectPrivacyAckInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: projectPrivacyAck{}},
		Scope:   routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Resource: "acks", Kind: routing.KindItem, Key: "{store}",
		NoRequestKey: true,
		GoingExempt:  "a listed store acknowledges the project's privacy revision itself, which no agent's command does",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal, privacyRevisionRefusal,
			{Condition: apicode.PrivacyAckHeldInvalid, Code: apicode.InvalidBody},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
