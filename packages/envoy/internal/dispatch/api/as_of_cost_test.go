package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	derived, counts, err := searchcorpus.DeriveAsOfCorpus(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return derived, counts
}
