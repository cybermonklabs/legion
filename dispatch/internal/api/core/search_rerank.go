package core

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/rerank"
)

type SearchReranking struct {
	Client      rerank.Reranker
	Timeout     time.Duration
	EverySearch bool
}
