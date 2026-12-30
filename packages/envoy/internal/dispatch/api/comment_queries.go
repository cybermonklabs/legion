package api

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func queueReplyChain(b *pgx.Batch, seedColumn, seedValue string, replies *[]model.Comment) {
	b.Queue(fmt.Sprintf(core.ReplyChainQuery, seedColumn), seedValue).Query(func(rows pgx.Rows) error {
		var err error
		*replies, err = core.ScanReplyChain(rows, *replies)
		return err
	})
}
