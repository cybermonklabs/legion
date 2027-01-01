//go:build testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type issueListTestHooks struct {
	IssueStreamBeforeFetch     func(ctx context.Context, fetch int, tx pgx.Tx) error `json:"-" dispatch:"private"`
	RouteStatusBeforeSummaries func()                                                `json:"-" dispatch:"private"`
}

func (h *issueListTestHooks) RunBeforeIssueStreamFetch(ctx context.Context, fetch int, tx pgx.Tx) error {
	if h.IssueStreamBeforeFetch == nil {
		return nil
	}
	return h.IssueStreamBeforeFetch(ctx, fetch, tx)
}

func (h *issueListTestHooks) BeforeRouteStatusSummaries() {
	if h.RouteStatusBeforeSummaries != nil {
		h.RouteStatusBeforeSummaries()
	}
}
