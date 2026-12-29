package main

import (
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	searchRanksBM25Line      = "dispatch: keyword search ranks with BM25"
	searchRanksBuiltinLine   = "dispatch: keyword search ranks with PostgreSQL's built-in text search"
	searchMoveUnfinishedLine = "dispatch: this process ranks with BM25 now; ending the move to it in the database failed, so the next boot ends it"
)

func settleSearchRanking(ctx context.Context, database *store.Store) error {
	ranking, err := database.SettleSearchRanking(ctx)
	if err != nil {
		return err
	}
	logSearchRanking(ranking)
	return nil
}

func endSearchMove(ctx context.Context, database *store.Store) {
	ranking, ended, err := database.EndSearchMove(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.Error(searchMoveUnfinishedLine, "error", err)
	case ended:
		logSearchRanking(ranking)
	}
}

func logSearchRanking(ranking store.SearchRanking) {
	if ranking.Ranker() == store.RankerBM25 {
		slog.Info(searchRanksBM25Line, "pg_textsearch", ranking.Version())
		return
	}
	slog.Info(searchRanksBuiltinLine, "reason", ranking.Reason())
}
