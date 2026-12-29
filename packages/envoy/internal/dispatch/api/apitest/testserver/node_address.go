//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func WriteReasoningAs(t *testing.T, database *store.Store, issue string, author model.Actor, nodes ...api.ReasoningNodeForTest) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := api.WriteReasoningNodesForTest(ctx, tx, *api.NewReasoningWriteForTest(api.ReasoningWriteFieldsForTest{
			ReasoningCaller: *api.NewReasoningCallerForTest(api.ReasoningCallerFieldsForTest{Proving: author, Recorded: author}), Issue: issue, At: time.Now().UTC(), Nodes: nodes,
		}))
		return err
	}); err != nil {
		t.Fatalf("write the reasoning nodes under %s as %s: %v", issue, author.ID, err)
	}
}
