package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Caller: core.CallerRule{Kind: core.CallerPrivacyStoreForAPI},
		Sight: core.SightPathForAPI, PrivacyStoresReach: true,
		Description: "Record a listed store's acknowledgement at the project's open privacy revision. " +
			"Send held when access is held, or none when the store holds no data for the project. " +
			"A listed store can acknowledge only for itself. " +
			"An unlisted service account receives 401 UNAUTHORIZED. " +
			"Every other caller, and a store that names another store, receives 403 PRIVACY_STORE_REQUIRED for every key, whether or not a project holds it. A listed store receives 404 PROJECT_NOT_FOUND for a key that no project holds. If the project has no open preparation at that revision, Dispatch returns 409 PRIVACY_REVISION_STALE and records nothing.",
		Handler: (&server{Server: s}).putProjectPrivacyAck,
		Body:    core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: projectPrivacyAckInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: projectPrivacyAck{}},
		Scope:   core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Resource: "acks", Kind: core.KindItemForAPI, Key: "{store}",
		NoRequestKey: true,
		GoingExempt:  "a listed store acknowledges the project's privacy revision itself, which no agent's command does",
		Refusals:     []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, privacyStoreRefusal, privacyRevisionRefusal},
	}
})
