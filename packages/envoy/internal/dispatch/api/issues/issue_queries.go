package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func TextsForViewer[T any](ctx context.Context, everyRow, limited T) (texts T, viewerArgument []any) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return everyRow, nil
	}
	return limited, []any{string(access.VisibilityArgument(viewer))}
}

const ListingClosedAskedAtCut = `($9::timestamptz is not null or $10::timestamptz is not null)`

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go

var IssueListOrder = issuekit.IssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc`

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go
