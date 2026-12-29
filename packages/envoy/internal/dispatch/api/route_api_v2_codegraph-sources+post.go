package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var _ = declareRow(func(s *server) routeRow {
	row := codegraphAdminWrite("codegraph-sources", "Enable a repository and set its branch in the selected CodeGraph scope.", codegraphSourceInput{}, s.addCodegraphSource)
	row.Refusals = append(row.Refusals, apicode.Refusal{Condition: apicode.CodegraphDefaultBranchUnreadable, Code: apicode.SourceAccess})
	return row
})
