//go:build testhooks

package apitest

import (
	"time"
)

type AsksTestOptions struct {
	InboxStatementBound time.Duration
}
