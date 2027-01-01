//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func LensOn(read graph.NodeLensesForTest) string {
	if read.Lens == nil || read.Lens.On == nil {
		return "<nil>"
	}
	return *read.Lens.On
}

func StoredStateOf(t *testing.T, database *store.Store, address string) apitest.StoredState {
	t.Helper()
	node := StoredNodeOf(t, database, address)
	return apitest.StoredState{State: node.State, Tuples: len(apitest.StateHistoryOfNode(t, database, node.Kind, node.ID))}
}
