//go:build !testhooks

package statekit

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type IssueListTestHooks struct{}

func (*IssueListTestHooks) RunBeforeIssueStreamFetch(context.Context, int, pgx.Tx) error { return nil }

func (*IssueListTestHooks) BeforeRouteStatusSummaries() {}
