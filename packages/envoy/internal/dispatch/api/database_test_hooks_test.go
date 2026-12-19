package api

import (
	"net/http"
	"testing"
	"time"
)

// The forget hook's local action (hookForgetDatabase) drops what the process kept from the
// database by its ids and counts: the list answers (here an issue's comments and its activity
// feed) and the comment lists. The browser harness restores a block's seeded rows in place, under
// the same ids and counts, so without it a row would be served what the server kept for the row
// before. The control is the read before the hook, which is answered from the kept bytes, so the
// check after it can fail. The fan-out to every process, and the pools it leaves alone, are
// TestTheForgetHookReadsAgainOnBothProcessesAndKeepsTheirConnections (cmd/dispatch).
func TestForgetDropsTheAnswersKeptFromTheDatabase(t *testing.T) {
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
			t.Fatalf("before the hook, a second read of %s wrote %d kept answers, want 1", target, written)
		}
	}
	if kept := keptLists(); kept == 0 {
		t.Fatal("before the hook, the comment lists kept no list, so their forgetting shows nothing")
	}

	if status, body := served.runTestHook(t.Context(), testHookCall{Hook: hookForgetDatabase}); status != http.StatusOK {
		t.Fatalf("the forget hook answered %d %s, want 200", status, body)
	}

	if kept := keptLists(); kept != 0 {
		t.Errorf("after the hook, the comment lists keep %d lists from before it", kept)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 0 {
			t.Errorf("after the hook, a read of %s wrote %d answers kept from before it, want 0", target, written)
		}
	}
}
