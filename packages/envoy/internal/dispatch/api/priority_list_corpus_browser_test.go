package api

import (
	"os"
	"testing"
)

// TestWriteTheListCorpusForABrowser writes R1's corpus of production's counts (buildListCorpus:
// 17,646 issues, 14 live priorities, priority-01 the largest with 2,977 issues, 1,286 of them
// open) into the database DISPATCH_LIST_CORPUS_URL names, and leaves it there for a Dispatch
// server and a browser to read: e2e/acceptance/priority-page-lab.sh, the check c-paged-page,
// migrates that database through this test and then serves it. The database must exist and hold
// nothing. Unset, the test skips: no other test or lane names a database to keep, and the corpus
// tests build their own clone of the same corpus (seedListCorpus).
func TestWriteTheListCorpusForABrowser(t *testing.T) {
	// Not parallel: buildListCorpus writes listCorpusBuilt, which the corpus tests' template build
	// (seedListCorpus) writes too, so this runs alone before them.
	databaseURL := os.Getenv("DISPATCH_LIST_CORPUS_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_LIST_CORPUS_URL names no database to write the list corpus into; e2e/acceptance/priority-page-lab.sh sets it")
	}
	if err := buildListCorpus(t, databaseURL); err != nil {
		t.Fatalf("write the list corpus into the database DISPATCH_LIST_CORPUS_URL names: %v", err)
	}
	corpus := listCorpusBuilt
	corpus.hold(t)
	t.Log(corpus.String())
}
