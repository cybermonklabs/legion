package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Auth: authAny,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read the issue's attestations in generation, attested task, attesting task, place, repository and pull request number order. " +
			"At one place, an attestation without a pull request comes first. " +
			"In an attestation with a pull request, read_head is that pull request's head, so compare a pull request's head " +
			"with read_head, not source_head. " +
			"The latest registered plan of each generation selects evidence by both task slugs and block IDs. " +
			"Where that plan names no task block IDs or no plan is registered, only evidence without block IDs is visible. " +
			"Served alike at /api/v1 and /api/v2 as {issue, attestations}, including for closed issues. " +
			"An issue with no matching evidence answers []. An unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueAttestations,
		Resource: "attestations", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: model.IssueAttestations{}},
		Refusals: []apicode.Refusal{issueMissingRefusal},
	}
})
