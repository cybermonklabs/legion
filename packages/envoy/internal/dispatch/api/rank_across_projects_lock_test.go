package api

// The lock cases of TestRankAcrossProjects (rank_across_projects_test.go): the board rank keys a move
// takes and tries, the owner locks it adds, the order it takes them in, and moves and creates at once.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// (c) While an ordinary move between issues of another project holds its transaction open, it
// holds no board rank key but its own project's.
func testCrossRankOwnLock(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "A", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	before := r.snapshot()
	holder := r.holdOwners(b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := r.send(ctx, "own lock", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	pid := r.awaitBehind(holder, "own lock", answer)
	if held := r.heldRankProjects(pid, "AA", "BB", "PP"); !slices.Equal(held, []string{"PP"}) {
		t.Fatalf("the move holds the board rank keys of %v, want PP's alone", held)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "own lock", answer, http.StatusOK)
	r.between(moved, a, b, true)
	r.events(before, moved)
}

// (h) Two moves at once between equal neighbours, each run holding the other's moved issue,
// both finish; and a move held after it read its run, while a new issue of that rank joins the
// run, reads the run again under its locks and keeps the new issue's place.
func testCrossRankRestarts(t *testing.T) {
	t.Run("two-runs", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a := r.issue("AA", "M", 1)
		x, y := r.issue("PP", "M", 2), r.issue("QQ", "M", 3)
		z := r.issue("RR", "M", 4)
		holder := r.holdOwners(a, x, y, z)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		moveX := r.send(ctx, "equal X", http.MethodPatch, "/api/v1/issues/"+x, crossRankPlace(a, y))
		moveY := r.send(ctx, "equal Y", http.MethodPatch, "/api/v1/issues/"+y, crossRankPlace(a, x))
		r.awaitBehind(holder, "equal X", moveX)
		r.awaitBehind(holder, "equal Y", moveY)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		answers := []*httptest.ResponseRecorder{testwait.Receive(t, "equal X", moveX), testwait.Receive(t, "equal Y", moveY)}
		for _, answer := range answers {
			if answer.Code != http.StatusOK {
				t.Fatalf("a move of the two runs: %d %s", answer.Code, answer.Body)
			}
		}
		keys := crossRankKeys(r.snapshot().cards)
		if slices.Index(keys, a) != 0 || slices.Index(keys, z) != 3 {
			t.Fatalf("the two runs' order: %v; want %s first and %s last", keys, a, z)
		}
	})
	t.Run("new-run-member", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
		c := r.issue("CC", "M", 4)
		moved := r.issue("PP", "z", 5)
		holder := r.holdOwners(c)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "joining run", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		r.awaitBehind(holder, "joining run", answer)
		joined := r.issue("DD", "M", 3)
		before := r.snapshot()
		// The move must take the owner lock of the issue that joined its run before it rewrites
		// that issue: held here, the move waits for it and answers only once it is free.
		joinedOwner := r.holdOwners(joined)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.awaitBehind(joinedOwner, "joining run", answer)
		// A writer that holds joined's owner lock writes its row, as every writer of an issue does.
		// A move that rewrote joined's rank before it took that owner lock holds the row: this
		// write waits for the move while the move waits for the owner lock, and Postgres ends one
		// of the two as a deadlock.
		rowWrite := testwait.Context(t)
		if _, err := joinedOwner.Exec(rowWrite, `update issues set title = title where key = $1`, joined); err != nil {
			t.Fatalf("a write of %s under its owner lock: %v; the move wrote its row without that lock", joined, err)
		}
		if err := joinedOwner.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "joining run", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.between(joined, b, c, true)
	})
}

