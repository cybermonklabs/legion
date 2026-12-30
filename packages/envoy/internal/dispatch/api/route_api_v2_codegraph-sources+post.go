package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	row := codegraphAdminWrite("codegraph-sources", "Enroll a verified repository in the selected CodeGraph scope.", codegraphSourceInput{}, s.addCodegraphSource)
	row.Refusals = append(row.Refusals,
		apicode.Refusal{Condition: apicode.CodegraphSourceIdentityUnverified, Code: apicode.SourceAccess},
		apicode.Refusal{Condition: apicode.CodegraphTestBucketsUnverified, Code: apicode.CodegraphTestBucketsUnavailable},
	)
	return row
})
