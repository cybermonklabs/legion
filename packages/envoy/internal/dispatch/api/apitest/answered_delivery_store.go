//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RequireNoSessionNode(t *testing.T, database *store.Store, session, why string) {
	t.Helper()
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindSession, session); err != nil || held {
		t.Fatalf("the store holds a node of %s before the answer: %t (err %v), want none for %s", session, held, err, why)
	}
}
