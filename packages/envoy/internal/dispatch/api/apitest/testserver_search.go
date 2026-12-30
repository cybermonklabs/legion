//go:build testhooks

package apitest

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type SearchTestOptions struct {
	SearchItemsWorkerRuns bool
	Embedder              embed.Embedder
	HedgeEmbedder         embed.Embedder
	Reranking             core.SearchReranking
	SearchHedgeAfter      time.Duration
	SearchAddedIssues     bool
	SlotWait              time.Duration
	EmbedBudget           time.Duration
	WriteSearchBudget     time.Duration
	CutStatementBound     time.Duration
	RelatedBound          time.Duration
}
