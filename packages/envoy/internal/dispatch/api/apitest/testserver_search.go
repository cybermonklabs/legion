//go:build testhooks

package apitest

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// OnOneConnection is the wait for a second connection of a search at a past time that takes none. A
// test server has it unless ReadsBeside is set, so that no test depends on which connections are free.
const OnOneConnection = -time.Nanosecond

type SearchTestOptions struct {
	SearchItemsWorkerRuns bool
	Embedder              embed.Embedder
	HedgeEmbedder         embed.Embedder
	SearchHedgeAfter      time.Duration
	SearchAddedIssues     bool
	SlotWait              time.Duration
	EmbedBudget           time.Duration
	WriteSearchBudget     time.Duration
	CutStatementBound     time.Duration
	RelatedBound          time.Duration
	ReadsBeside           bool
}
