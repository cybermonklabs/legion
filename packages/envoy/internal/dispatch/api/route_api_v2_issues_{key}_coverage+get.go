package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/coverage", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/issues/{key}/coverage"),
		Description: "List requirements from the spec document and the conversation with their references, words, states and counts of checks and plan tasks on this issue and its visible descendants. " +
			"Settled conversation requirements report a missing check or a missing plan task even before there is a Plan. " +
			"Document requirements report a missing check immediately and a missing task only once the issue has a Plan. Proposals raise neither gap. " +
			"Each gap names the node reference or document block ID. With neither kind of requirement the answer says `the spec marks no requirements`. A gap never refuses a read. 404 ISSUE_NOT_FOUND.",
		Handler:  s.getIssueCoverageV2,
		Resource: "coverage", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
		Refusals: documentRefusals(undeclaredKeyRefusal, issueMissingRefusal),
	}
})
