//go:build basebuild

package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheMoveStatementRuleCountsEachStatementOfABatch holds c-p99's statement rule
// (countOneInboxMoves) to the statements a move runs, not to its round trips. The writes send
// their statements in batches (store.WriteBatch), so a rule that counts a batch as one statement
// passes a write whose batch grows with the asks it moves. The test boots c-p99's rig
// (bootOneInboxHere), seeds its people and its counted moves, and has each counted move first send
// a batch of one statement for each ask it moves, on the request's context and through a pool the
// rig's own tracer traces, so each move's statements grow with its asks. It fails unless the
// writes the rule answers as breaking it are exactly those whose move of many moves more asks than
// any of their moves of one ask, as the seeded moves say (growingOneInboxWrites).
func TestTheMoveStatementRuleCountsEachStatementOfABatch(t *testing.T) {
	t.Parallel()
	here := bootOneInboxHere(t)
	seedOneInboxPeople(t, here.side.database)
	moves := seedOneInboxMoves(t, here.side.server)
	here.side.corpus = &oneInboxCorpus{moves: moves}
	grows := make(map[string]int, len(moves))
	for _, move := range moves {
		request := move.method + " " + move.path
		if _, seen := grows[request]; seen {
			t.Fatalf("two counted moves send %s", request)
		}
		grows[request] = len(move.asks)
	}
	expected := growingOneInboxWrites(moves)
	if len(expected) == 0 {
		t.Fatal("no write's move of many moves more asks than its moves of one ask, so the seeded moves cannot test the statement rule")
	}
	pool := storetest.Traced(t, here.side.database.Pool, here.reads, nil)
	handler := here.handler
	here.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if statements, counted := grows[r.Method+" "+r.URL.Path]; counted {
			batch := &pgx.Batch{}
			for range statements {
				batch.Queue("select 1")
			}
			if err := pool.SendBatch(r.Context(), batch).Close(); err != nil {
				t.Errorf("send a batch of %d statements before %s %s: %v", statements, r.Method, r.URL.Path, err)
			}
		}
		handler.ServeHTTP(w, r)
	})
	installOneInboxAudit(t, here.side.database)
	breaks, counts := countOneInboxMoves(t, here)
	var broken []string
	for _, found := range breaks {
		broken = append(broken, found.write)
	}
	slices.Sort(broken)
	broken = slices.Compact(broken)
	if !slices.Equal(broken, expected) {
		t.Errorf("the statement rule answered the writes %q as breaking it, want %q, each write whose move of many moves more asks "+
			"than any of its moves of one ask, now that each move sends a batch of one statement for each ask it moves: a rule that "+
			"counts a batch as one statement passes them\n%s", broken, expected, strings.Join(counts, "\n"))
	}
}

// growingOneInboxWrites answers, sorted, each write of moves whose move of many moves more asks
// than the most any of its moves of one ask moves: the writes whose statements grow with the asks
// they move once each move sends a batch of one statement for each ask it moves, which the
// statement rule must answer as breaking it.
func growingOneInboxWrites(moves []oneInboxMove) []string {
	most := map[string]int{}
	for _, move := range moves {
		if !move.many {
			most[move.write] = max(most[move.write], len(move.asks))
		}
	}
	var writes []string
	for _, move := range moves {
		if move.many && len(move.asks) > most[move.write] {
			writes = append(writes, move.write)
		}
	}
	slices.Sort(writes)
	return slices.Compact(writes)
}
