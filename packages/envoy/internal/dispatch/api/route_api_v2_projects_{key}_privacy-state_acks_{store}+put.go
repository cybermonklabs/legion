package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesProjectPrivacyState},
		Method:     http.MethodPut, Pattern: projectPrivacyAckPattern, Caller: callerRule{Kind: callerPrivacyStore},
		Sight: sightPath, PrivacyStoresReach: true,
		Description: "Record a listed store's acknowledgement at the project's open privacy revision. " +
			"Send held when access is held, or none when the store holds no data for the project. " +
			"A listed store can acknowledge only for itself. If the project has no open preparation at that revision, Dispatch returns 409 PRIVACY_REVISION_STALE and records nothing.",
		Handler: s.putProjectPrivacyAck,
		Body:    requestBody{Kind: bodyJSON, Type: projectPrivacyAckInput{}},
		Shape:   routeShape{Status: http.StatusOK, Response: projectPrivacyAck{}},
		Scope:   scopeProject, ProjectOf: projectPathProject,
		Resource: "acks", Kind: kindItem, Key: "{store}",
		NoRequestKey: true,
		Refusals:     []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, privacyStoreRefusal, privacyRevisionRefusal},
	}
})
