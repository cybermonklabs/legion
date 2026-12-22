package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAsOfSyntheticCheckRefusesADocumentsNameAndSlug holds the measurement's query check to
// accepting its own queries and rejecting lexemes found only in a document's name or slug.
func TestAsOfSyntheticCheckRefusesADocumentsNameAndSlug(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if err := asOfSyntheticCheckQueries(t.Context(), database, asOfSyntheticQueries); err != nil {
		t.Fatalf("the measurement's own queries: %v; want them passed", err)
	}
	_, words := asOfSyntheticItems()
	for _, query := range []string{asOfSyntheticSpecSlug, asOfSyntheticSpecName, words[0] + asOfSyntheticDocExtension} {
		err := asOfSyntheticCheckQueries(t.Context(), database, []string{query})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("the query %q shares ", query)) {
			t.Errorf("q=%q answered %v; want the lexeme it shares with a document's name or slug", query, err)
		}
	}
}

func newAsOfSyntheticCorpus(t *testing.T, counts asOfSyntheticCounts) *asOfSyntheticCorpus {
	t.Helper()
	corpus, err := makeAsOfSyntheticCorpus(counts)
	if err != nil {
		t.Fatal(err)
	}
	return corpus
}

func (c *asOfSyntheticCorpus) copyEvents(t *testing.T, database *store.Store) {
	t.Helper()
	if err := c.writeEvents(t.Context(), database); err != nil {
		t.Fatal(err)
	}
}

func dropAsOfSyntheticVectorIndexes(t *testing.T, database *store.Store) {
	t.Helper()
	if err := dropAsOfSyntheticIndexes(t.Context(), database); err != nil {
		t.Fatal(err)
	}
}

func asOfSyntheticFinish(t *testing.T, database *store.Store, memory string, workers int) {
	t.Helper()
	if _, err := finishAsOfSyntheticIndexes(t.Context(), database, memory, workers); err != nil {
		t.Fatal(err)
	}
}
