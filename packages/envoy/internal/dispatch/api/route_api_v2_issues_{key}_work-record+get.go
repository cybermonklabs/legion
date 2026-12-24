package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/work-record", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read the issue's A2 work record: its run epoch, mode, mode epoch and revision, the record's " +
			"revision, its custodian (the session the Legion daemon publishes as the issue's architect), each decision, " +
			"each session request with the attempt and state its role holder publishes, each A2 report, each " +
			"obligation (open or decided, with the time it became owed), the delivery set, the finalized pull " +
			"requests and the stored close basis. An issue with no record answers revision 0 and empty lists. " +
			"404 ISSUE_NOT_FOUND.",
		Handler: s.getWorkRecord, Resource: "work-record", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: engineevent.EngineWorkRecord{}},
		Refusals: []apicode.Refusal{issueMissingRefusal},
	}
})
