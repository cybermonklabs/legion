package api

import (
	"testing"
	"time"
)

// The browser harness puts an earlier copy of the database back under the server between rows
// (e2e/reset.ts's blockStates), and the copy holds again the ids and counts a kept answer is found
// by, for content the copy may not hold. So release forgets every such answer (forgetDatabaseReads):
// a list read after it is made from the database, not written from bytes kept before the copy.
// The reads before it are the control: an unchanged list's second read is written from what the
// first kept (TestASecondReadOfEachListIsAnsweredFromTheKeptBytes), and the comment lists hold the
// list each read built.
func TestReleaseForgetsTheAnswersKeptFromTheDatabaseBefore(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	_, comments, feed := listTargets(t, handler, "FORGT", 3)
	targets := []string{comments, feed}
	for _, target := range targets {
		listRead(t, handler, target, listReadOptions{trees: true})
	}
	readAgain := func(target string) uint64 {
		answered := served.listAnswers.answered()
		listRead(t, handler, target, listReadOptions{trees: true})
		return served.listAnswers.answered() - answered
	}
	keptLists := func() int {
		served.commentLists.mu.Lock()
		defer served.commentLists.mu.Unlock()
		return len(served.commentLists.items)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 1 {
			t.Fatalf("before the release, a second read of %s wrote %d kept answers, want 1", target, written)
		}
	}
	if kept := keptLists(); kept == 0 {
		t.Fatal("before the release, the comment lists kept no list, so their forgetting shows nothing")
	}

	served.forgetDatabaseReads()

	if kept := keptLists(); kept != 0 {
		t.Errorf("after the release, the comment lists keep %d lists from the database before it", kept)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 0 {
			t.Errorf("after the release, a read of %s wrote %d answers kept from the database before it, want 0", target, written)
		}
	}
}
