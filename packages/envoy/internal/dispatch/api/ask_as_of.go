package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func queueSingleAskAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(*model.Ask) bool {
	apply := core.QueueAsksAtTheCut(ctx, b, ids, trees)
	if apply == nil {
		return func(*model.Ask) bool { return false }
	}
	return func(ask *model.Ask) bool {
		return apply(ask, "/ask")
	}
}

func openAsksAtTheCut(ctx context.Context, asks []openAsk) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := core.ElementsOf("/asks")
	for index := range asks {
		if asks[index].WaitingOnPerson == "" {
			core.LeaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
}
