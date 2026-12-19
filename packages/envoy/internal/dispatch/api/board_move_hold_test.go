package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runScaleProjects is ten times today's 24 projects, each holding one issue of the run the move
// below rewrites.
const runScaleProjects = 240

// TestAnEqualMoveOfARunOfAnIssueInEachOf240ProjectsCommitsWithin5s: every write of a project's
// ranks runs under that project's rank key and picks a rank no issue of the one order holds, so a
// run of one rank holds at most one issue of each project, and the transaction of a move between
// equal neighbours grows with the projects whose issues share their rank, never with the issues. A
// move between the first two issues of a run of an issue in each of 240 projects rewrites the 239
// from the second on, with an issue.updated on each, and its transaction, from its BEGIN to the
// move's answer, which comes after its COMMIT, runs within 5 s.
func TestAnEqualMoveOfARunOfAnIssueInEachOf240ProjectsCommitsWithin5s(t *testing.T) {
	t.Parallel()
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	run := make([]string, runScaleProjects)
	for i := range run {
		run[i] = r.issue(fmt.Sprintf("R%c%c", 'A'+i/26, 'A'+i%26), "M", 1)
	}
	moved := r.issue("PP", "z", 2)
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	requireCrossRank(t, "a move into the run", r.send(ctx, "run move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(run[0], run[1])), http.StatusOK)
	answered := time.Now()
	var began time.Time
	for _, s := range trace.of("run move") {
		if strings.Contains(s.SQL, "update issues set rank = w.rank") {
			break
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SQL)), "begin") {
			began = s.At
		}
	}
	if began.IsZero() {
		t.Fatal("the move began no transaction before it wrote its run")
	}
	elapsed := answered.Sub(began)
	t.Logf("the move rewrote a run of %d issues of as many projects; its transaction began %v before it answered", runScaleProjects-1, elapsed)
	if elapsed >= 5*time.Second {
		t.Fatalf("the move's transaction began %v before it answered, want within 5 s", elapsed)
	}
	r.between(moved, run[0], run[1], true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
}

// TestABoardMoveWaitsForTheLocksOfItsPlanOutsideItsTransaction holds, in another session for
// storetest.HeldWaitSpan once the move's backend queues behind it, a lock a board move takes for
// the place its plan reads (boardrank.PlanMove): the owner of a run issue that only a move between
// equal neighbours rewrites, and the owner of the issue on a lone named neighbour's other side,
// which its hold takes before its transaction begins (patchHold, holdPlanOfMove), and the rank key
// of a run issue's project, which the move only tries after its owners (boardrank.TryRankKeys) and
// waits for alone once its attempt has rolled back (boardrank.WaitKey). Each move waits on the
// hold's statement with no transaction older than storetest.HeldWaitTransactionBound, and once the
// lock is given back lands in its place.
func TestABoardMoveWaitsForTheLocksOfItsPlanOutsideItsTransaction(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, row := range []struct {
		name string
		// ranks are the ranks of the issues of EQA, EQB and EQC; after and before index the
		// neighbours the move names, -1 for none.
		ranks         []string
		after, before int
		lock          func(move boardMove) storetest.HeldWaitLock
	}{
		{"equal-run-owner", []string{"M", "M", "M"}, 0, 1, func(move boardMove) storetest.HeldWaitLock {
			return storetest.HeldOwner(store.IssueOwner(move.neighbours[2]), store.OwnerHashHoldStatement)
		}},
		{"lone-neighbour-owner", []string{"M", "N", "P"}, 0, -1, func(move boardMove) storetest.HeldWaitLock {
			return storetest.HeldOwner(store.IssueOwner(move.neighbours[1]), store.OwnerHashHoldStatement)
		}},
		{"equal-run-rank-key", []string{"M", "M", "M"}, 0, 1, func(boardMove) storetest.HeldWaitLock {
			return storetest.HeldKey(store.IssueRankKey("EQC")).Writing("issues")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			move := readyBoardMove(t, row.ranks, row.after, row.before)
			lock := row.lock(move)
			_, samples := storetest.HoldPastTries(t, move.write.database, move.write.pid, lock, move.write.call)
			samples.RequireOutside(t, lock.Statement)
			move.write.wrote(t)
		})
	}
}

// TestABoardMoveWhosePlanTurnedOrdinaryWaitsForItsRankKeyOutsideItsTransaction: a move between
// equal neighbours whose hold waits for a run issue's owner, held in another session, while its
// first neighbour's rank changes, so the move lands as an ordinary one. Its hold read an equal plan
// and took no rank key, so its transaction, which plans again, refuses its ordinary plan before any
// lock (boardrank.ErrPlanChanged), and its next hold waits for the moved issue's project's rank key,
// held past the hold's tries, on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound. Once the key is given back the move lands between its
// neighbours and rewrites no other issue.
func TestABoardMoveWhosePlanTurnedOrdinaryWaitsForItsRankKeyOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over a 5.5 s hold.
	move := readyBoardMove(t, []string{"M", "M", "M"}, 0, 1)
	ctx := context.Background()
	ownerHolder, err := move.write.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerHolder.Rollback(ctx)
	if err := store.LockOwners(ctx, ownerHolder, store.IssueOwner(move.neighbours[2])); err != nil {
		t.Fatal(err)
	}
	lock := storetest.HeldKey(store.IssueRankKey("LOCK")).Writing("issues")
	_, samples := storetest.HoldPastTries(t, move.write.database, move.write.pid, lock, func() string {
		answered := make(chan string, 1)
		go func() { answered <- move.write.call() }()
		// This runs on a goroutine of the hold's, where nothing may fail the test: a step that fails
		// answers what failed, and wrote fails the test on the move's answer.
		var readErr error
		if err := testwait.InHelper(t.Name(), "the move to queue behind the run's owner", func() bool {
			queued, err := storetest.QueuedBehind(ctx, ownerHolder, move.write.pid)
			readErr = err
			return err != nil || queued
		}); err != nil {
			return err.Error()
		}
		if readErr != nil {
			return "read whether the move queued behind the run's owner: " + readErr.Error()
		}
		if _, err := move.write.database.Pool.Exec(ctx, `update issues set rank = 'L' where key = $1`, move.neighbours[0]); err != nil {
			return "lower the first neighbour's rank: " + err.Error()
		}
		if err := ownerHolder.Commit(ctx); err != nil {
			return "give the run's owner back: " + err.Error()
		}
		return <-answered
	})
	samples.RequireOutside(t, lock.Statement)
	move.write.wrote(t)
	var kept int
	if err := move.fixture.database.Pool.QueryRow(ctx, `select count(*) from issues where rank = 'M' and key = any($1)`, move.neighbours[1:]).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 2 {
		t.Fatalf("%d of the second and third neighbours kept rank M, want both: an ordinary move rewrites no other issue", kept)
	}
}

