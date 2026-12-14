//go:build cgo

package claimwalk

import (
	"strings"
	"testing"
	"time"
)

// ParseJSON waits while another of the package's calls of libpg_query holds libpgQuery, as a
// walk's scan or parse does: a test that classes statements beside a walk in the same process
// must not point standard error at a pipe of its own while the walk's call does. Once the lock is
// let go, it gives the statement's parse tree. The control is that the tree names the statement's
// table.
func TestParseJSONWaitsForTheWalksCallsOfLibpgQuery(t *testing.T) {
	t.Parallel()
	type parsed struct {
		tree string
		err  error
	}
	done := make(chan parsed, 1)
	libpgQuery.Lock()
	go func() {
		tree, err := ParseJSON("select key from issues where key = $1")
		done <- parsed{tree, err}
	}()
	select {
	case <-done:
		libpgQuery.Unlock()
		t.Fatal("ParseJSON returned while another call of libpg_query held libpgQuery")
	case <-time.After(200 * time.Millisecond):
	}
	libpgQuery.Unlock()
	if got := <-done; got.err != nil || !strings.Contains(got.tree, `"relname":"issues"`) {
		t.Fatalf("ParseJSON gives %q and %v, want the parse tree of a read of issues", got.tree, got.err)
	}
}
