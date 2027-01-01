package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
)

type SearchReranking struct {
	Client      rerank.Reranker
	Timeout     time.Duration
	EverySearch bool
}
