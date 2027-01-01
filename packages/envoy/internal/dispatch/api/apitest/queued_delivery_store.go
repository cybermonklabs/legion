//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var QueuedModes = []string{"aside", "btw", "steer"}

func RequireStoreCensusZero(t *testing.T, database *store.Store, what string) {
	t.Helper()
	if _, _, err := graphcensus.WriteOwedCommentNodes(context.Background(), database, 0); err != nil {
		t.Fatalf("run the comment pass %s: %v", what, err)
	}
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString(), false, docs.ReturnDeclined)
	if err != nil {
		t.Fatalf("take the store census %s: %v", what, err)
	}
	for _, kind := range report.Kinds {
		t.Logf("%s: kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			what, kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
	}
	if report.Differences() == 0 {
		return
	}
	var printed strings.Builder
	report.Write(&printed)
	t.Fatalf("the store census %s reads %d difference(s):\n%s", what, report.Differences(), printed.String())
}
