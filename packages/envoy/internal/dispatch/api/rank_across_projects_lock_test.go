package api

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
		joinedOwner := r.holdOwners(joined)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.awaitBehind(joinedOwner, "joining run", answer)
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
		for _, s := range trace.of("cancelled wait") {
			if strings.Contains(s.SQL, "pg_advisory_xact_lock($1::bigint)") {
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

func testCrossRankEqualVersusOrdinary(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "same-project move" && strings.Contains(s.SQL, "pg_advisory_xact_lock(hashtext('issue-rank:'")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1 := r.issue("AA", "M", 1), r.issue("QQ", "M", 2)
	q2, q3 := r.issue("QQ", "R", 3), r.issue("QQ", "W", 4)
	moved := r.issue("PP", "z", 5)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	ordinary := r.send(ctx, "same-project move", http.MethodPatch, "/api/v1/issues/"+q3, crossRankPlace(q1, q2))
	testwait.Receive(t, "the same-project move to take Q's rank lock", trace.arrived)
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.rankKeyWaiter("QQ", "equal move", equal)
	trace.Release()
	requireCrossRank(t, "same-project move", ordinary, http.StatusOK)
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	r.between(moved, a, q1, true)
	r.between(q3, q1, q2, false)
}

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
	holder := trace.txBackend("equal move")
	lone := r.send(ctx, "lone move", http.MethodPatch, "/api/v1/issues/"+loneMoved, crossRankPlace("", d))
	testwait.Until(t, "the move before "+d+" to wait for the equal move", func() (uint32, bool) {
		select {
		case early := <-lone:
			t.Fatalf("the move before %s answered %d %s while the equal move held %s, the issue on its neighbour's other side", d, early.Code, early.Body, c)
		default:
		}
		pid := trace.txBackend("lone move")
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
		pid := r.trace.txBackend("combined move")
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
