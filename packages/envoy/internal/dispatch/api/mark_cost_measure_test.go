package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The two conditions use the same keyed path and database. Only the number of locks another
// backend holds differs; neither changing that number nor checking it is part of a sample.
func TestTheKeyedCommitCostsTheSameUnderFiveThousandHeldLocks(t *testing.T) {
	// Not parallel: it times commits, and other tests' statements on the same instance would skew them.
	if os.Getenv("DISPATCH_MARK_COST_MEASURE") != "1" {
		t.Skip("set DISPATCH_MARK_COST_MEASURE=1 to measure keyed commit cost")
	}
	const locks, samples, blockSize = 5000, 200, 20
	ctx := t.Context()
	database := storetest.Open(t)
	holder, err := database.Pool.Dedicated(ctx, "mark cost lock holder")
	if err != nil {
		t.Fatalf("open the lock holder's session: %v", err)
	}
	defer holder.Close(context.Background())

	sent := &storetest.SentStatements{}
	var elapsed time.Duration
	rig := newWritingRigWith(t, testServerOptions{store: storetest.SentStore(t, database, sent)},
		func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
			// The rig calls this seam after INSERT, immediately before tx.Commit. Its deferred
			// rollback of the closed transaction sends nothing to Postgres.
			var start time.Time
			err := write(r.Context(), func() { start = time.Now() })
			elapsed = time.Since(start)
			if err != nil {
				t.Fatalf("commit keyed write %d: %v", run, err)
			}
			answerRun(run, w, r)
		})

	heldTimes := make([]time.Duration, 0, samples)
	noneTimes := make([]time.Duration, 0, samples)
	for block := range 2 * samples / blockSize {
		times, wantLocks := &noneTimes, 0
		if block%2 == 0 {
			if _, err := holder.Exec(ctx, `select pg_advisory_lock(i) from generate_series(1, $1) as locks(i)`, locks); err != nil {
				t.Fatalf("take %d advisory locks: %v", locks, err)
			}
			times, wantLocks = &heldTimes, locks
		} else if _, err := holder.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Fatalf("release the advisory locks: %v", err)
		}
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted
		`, holder.PgConn().PID()).Scan(&count); err != nil {
			t.Fatalf("count the holder's advisory locks: %v", err)
		}
		if count != wantLocks {
			t.Fatalf("block %d: holder has %d granted advisory locks, want %d", block, count, wantLocks)
		}
		for i := range blockSize {
			key := fmt.Sprintf("mark-cost-%d", block*blockSize+i)
			if response := rig.send(t, "a", nil, "alice", key); response.Code != http.StatusCreated || replayed(response) {
				t.Fatalf("key %s: status=%d replayed=%v body=%s, want a new 201", key, response.Code, replayed(response), response.Body.String())
			}
			*times = append(*times, elapsed)
		}
	}

	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
	lockReads := countCommitLockReads(t, sent.Statements(), 2*samples)
	ms := func(duration time.Duration) float64 { return float64(duration) / float64(time.Millisecond) }
	held, none := markCostMedian(heldTimes), markCostMedian(noneTimes)
	delta := held - none
	fmt.Printf("mark cost: held median=%.3f none median=%.3f delta=%.3f pg_locks statements=%d\n", ms(held), ms(none), ms(delta), lockReads)
	if lockReads != 0 {
		t.Errorf("timed commits sent %d statements reading pg_locks, want 0", lockReads)
	}
	if delta > 500*time.Microsecond {
		t.Errorf("holding %d locks added %.3f ms to the median commit, want at most 0.500 ms", locks, ms(delta))
	}
}

// Each timed cell starts after the rig's insert and ends at COMMIT on the same connection. The
// requests run serially, so those statements delimit the timed cells without polling or copying
// the recorder mid-run. The recorder holds every connection of the store, and the server's own
// work can send on another one inside a cell, so a cell reads its own connection's statements
// alone: another connection's COMMIT neither ends it nor hides a pg_locks read of the commit.
func countCommitLockReads(t *testing.T, statements []storetest.SentStatement, wantCommits int) int {
	t.Helper()
	readsLocks := regexp.MustCompile(`(?i)\bpg_locks\b`)
	inCommit := map[uint64]bool{}
	commits, reads := 0, 0
	for _, statement := range statements {
		sql := strings.TrimSpace(statement.SQL)
		open := inCommit[statement.Conn]
		switch {
		case strings.HasPrefix(sql, "insert into keyed_rig_writes "):
			if open {
				t.Fatal("the recorder saw a second rig insert on one connection before its COMMIT")
			}
			inCommit[statement.Conn] = true
		case open && strings.EqualFold(sql, "commit"):
			commits++
			delete(inCommit, statement.Conn)
		case open && readsLocks.MatchString(sql):
			reads++
		}
	}
	if len(inCommit) != 0 || commits != wantCommits {
		t.Fatalf("the recorder saw %d timed commits, want %d (unfinished on %d connections)", commits, wantCommits, len(inCommit))
	}
	return reads
}

func markCostMedian(times []time.Duration) time.Duration {
	slices.Sort(times)
	mid := len(times) / 2
	return (times[mid-1] + times[mid]) / 2
}
