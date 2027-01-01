//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func WriteReasoningAs(t *testing.T, database *store.Store, issue string, author model.Actor, nodes ...issuekit.ReasoningNodeForTest) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := issuekit.WriteReasoningNodesForTest(ctx, tx, *issuekit.NewReasoningWriteForTest(issuekit.ReasoningWriteFieldsForTest{
			ReasoningCaller: *issuekit.NewReasoningCallerForTest(core.ReasoningCallerFieldsForTest{Proving: author, Recorded: author}), Issue: issue, At: time.Now().UTC(), Nodes: nodes,
		}))
		return err
	}); err != nil {
		t.Fatalf("write the reasoning nodes under %s as %s: %v", issue, author.ID, err)
	}
}
