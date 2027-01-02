package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadEventLogPage reads from q the events of the whole log, up to the id through, that query asks for.
// ctx has to hold what the caller sees in the snapshot of q (core.SnapshotViewerOf).
func (s *Server) ReadEventLogPage(ctx context.Context, q store.Queryer, through int64, query core.EventsQuery) (core.EventRows, error) {
	after := int64(0)
	if query.After != nil {
		after = *query.After
	}
	arguments := []any{after, through}
	selection := ` where e.id > $1 and e.id <= $2`
	if query.Before != nil {
		arguments = append(arguments, *query.Before)
		selection += fmt.Sprintf(` and e.id < $%d`, len(arguments))
	}
	if len(query.IDs) > 0 {
		arguments = append(arguments, query.IDs)
		selection += fmt.Sprintf(` and e.id = any($%d)`, len(arguments))
	}
	caller, _, _ := core.AdmittedCallerIn(ctx)
	prefix, visible, arguments, err := eventLogRecordVisibility(ctx, caller, arguments)
	if err != nil {
		return core.EventRows{}, err
	}
	arguments = append(arguments, query.Limit+1, query.Offset)
	return s.ReadEventLogRows(ctx, q, prefix, fmt.Sprintf(`%s%s order by e.id %s limit $%d offset $%d`,
		selection, visible, core.SqlDirection(query.Sort), len(arguments)-1, len(arguments)), arguments...)
}
