//go:build testhooks

package apitest

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type SearchTestOptions struct {
	SearchItemsWorkerRuns bool
	Embedder              embed.Embedder
	SearchHedgeAfter      time.Duration
	SearchAddedIssues     bool
	SlotWait              time.Duration
	CutStatementBound     time.Duration
	RelatedBound          time.Duration
}
