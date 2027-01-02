package legion

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/issuechanges"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueChangeOperations binds the lists of a day's changes of issues to handlers that run on the server that
// server answers.
func IssueChangeOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(issuechanges.DesignGates, func(ctx context.Context, in *issuechanges.DayInput) (*issuechanges.DesignGatesAnswer, error) {
			list, err := listVisibleDay(ctx, server(), in, issuechanges.DesignGatePaging, designGateChanges)
			return &issuechanges.DesignGatesAnswer{Body: list}, err
		}, routing.Hooks{}),
		routing.Bind(issuechanges.Workflow, func(ctx context.Context, in *issuechanges.DayInput) (*issuechanges.WorkflowAnswer, error) {
			list, err := listVisibleDay(ctx, server(), in, issuechanges.WorkflowPaging, workflowChanges)
			return &issuechanges.WorkflowAnswer{Body: list}, err
		}, routing.Hooks{}),
	}
}

type visibleDay[T any] struct {
	selected, from, order string
	scan                  pgx.RowToFunc[T]
	place                 func(T) keyset.Place
}

func listVisibleDay[T any](ctx context.Context, s *core.Server, in *issuechanges.DayInput, paging resource.Paging, changes visibleDay[T]) (list dispatchwire.List[T], err error) {
	caller, err := core.AdmittedActor(in.Callers())
	if err != nil {
		return list, err
	}
	day, err := utcDay(in.Day)
	if err != nil {
		return list, err
	}
	page, err := paging.Open(in.Address(), in.Limit)
	if err != nil {
		return list, err
	}
	err = s.InCallerSnapshot(ctx, caller, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) (err error) {
		list.Items, list.Next, list.Total, err = resource.Read(ctx, tx, page, resource.Rows[T]{
			Select: changes.selected, From: changes.from, Arguments: visibleDayArguments(day, viewer), Scan: changes.scan, Place: changes.place,
		})
		return err
	})
	return list, err
}

func visibleDayArguments(day time.Time, viewer model.Viewer) []any {
	return []any{day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer)}
}

func utcDay(text string) (time.Time, error) {
	day, err := time.Parse(time.DateOnly, text)
	if err != nil {
		return time.Time{}, apicode.Refuse(apicode.InvalidQuery, "day must be a UTC date, YYYY-MM-DD (got %q)", text)
	}
	return day, nil
}
