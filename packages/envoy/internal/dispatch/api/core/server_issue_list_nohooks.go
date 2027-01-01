//go:build !testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type issueListTestHooks struct{}

func (*issueListTestHooks) RunBeforeIssueStreamFetch(context.Context, int, pgx.Tx) error { return nil }

func (*issueListTestHooks) beforeRouteStatusSummaries() {}
