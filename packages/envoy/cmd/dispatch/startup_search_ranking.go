package main

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	searchRanksBM25Line    = "dispatch: keyword search ranks with BM25"
	searchRanksBuiltinLine = "dispatch: keyword search ranks with PostgreSQL's built-in text search"
)

func logSearchRanking(ranking store.SearchRanking) {
	if ranking.Ranker() == store.RankerBM25 {
		slog.Info(searchRanksBM25Line, "pg_textsearch", ranking.Version())
		return
	}
	slog.Info(searchRanksBuiltinLine, "reason", ranking.Reason())
}
