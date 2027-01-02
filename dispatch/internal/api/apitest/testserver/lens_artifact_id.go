//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func RecordedArtifactID(t *testing.T, database *store.Store, lens issues.LensInvokedForTest) string {
	t.Helper()
	ctx := context.Background()
	stated, held, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindLens, lens.ID, graphstore.AttributeArtifactID)
	if err != nil {
		t.Fatalf("read the artifact_id of the lens %s: %v", lens.Address, err)
	}
	if !held {
		stated = ""
	}
	var carried *string
	if err := database.Pool.QueryRow(ctx, `select attributes->>$3 from graph_nodes where kind = $1 and id = $2`,
		graphstore.KindLens, lens.ID, graphstore.AttributeArtifactID).Scan(&carried); err != nil {
		t.Fatalf("read the row of the lens %s: %v", lens.Address, err)
	}
	row := ""
	if carried != nil {
		row = *carried
	}
	if row != stated {
		t.Errorf("the row of the lens %s carries the artifact_id %s, and its newest artifact_id tuple states %s", lens.Address, apitest.RowWords(row), apitest.RowWords(stated))
	}
	return apitest.RowWords(stated)
}
