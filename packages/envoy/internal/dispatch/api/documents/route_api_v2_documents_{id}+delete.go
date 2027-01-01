package documents

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	row := removeDocumentRow(s)
	row.Pattern, row.Resource = "/documents/{id}", "documents"
	return row
})
