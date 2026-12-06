package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy/repository-joins/confirmations/{stopper}", Auth: authAny, Versions: onlyV2,
		Description: "Confirm an open join as that repository-scoped stopper's declared projected service-account subject. The body names repository, requested_at and a whole count from 0 through 2147483647. requested_at must be RFC 3339, exact to a microsecond; a nonzero finer digit is refused rather than rounded. A used-up, absent or differently dated join is 404 REPOSITORY_JOIN_NOT_FOUND. Each proof counts only for that join, and readiness is recalculated from the current setting.",
		Handler:     s.putRepositoryJoinConfirmation, Body: requestBody{Kind: bodyJSON, Type: repositoryJoinConfirmationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: repositoryJoinConfirmationAnswer{}},
		Scope: scopeProject, ProjectOf: projectPathProject, Resource: "join-confirmation", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, databaseUnavailableRefusal,
			{Condition: apicode.ClosingProofInvalid, Code: apicode.ClosingConfirmationInput},
			{Condition: apicode.ClosingConfirmerMissing, Code: apicode.ClosingConfirmerRequired},
			{Condition: apicode.RepositoryJoinMissing, Code: apicode.RepositoryJoinNotFound}},
	}
})
