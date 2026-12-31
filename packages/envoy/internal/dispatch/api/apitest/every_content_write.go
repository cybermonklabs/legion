//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PageWriteState struct {
	Head    int64
	Updates int
}

func ReadPageWriteState(t *testing.T, database *store.Store, artifactID string) PageWriteState {
	t.Helper()
	var state PageWriteState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), count(*) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&state.Head, &state.Updates); err != nil {
		t.Fatalf("read the stored document %s: %v", artifactID, err)
	}
	return state
}
