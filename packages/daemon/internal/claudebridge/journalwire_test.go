package claudebridge

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// withTestJournal gives b, a bridge a test runs without its loop, an open journal, and answers
// it. The test takes the end of each append as the loop does (settleJournal).
func withTestJournal(t *testing.T, b *bridge) *Journal {
	t.Helper()
	j, err := OpenJournal(context.Background(), JournalOptions{Path: JournalPath(t.TempDir(), "session")})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		_ = j.Close()
	})
	b.journal, b.journalDone, b.stop, b.recovered = j, make(chan error), stop, true
	return j
}

// settleJournal takes the end of the append in flight, as the loop does (journaled).
func settleJournal(t *testing.T, b *bridge) {
	t.Helper()
	b.journaled(testwait.Receive(t, "the end of the journal's append", b.journalDone))
}
