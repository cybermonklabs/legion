//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func FarEnds(t *testing.T, database *store.Store, kind, id, tupleKind string) []string {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool, kind, id, []string{tupleKind})
	if err != nil {
		t.Fatalf("read the %s of %s/%s: %v", tupleKind, kind, id, err)
	}
	ends := make([]string, len(held))
	for index, tuple := range held {
		ends[index] = tuple.ToKind + "/" + tuple.ToID
	}
	return ends
}
