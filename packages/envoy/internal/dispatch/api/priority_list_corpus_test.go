package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listCorpusTemplate is the key of the template the list corpus is built in (storetest.OpenFilled),
// so the tests share one build per binary and each clones a clean database of its own.
const listCorpusTemplate = "the priority issue list corpus of production's counts and widths (writeListCorpus)"

// listCorpusBuilt is the template's metadata and census, written once inside OpenFilled's sync.Once.
var listCorpusBuilt listCorpus

// seedListCorpus returns a fresh database clone holding the corpus, settled and held to its counts
// and physical widths.
func seedListCorpus(t *testing.T) listCorpus {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: listCorpusTemplate, Fill: func(ctx context.Context, database *store.Store) error {
		built, err := writeListCorpus(ctx, database)
		if err == nil {
			listCorpusBuilt = built
		}
		return err
	}})
	corpus := listCorpusBuilt
	corpus.database = database
	if err := corpus.check(); err != nil {
		t.Fatal(err)
	}
	return corpus
}