// boardMove is a PATCH of the rank of the fixture's issue of the LOCK project among the issues of
// projects EQA, EQB and EQC, neighbours, readied as a row's write on a handler of one connection.
type boardMove struct {
	fixture    itemRowFixture
	write      lockedItemWrite
	neighbours []string
}

// readyBoardMove files an issue of each of EQA, EQB and EQC at ranks, a second apart from
// 2026-01-01, and readies the move of the fixture's issue to directly after the neighbour of index
// after and directly before the one of index before, -1 naming none. Its handler shares its one
// connection with its document service, as readyHeldRankOwner's does. Its wrote holds that the move
// answered 200 and landed there.
func readyBoardMove(t *testing.T, ranks []string, after, before int) boardMove {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Moved on the board", "A spec.\n")
	move := boardMove{fixture: fixture}
	for ordinal, project := range []string{"EQA", "EQB", "EQC"} {
		createTestProject(t, fixture.handler, project)
		key := createOutcomeIssue(t, fixture.handler, project, "A neighbour in "+project)
		seedExec(t, fixture.database, "a neighbour's rank", `update issues set rank = $2, created_at = $3 where key = $1`,
			key, ranks[ordinal], time.Date(2026, 1, 1, 0, 0, ordinal+1, 0, time.UTC))
		move.neighbours = append(move.neighbours, key)
	}
	place := map[string]string{}
	if after >= 0 {
		place["after"] = move.neighbours[after]
	}
	if before >= 0 {
		place["before"] = move.neighbours[before]
	}
	move.write = fixture.routeWriteAndDocs(t, "the issue's place on the board", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey, map[string]any{"rank": place}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("PATCH rank after the hold: %d %s", answer.Code, answer.Body.String())
		}
		order := move.order(t)
		at := slices.Index(order, fixture.issueKey)
		if after >= 0 && (at < 1 || order[at-1] != move.neighbours[after]) {
			t.Fatalf("the one order is %v, want %s directly after %s", order, fixture.issueKey, move.neighbours[after])
		}
		if before >= 0 && (at < 0 || at+1 >= len(order) || order[at+1] != move.neighbours[before]) {
			t.Fatalf("the one order is %v, want %s directly before %s", order, fixture.issueKey, move.neighbours[before])
		}
	})
	return move
}

// order is the moved issue and its neighbours in the one board order.
func (m boardMove) order(t *testing.T) []string {
	t.Helper()
	var order []string
	if err := m.fixture.database.Pool.QueryRow(context.Background(), `select array_agg(key order by rank, created_at, key collate "C")
		from issues where key = any($1)`, append([]string{m.fixture.issueKey}, m.neighbours...)).Scan(&order); err != nil {
		t.Fatal(err)
	}
	return order
}
