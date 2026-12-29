package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type asOfSyntheticCounts = searchcorpus.SyntheticCounts

func asOfSyntheticFinish(t *testing.T, database *store.Store, memory string, workers int) []string {
	t.Helper()
	steps, err := searchcorpus.AsOfSyntheticFinish(t.Context(), database, memory, workers)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}
