package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var _ = declareRow(func(s *server) routeRow {
	row := codegraphAdminWrite("codegraph-sources", "Enroll a verified repository in the selected CodeGraph scope.", codegraphSourceInput{}, s.addCodegraphSource)
	row.Refusals = append(row.Refusals,
		apicode.Refusal{Condition: apicode.CodegraphSourceIdentityUnverified, Code: apicode.SourceAccess},
		apicode.Refusal{Condition: apicode.CodegraphTestBucketsUnverified, Code: apicode.CodegraphTestBucketsUnavailable},
	)
	return row
})
