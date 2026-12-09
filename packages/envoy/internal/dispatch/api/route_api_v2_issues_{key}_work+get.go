package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/work", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "A consistent present-only view of original workflows/tasks, selected definitions, contextual bindings, reservations, " +
			"agreed verification obligations, dispositions and actual merge inclusions. A contextual view grants no access to another source. " +
			"The issue, every original source and referenced destination must be visible to the credential. " +
			"The selection's embedded dispositions and agreed-verification entries the credential cannot see are left out; any other record it cannot see refuses the view. " +
			"Progress and scheduling remain source-daemon facts.",
		Handler: s.getIssueWork, Resource: "work", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: workgraph.IssueWorkView{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, {Condition: apicode.CanonicalRecordMissing, Code: apicode.WorkNotFound}},
	}
})