// (i) A create in project Q holding Q's rank lock, held after it read Q's last rank, while a move
// between equal neighbours of another project would rewrite Q's last issue: the move waits for
// Q's rank key, and once the create commits no two issues of Q share a rank and the new issue is
// last in Q.
func testCrossRankWaitsForCreate(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "Q create" && strings.Contains(s.SQL, "order by rank desc limit 1")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1, moved := r.issue("AA", "M", 1), r.issue("QQ", "M", 2), r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "Q create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New in Q", "force": true})
	testwait.Receive(t, "the create to read Q's last rank", trace.arrived)
	move := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.rankKeyWaiter("QQ", "equal move", move)
	select {
	case response := <-move:
		t.Fatalf("the move finished without waiting for Q's rank key: %d %s", response.Code, response.Body)
	default:
	}
	trace.Release()
	created := createdIssue(t, "Q create", requireCrossRank(t, "Q create", create, http.StatusCreated))
	requireCrossRank(t, "equal move", move, http.StatusOK)
	r.between(moved, a, q1, true)
	var shared int
	var last string
	if err := r.db.Pool.QueryRow(context.Background(), `select count(*) - count(distinct rank),
		(select key from issues where project_key = 'QQ' order by rank desc limit 1) from issues where project_key = 'QQ'`).Scan(&shared, &last); err != nil {
		t.Fatal(err)
	}
	if shared != 0 || last != created.Key {
		t.Fatalf("Q holds %d shared ranks and %s last, want none and %s", shared, last, created.Key)
	}
}

