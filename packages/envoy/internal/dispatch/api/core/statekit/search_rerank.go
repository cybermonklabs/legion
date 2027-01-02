package statekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

type SearchReranking struct {
	Client      rerank.Reranker
	Timeout     time.Duration
	EverySearch bool
}
