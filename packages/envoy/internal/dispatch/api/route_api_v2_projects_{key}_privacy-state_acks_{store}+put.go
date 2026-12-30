package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Caller: callerRule{Kind: callerPrivacyStore},
		Sight: sightPath, PrivacyStoresReach: true,
		Description: "Record a listed store's acknowledgement at the project's open privacy revision. " +
			"Send held when access is held, or none when the store holds no data for the project. " +
			"A listed store can acknowledge only for itself. " +
			"An unlisted service account receives 401 UNAUTHORIZED. " +
			"Every other caller, and a store that names another store, receives 403 PRIVACY_STORE_REQUIRED for every key, whether or not a project holds it. A listed store receives 404 PROJECT_NOT_FOUND for a key that no project holds. If the project has no open preparation at that revision, Dispatch returns 409 PRIVACY_REVISION_STALE and records nothing.",
		Handler: s.putProjectPrivacyAck,
		Body:    requestBody{Kind: bodyJSON, Type: projectPrivacyAckInput{}},
		Shape:   routeShape{Status: http.StatusOK, Response: projectPrivacyAck{}},
		Scope:   scopeProject, ProjectOf: projectPathProject,
		Resource: "acks", Kind: kindItem, Key: "{store}",
		NoRequestKey: true,
		GoingExempt:  "a listed store acknowledges the project's privacy revision itself, which no agent's command does",
		Refusals:     []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, privacyStoreRefusal, privacyRevisionRefusal},
	}
})