// (k) Two projects whose names give one board rank key: moves at once that lock the keys of
// {P, R} and of {R, T} all finish within the test's bound, and the try statement sorts and
// deduplicates its numeric keys before it calls a try.
func testCrossRankCollidingKeys(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	var pair []string
	if err := r.db.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where hashtext('issue-rank:' || p) = (
			select hashtext('issue-rank:' || ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	// P and T give one rank key; each move's run lies in R, so one move tries the keys of {P, R}
	// and the other those of {R, T}. R's name lies between P's and T's, so an order by name would
	// take P then R in one move and R then T, P's key, in the other: they would cross. In key
	// order, the one key P and T share and R's are taken in one order by both.
	p, tt := pair[0], pair[1]
	if r.rankKey(p) != r.rankKey(tt) {
		t.Fatalf("%s and %s give keys %d and %d", p, tt, r.rankKey(p), r.rankKey(tt))
	}
	var rr string
	if err := r.db.Pool.QueryRow(context.Background(), `select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where p collate "C" > $1::text collate "C" and p collate "C" < $2::text collate "C"
			and hashtext('issue-rank:' || p) <> hashtext('issue-rank:' || $1::text)
		order by p collate "C" limit 1`, p, tt).Scan(&rr); err != nil {
		t.Fatalf("find a project name between %s and %s: %v", p, tt, err)
	}
	if !(p < rr && rr < tt) || r.rankKey(rr) == r.rankKey(p) {
		t.Fatalf("R %s is not between %s and %s by name with a key of its own", rr, p, tt)
	}
	a, r1 := r.issue("AA", "M", 1), r.issue(rr, "M", 2)
	c, r2 := r.issue("BB", "N", 3), r.issue(rr, "N", 4)
	movedP, movedT := r.issue(p, "y", 5), r.issue(tt, "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	holder := r.holdOwners(a, c)
	first := r.send(ctx, "keys P R", http.MethodPatch, "/api/v1/issues/"+movedP, crossRankPlace(a, r1))
	second := r.send(ctx, "keys R T", http.MethodPatch, "/api/v1/issues/"+movedT, crossRankPlace(c, r2))
	r.awaitBehind(holder, "keys P R", first)
	r.awaitBehind(holder, "keys R T", second)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "keys P R", first, http.StatusOK)
	requireCrossRank(t, "keys R T", second, http.StatusOK)
	r.between(movedP, a, r1, true)
	r.between(movedT, c, r2, true)
	var try *crossRankStatement
	for _, s := range trace.of("keys R T") {
		if strings.Contains(s.SQL, "pg_try_advisory_xact_lock") {
			try = &s
		}
	}
	if try == nil {
		t.Fatal("the equal move sent no try statement")
	}
	requireRankTryPlanSortsKeys(t, r.db, *try)
}

// requireRankTryPlanSortsKeys explains the try statement and holds that the window numbering
// the keys sorts them by their numeric key and reads them from a grouping by key, so each key is
// tried once and in key order before any volatile try call runs on it.
func requireRankTryPlanSortsKeys(t *testing.T, database *store.Store, try crossRankStatement) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var raw string
	if err := tx.QueryRow(context.Background(), `explain (verbose, format json) `+try.SQL, try.Args...).Scan(&raw); err != nil {
		t.Fatalf("explain the try statement: %v", err)
	}
	var plans []struct {
		Plan crossRankPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(raw), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the try plan: %v: %s", err, raw)
	}
	var window *crossRankPlanNode
	plans[0].Plan.walk(func(node *crossRankPlanNode) {
		if node.NodeType == "WindowAgg" {
			window = node
		}
	})
	if window == nil {
		t.Fatalf("the try statement numbers no keys in a window: %s", raw)
	}
	sorted, grouped, tries := false, false, false
	window.walk(func(node *crossRankPlanNode) {
		if node.NodeType == "Sort" && len(node.SortKey) > 0 && strings.Contains(node.SortKey[0], "hashtext") {
			sorted = true
		}
		if node.NodeType == "Aggregate" {
			grouped = true
		}
		for _, output := range node.Output {
			tries = tries || strings.Contains(output, "pg_try_advisory_xact_lock")
		}
	})
	if !sorted || !grouped || tries {
		t.Fatalf("the try statement's window sorts by the numeric key %t, groups by it %t, and calls no try below it %t: %s", sorted, grouped, !tries, raw)
	}
}

type crossRankPlanNode struct {
	NodeType string              `json:"Node Type"`
	SortKey  []string            `json:"Sort Key"`
	Output   []string            `json:"Output"`
	Plans    []crossRankPlanNode `json:"Plans"`
}

func (n *crossRankPlanNode) walk(visit func(*crossRankPlanNode)) {
	visit(n)
	for i := range n.Plans {
		n.Plans[i].walk(visit)
	}
}

// (n) With barriers, four failed equal-path rank tries on an unchanged placement: during each
// separate wait the abandoned attempt's owners are free, then the move finishes with one event per
// changed issue and no 409; a cancelled wait returns and leaves its backend holding no lock.
func testCrossRankContention(t *testing.T) {
	t.Run("four-collisions", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		r.issue("TAIL", "zz", 4)
		before := r.snapshot()
		holder := r.holdRankKey("BB")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "four collisions", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		for collision := 1; collision <= 4; collision++ {
			waiter := r.rankKeyWaiter("BB", "four collisions", answer)
			owners, err := r.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = owners.Rollback(context.Background()) })
			if err := store.LockOwners(ctx, owners, store.IssueOwner(a), store.IssueOwner(b), store.IssueOwner(moved)); err != nil {
				t.Fatalf("collision %d: the owners stay held during the rank wait: %v", collision, err)
			}
			_ = owners.Rollback(context.Background())
			var others int
			if err := r.db.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and granted and locktype = 'advisory'`, waiter).Scan(&others); err != nil || others != 0 {
				t.Fatalf("collision %d: the waiting backend holds %d advisory locks (%v)", collision, others, err)
			}
			if collision == 4 {
				break
			}
			next, err := r.db.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = next.Rollback(context.Background()) })
			queued := make(chan error, 1)
			go func() {
				_, err := next.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "BB")
				queued <- err
			}()
			nextPID := next.Conn().PgConn().PID()
			testwait.Eventually(t, "the next blocker to queue behind the held key", func() bool {
				queued, err := storetest.QueuedBehind(context.Background(), holder, nextPID)
				if err != nil {
					t.Fatal(err)
				}
				return queued
			})
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the next blocker to take the key", queued); err != nil {
				t.Fatal(err)
			}
			holder = next
		}
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "four collisions", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
	})
	t.Run("cancel-separate-wait", func(t *testing.T) {
		trace := newCrossRankTrace(nil)
		r := newCrossRankRig(t, trace)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		untouched := r.written()
		r.holdRankKey("BB")
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer := r.send(ctx, "cancelled wait", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		waiter := r.rankKeyWaiter("BB", "cancelled wait", answer)
		var traced uint32
		for _, s := range trace.waitsOf("cancelled wait") {
			if s.SQL == store.IssueRankKey("BB").Session {
				traced = s.PID
			}
		}
		if traced != waiter {
			t.Fatalf("the traced separate wait ran on backend %d, the waiter is %d", traced, waiter)
		}
		cancel()
		testwait.Receive(t, "the cancelled move to return", answer)
		testwait.Eventually(t, "the cancelled wait's backend to hold and wait for no lock", func() bool {
			var locks int
			err := r.db.Pool.QueryRow(context.Background(), `select count(*) from pg_locks where pid = $1 and locktype = 'advisory'`, waiter).Scan(&locks)
			return err == nil && locks == 0
		})
		if now := r.written(); now != untouched {
			t.Fatal("the cancelled move changed issues or events")
		}
	})
}

// An equal move rewriting an issue of project Q and an ordinary move inside Q, at once, with
// the ordinary move holding Q's rank lock while it waits for an owner the equal move holds:
// both finish, with no deadlock, and both placements hold. The ordinary move holds Q's rank lock
// and then its owners before its transaction begins (patchHold); the equal move, held in its
// transaction with the owners its own hold took, tries Q's key once let go, rolls back, which frees
// the owner, and waits for that key alone outside any transaction (boardrank.WaitKey).
func testCrossRankEqualVersusOrdinary(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "equal move" && strings.Contains(s.SQL, "server_process_rank_lock_order")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1 := r.issue("AA", "M", 1), r.issue("QQ", "M", 2)
	q2, q3 := r.issue("QQ", "R", 3), r.issue("QQ", "W", 4)
	moved := r.issue("PP", "z", 5)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	testwait.Receive(t, "the equal move to read its rollout refusal in its transaction, holding its owners", trace.arrived)
	holder := trace.waitBackend("equal move")
	ordinary := r.send(ctx, "same-project move", http.MethodPatch, "/api/v1/issues/"+q3, crossRankPlace(q1, q2))
	pid := testwait.Until(t, "the same-project move to wait for an owner the equal move holds", func() (uint32, bool) {
		select {
		case early := <-ordinary:
			t.Fatalf("the same-project move answered %d %s while the equal move held %s", early.Code, early.Body, q1)
		default:
		}
		pid := trace.waitBackend("same-project move")
		var blocked bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holder, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
	if held := r.heldRankProjects(pid, "AA", "QQ", "PP"); !slices.Equal(held, []string{"QQ"}) {
		t.Fatalf("the same-project move holds the board rank keys of %v while it waits for %s, want QQ's alone", held, q1)
	}
	trace.Release()
	requireCrossRank(t, "same-project move", ordinary, http.StatusOK)
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	waited := false
	for _, s := range trace.waitsOf("equal move") {
		waited = waited || s.SQL == store.IssueRankKey("QQ").Session
	}
	if !waited {
		t.Fatal("the equal move never waited for Q's rank key alone, though the same-project move held it until the equal move gave its owners back")
	}
	r.between(moved, a, q1, true)
	r.between(q3, q1, q2, false)
}

// A move that names one neighbour lands next to the issue on that neighbour's other side, which
// it did not name. An equal move held after it wrote its run, which ends with that issue, holds
// the issue's owner lock: the one-neighbour move waits for it, plans again once the equal move
// commits, and lands directly before its neighbour. A move that did not lock that issue would read
// its old rank, answer while the equal move is held, and tie with the run's new ranks in front of
// the rest of the run.
func testCrossRankLoneNeighbourVersusEqualRun(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "equal move" && strings.Contains(s.SQL, "as w(key, rank)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	c, d := r.issue("CC", "M", 3), r.issue("DD", "N", 5)
	equalMoved, loneMoved := r.issue("PP", "z", 6), r.issue("RR", "y", 7)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+equalMoved, crossRankPlace(a, b))
	testwait.Receive(t, "the equal move to write its run", trace.arrived)
	holder := trace.waitBackend("equal move")
	lone := r.send(ctx, "lone move", http.MethodPatch, "/api/v1/issues/"+loneMoved, crossRankPlace("", d))
	testwait.Until(t, "the move before "+d+" to wait for the equal move", func() (uint32, bool) {
		select {
		case early := <-lone:
			t.Fatalf("the move before %s answered %d %s while the equal move held %s, the issue on its neighbour's other side", d, early.Code, early.Body, c)
		default:
		}
		pid := trace.waitBackend("lone move")
		var blocked bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holder, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
	trace.Release()
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	requireCrossRank(t, "lone move", lone, http.StatusOK)
	r.between(equalMoved, a, b, true)
	r.between(loneMoved, c, d, true)
}

// An equal move that also changes the issue's parent or priority takes its project's dependency
// lock first, as every dependency write does, before any owner lock. A create in the moved issue's
// project under the moved issue, held right after it took that project's dependency lock, then
// needs its parent's owner lock, the moved issue's: a move that held that owner lock while it waited
// for the dependency lock would close a cycle, which Postgres ends as a deadlock (SQLSTATE 40P01).
// Here the move waits for the dependency lock holding nothing, both writes finish, and both hold.
func testCrossRankEqualVersusDependencyWrite(t *testing.T, field string) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "create under a parent" && strings.Contains(s.SQL, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	moved := r.issue("PP", "z", 4)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "create under a parent", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PP", "title": "Child of the moved issue", "parent": moved, "force": true})
	testwait.Receive(t, "the create to take PP's dependency lock", trace.arrived)
	body := crossRankPlace(a, b)
	if field == "parent" {
		body["parent"] = a
	} else {
		body["priority"] = 2
	}
	move := r.send(ctx, "combined move", http.MethodPatch, "/api/v1/issues/"+moved, body)
	testwait.Eventually(t, "the combined move to wait for PP's dependency lock", func() bool {
		select {
		case early := <-move:
			t.Fatalf("the combined move answered %d %s before it waited for PP's dependency lock", early.Code, early.Body)
		default:
		}
		pid := r.trace.waitBackend("combined move")
		var waiting bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $1
			and locktype = 'advisory' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('dispatch-issue-dependencies')::oid and objid = hashtext('PP')::oid)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return pid != 0 && waiting
	})
	trace.Release()
	child := createdIssue(t, "create under a parent", requireCrossRank(t, "create under a parent", create, http.StatusCreated))
	response := requireCrossRank(t, "combined move", move, http.StatusOK)
	r.between(moved, a, b, true)
	if child.Parent == nil || *child.Parent != moved {
		t.Fatalf("the create's parent: %v, want %s", child.Parent, moved)
	}
	issue := decodeBody[model.Issue](t, response)
	if field == "parent" && (issue.Parent == nil || *issue.Parent != a) {
		t.Fatalf("the combined move's parent: %v, want %s", issue.Parent, a)
	}
	if field == "priority" && (issue.Priority == nil || *issue.Priority != 2) {
		t.Fatalf("the combined move's priority: %v, want 2", issue.Priority)
	}
}

// The lock census of a move between equal neighbours that also changes the issue's priority: it
// takes the dependency lock of its project, then every owner lock in one statement, then tries the
// board rank keys, then writes the run's ranks and the issue's, and commits; the priority_members
// lock that a rank update takes comes from the deferred trigger issues_priority_members_rank, so
// at the commit, after every other lock (migration 20261206095643).
func testCrossRankEqualMoveLockOrder(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	moved := r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	body := crossRankPlace(a, b)
	body["priority"] = 2
	requireCrossRank(t, "census move", r.send(ctx, "census move", http.MethodPatch, "/api/v1/issues/"+moved, body), http.StatusOK)
	first := func(matches func(string) bool) int {
		for at, statement := range trace.of("census move") {
			if matches(statement.SQL) {
				return at
			}
		}
		return -1
	}
	steps := []struct {
		name    string
		matches func(string) bool
	}{
		{"the dependency lock", func(sql string) bool {
			return strings.Contains(sql, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
		}},
		{"the owner locks", func(sql string) bool { return sql == store.OwnerLockStatement }},
		{"the board rank key tries", func(sql string) bool { return strings.Contains(sql, "pg_try_advisory_xact_lock") }},
		{"the run's rank write", func(sql string) bool { return strings.Contains(sql, "update issues set rank = w.rank") }},
		{"the commit", func(sql string) bool { return strings.EqualFold(strings.TrimSpace(sql), "commit") }},
	}
	previous := -1
	for _, step := range steps {
		at := first(step.matches)
		if at < 0 || at <= previous {
			var sent []string
			for _, statement := range trace.of("census move") {
				sent = append(sent, strings.Join(strings.Fields(statement.SQL), " "))
			}
			t.Fatalf("%s is statement %d, want after statement %d; the move sent:\n%s", step.name, at, previous, strings.Join(sent, "\n"))
		}
		previous = at
	}
	var deferred bool
	if err := r.db.Pool.QueryRow(context.Background(), `select tgdeferrable and tginitdeferred from pg_trigger
		where tgname = 'issues_priority_members_rank' and tgrelid = 'issues'::regclass`).Scan(&deferred); err != nil || !deferred {
		t.Fatalf("issues_priority_members_rank is deferred %t (%v), want it deferred to the commit", deferred, err)
	}
}
