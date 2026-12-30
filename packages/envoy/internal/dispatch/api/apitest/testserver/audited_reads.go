//go:build testhooks

package testserver

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AskStatement(c asks.Case) string {
	return AskStatementFor(asks.Reader{Who: model.Actor{Kind: "user", ID: "alice"}}, c)
}

func AskStatementFor(reader asks.Reader, c asks.Case) string {
	batch := &pgx.Batch{}
	if _, err := api.ServerAskReadsForTest(UnsentAskServer()).Queue(core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer), batch, reader, c); err != nil {
		panic(err)
	}
	return batch.QueuedQueries[batch.Len()-1].SQL
}
