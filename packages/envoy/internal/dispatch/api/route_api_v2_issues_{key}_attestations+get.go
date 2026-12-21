package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read every attestation of the issue, one declaration that /api/v1 and /api/v2 serve and answer " +
			"alike: {issue, attestations}, each attestation as PUT /issues/{key}/attestations/{generation}/{task}/" +
			"{attester}/{place} answers it, of every generation, in the order of generation, attested task, attesting " +
			"task and place; [] for an issue no Legion daemon attested. A closed issue's read too. 404 " +
			"ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueAttestations,
		Resource: "attestations", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: model.IssueAttestations{}},
		Refusals: []apicode.Refusal{issueMissingRefusal},
	}
})
