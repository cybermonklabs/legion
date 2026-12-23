package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state `envoy-dispatch lens-kind-add` checks while its
// write waits for the kind id's lock outside its transaction, and requires the answer the changed
// state calls for (storetest.RunCheckCase): another add of the same id holds the lock and adds the
// kind meanwhile, and the command reads the catalogue under the lock and refuses the held id.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/CMD1", func(t *testing.T) {
		database := storetest.Open(t)
		kind := graphstore.LensKind{ID: "checked-kind", Words: "a kind added behind a held lock", Source: "A source", Reference: "a reference"}
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/CMD1",
			Form: "BeginHolding",
			Lock: storetest.HeldKey(graphstore.LensKindKey(kind.ID)),
			Write: func(ctx context.Context) string {
				_, err := addLensKind(ctx, database, kind)
				var held *graphstore.LensKindHeldError
				if errors.As(err, &held) {
					return "err=held"
				}
				return "err=" + storetest.CheckErr(err)
			},
			Change: func(ctx context.Context, tx pgx.Tx) error {
				_, err := graphstore.AddLensKind(ctx, tx, kind, time.Now().UTC())
				return err
			},
			Want: "err=held",
		})
	})
}
