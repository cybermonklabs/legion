//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func StateHistoryOfNode(t *testing.T, database *store.Store, kind, id string) []graphstore.Tuple {
	t.Helper()
	history, err := graphstore.History(context.Background(), database.Pool, kind, id, graphstore.AttributeState)
	if err != nil {
		t.Fatalf("read the state history of %s %s: %v", kind, id, err)
	}
	return history
}

type StoredState struct {
	State  string
	Tuples int
}
