package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dependencyHeldTreeRow struct {
	name              string
	write             dependencyWriteOf
	exclusive, shared []string
}

func dependencyHeldTreeRows() []dependencyHeldTreeRow {
	create := func(parent, blocker bool) dependencyWriteOf {
		return func(keys dependencyRoles) dependencyWriteRequest {
			body := map[string]any{"title": "New issue", "force": true}
			if parent {
				body["parent"] = keys["old"]
			}
			if blocker {
				body["blocked_by"] = []string{keys["blocker"]}
			}
			return dependencyCreate("v1", "ALPHA", keys["next"], body)
		}
	}
	patch := func(fields func(dependencyRoles) map[string]any) dependencyWriteOf {
		return func(keys dependencyRoles) dependencyWriteRequest {
			return dependencyPatch("v1", keys["child"], fields(keys))
		}
	}
	return []dependencyHeldTreeRow{
		{dependencyBlockedBy.String(), patch(func(k dependencyRoles) map[string]any { return map[string]any{"blocked_by": []string{k["blocker"]}} }), []string{"old"}, []string{"blocker", "distant"}},
		{dependencyReparentKind.String(), patch(func(k dependencyRoles) map[string]any { return map[string]any{"parent": k["new"]} }), []string{"old", "new"}, []string{"distant"}},
		{"unlink", patch(func(dependencyRoles) map[string]any { return map[string]any{"parent": nil} }), []string{"old"}, nil},
		{dependencyPriority.String(), patch(func(dependencyRoles) map[string]any { return map[string]any{"priority": 2} }), []string{"old"}, nil},
		{"clear_priority", patch(func(dependencyRoles) map[string]any { return map[string]any{"priority": nil} }), []string{"old"}, nil},
		{dependencyAcceptance.String(), patch(func(dependencyRoles) map[string]any {
			return map[string]any{"status": "retro", "refuse_open_foreign_children": true}
		}), []string{"old"}, nil},
		{dependencyAdvances.String(), patch(func(k dependencyRoles) map[string]any { return map[string]any{"advances": []string{k["priority"]}} }), []string{"old"}, nil},
		{dependencyRepo.String(), patch(func(dependencyRoles) map[string]any { return map[string]any{"repo": "example/widget"} }), []string{"old"}, nil},
		{dependencyComponents.String(), patch(func(dependencyRoles) map[string]any {
			return map[string]any{"components": map[string]any{"mode": "none", "reason": "Process work"}}
		}), []string{"old"}, nil},
		{dependencyCreateUnderParentWithBlocker.String(), create(true, true), []string{"old"}, []string{"blocker", "distant"}},
		{dependencyCreateUnderParent.String(), create(true, false), nil, []string{"old"}},
		{dependencyCreateWithBlockerOnly.String(), create(false, true), nil, nil},
		{"reparent_and_blocked_by", patch(func(k dependencyRoles) map[string]any {
			return map[string]any{"parent": k["new"], "blocked_by": []string{k["blocker"]}}
		}), []string{"old", "new"}, []string{"blocker", "distant"}},
	}
}

func seedDependencyHeldTrees(t *testing.T, rig *dependencyRaceRig) dependencyRoles {
	t.Helper()
	createTestProject(t, rig.handler, "ALPHA", "BETA")
	keys := dependencyRoles{}
	keys["old"] = seedDependencyIssue(t, rig, "ALPHA", "old parent", "", nil)
	keys["child"] = seedDependencyIssue(t, rig, "ALPHA", "child", keys["old"], new(3))
	for _, role := range []string{"new", "blocker", "distant"} {
		keys[role] = seedDependencyIssue(t, rig, "BETA", role, "", nil)
	}
	for _, role := range []string{"new", "blocker"} {
		answer := dependencyPatch("v1", keys[role], map[string]any{"blocked_by": []string{keys["distant"]}}).send(t, rig)
		if answer.Code != 200 {
			t.Fatalf("seed %s's blocker: %d %s", role, answer.Code, answer.Body)
		}
	}
	keys["next"] = nextDependencyIssueKey(t, rig, "ALPHA")
	keys["priority"] = createTestPriority(t, rig.handler, map[string]any{"title": "Hold the tree"}, "alice").ID
	return keys
}

func TestEachDependencyWriteHoldsTheTreeLocksItsTableRowNames(t *testing.T) {
	t.Parallel()
	for _, row := range dependencyHeldTreeRows() {
		t.Run(row.name, func(t *testing.T) {
			rig := newDependencyRaceRig(t)
			keys := seedDependencyHeldTrees(t, rig)
			write := row.write(keys)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			var running sync.WaitGroup
			defer func() { cancel(); running.Wait() }()
			barrier := armDependencyWrite(t, ctx, rig, write.armedKey)
			call := startDependencyWrite(t, ctx, rig, write, &running)
			wait := awaitDependencyPark(t, ctx, rig, call, barrier, 0)
			if wait.pid == 0 {
				t.Fatalf("write answered before the barrier: %d %s", call.answer.Code, call.answer.Body)
			}
			var got, want []dependencyHeldLock
			var gate bool
			held := map[string]bool{}
			for _, lock := range heldLocksAtPark(t, rig, wait.pid) {
				held[lock.name] = true
				switch {
				case strings.HasPrefix(lock.name, "tree ("):
					got = append(got, lock)
				case lock.name == "dependency gate":
					gate = lock.mode == "ShareLock"
				case strings.HasPrefix(lock.name, "dispatch-issue-dependencies"):
					t.Errorf("tree-only write holds an earlier protocol lock: %v", lock)
				}
			}
			// A create takes its project's owner lock and rank lock after its tree locks, so a
			// create parked holding both has passed the step where tree locks would be taken: no
			// tree lock at the barrier is the create's own answer, not a park before that step.
			if write.method == http.MethodPost {
				for _, name := range []string{"owner (" + store.ProjectOwner("ALPHA").LockKey() + ")", "issue-rank (ALPHA)"} {
					if !held[name] {
						t.Errorf("the create parked without %s, so it may have parked before its tree locks", name)
					}
				}
			}
			for _, role := range row.exclusive {
				want = append(want, dependencyHeldLock{"tree (" + keys[role] + ")", "ExclusiveLock"})
			}
			for _, role := range row.shared {
				want = append(want, dependencyHeldLock{"tree (" + keys[role] + ")", "ShareLock"})
			}
			byName := func(a, b dependencyHeldLock) int { return strings.Compare(a.name, b.name) }
			slices.SortFunc(got, byName)
			slices.SortFunc(want, byName)
			if !gate || !slices.Equal(got, want) {
				t.Errorf("held tree locks %v and shared gate %t; want %v and shared gate", got, gate, want)
			}
			barrier.release(t, ctx)
			testwait.Receive(t, "the dependency write to commit", call.done)
			if !dependencyAnswerOf(t, call.answer).success() {
				t.Fatalf("write after release: %d %s", call.answer.Code, call.answer.Body)
			}
		})
	}
}

type dependencyTrace struct {
	mu          sync.Mutex
	statements  []dependencyRoundStatement
	onStatement func(dependencyRoundStatement)
}

func (trace *dependencyTrace) record(statement dependencyRoundStatement) {
	trace.mu.Lock()
	trace.statements = append(trace.statements, statement)
	hook := trace.onStatement
	trace.mu.Unlock()
	if hook != nil {
		hook(statement)
	}
}

func (trace *dependencyTrace) take() []dependencyRoundStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	out := trace.statements
	trace.statements = nil
	return out
}

func assertDependencyTrace(t *testing.T, trace []dependencyRoundStatement, rounds, rollbacks int) {
	t.Helper()
	held := map[int32]treeLockMode{}
	var lastWait int32
	var waited, tried, missed bool
	var lastRound, rolledBack int
	for _, stmt := range trace {
		lastRound = stmt.round
		switch stmt.kind {
		case treeWait, treeTry:
			if held[stmt.id] != 0 {
				t.Errorf("round %d requests mode %v for id %d already held in mode %v", stmt.round, stmt.mode, stmt.id, held[stmt.id])
			}
			if missed {
				t.Errorf("round %d requests another lock after a failed try: %+v", stmt.round, stmt)
			}
			if stmt.kind == treeWait {
				if tried || (waited && lastWait >= stmt.id) {
					t.Errorf("round %d waits out of lock-id order: previous wait %d, current %d", stmt.round, lastWait, stmt.id)
				}
				lastWait, waited = stmt.id, true
			} else {
				tried = true
				if stmt.mode != treeShared {
					t.Errorf("try must be shared: %+v", stmt)
				}
				missed = !stmt.granted
			}
			if stmt.kind == treeWait || stmt.granted {
				held[stmt.id] = stmt.mode
			}
			if len(held) > 256 {
				t.Fatalf("round %d took %d tree locks, want at most 256", stmt.round, len(held))
			}
		case treeRollback:
			clear(held)
			waited, tried, missed = false, false, false
			rolledBack++
		}
	}
	if lastRound != rounds || rolledBack != rollbacks {
		t.Fatalf("trace ran %d rounds and rolled back %d, want %d and %d: %+v", lastRound, rolledBack, rounds, rollbacks, trace)
	}
}

func requireDependencyStatement(t *testing.T, trace []dependencyRoundStatement, round int, kind dependencyStatementKind, id int32, mode treeLockMode, granted bool) {
	t.Helper()
	for _, stmt := range trace {
		if stmt.round == round && stmt.kind == kind && stmt.id == id && stmt.mode == mode && (kind != treeTry || stmt.granted == granted) {
			return
		}
	}
	t.Errorf("no round %d %v for id %d in mode %v (granted %t): %+v", round, kind, id, mode, granted, trace)
}

func dependencyHash(t *testing.T, rig *dependencyRaceRig, root string) int32 {
	t.Helper()
	var id int32
	if err := rig.database.Pool.QueryRow(t.Context(), `select hashtext($1)`, root).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func dependencyTestExec(t *testing.T, q pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func holdDependencyTree(t *testing.T, rig *dependencyRaceRig, root string) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	holder := beginDependencyTestTx(t, ctx, rig)
	if err := lockTree(ctx, holder, root, treeExclusive); err != nil {
		t.Fatal(err)
	}
	return holder
}

const dependencyTestEdge = `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`

func seedDependencyTrace(t *testing.T, roots int) (*dependencyRaceRig, *dependencyTrace, []string) {
	t.Helper()
	trace := new(dependencyTrace)
	rig := newDependencyRaceRigOn(t, testServerOptions{recordDependencyStatement: trace.record})
	createTestProject(t, rig.handler, "ALPHA")
	keys := make([]string, 0, roots)
	for i := range roots {
		keys = append(keys, seedDependencyIssue(t, rig, "ALPHA", fmt.Sprintf("root %d", i), "", nil))
	}
	trace.take()
	return rig, trace, keys
}

func waitOnDependencyTree(t *testing.T, ctx context.Context, rig *dependencyRaceRig, call *runningDependencyWrite, holder pgx.Tx, id int32) {
	t.Helper()
	wait := awaitDependencyPark(t, ctx, rig, call, dependencyBarrier{}, int32(holder.Conn().PgConn().PID()))
	if wait.pid == 0 {
		t.Fatalf("write answered before waiting on tree lock %d: %d %s", id, call.answer.Code, call.answer.Body)
	}
	if wait.dependencyLockID != (dependencyLockID{int64(advisorystore.DependencyTreeLockNamespace), int64(uint32(id)), 2}) {
		t.Fatalf("write waited on %+v, want tree lock %d", wait, id)
	}
}

func requireDependencyBlockers(t *testing.T, rig *dependencyRaceRig, key string, want ...string) {
	t.Helper()
	var blockers []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(target_key order by target_key), '{}')
		from issue_links where issue_key = $1 and kind = 'blocked_by'
	`, key).Scan(&blockers); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(blockers, want) {
		t.Fatalf("%s is blocked by %v, want %v", key, blockers, want)
	}
}

func TestTheDependencyRoundsAnswerEachEventAsTheStateTableSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		deep, hold, learn bool
	}{
		{"named trees granted", false, false, false},
		{"new tree try granted", true, false, false},
		{"failed try ends locking even though discovery reaches another tree", true, true, true},
		{"round two waits for all known trees and needs no try", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, trace, keys := seedDependencyTrace(t, 4)
			subject, blocker, newTree, further := keys[0], keys[1], keys[2], keys[3]
			if row.deep {
				execDependencySQL(t, rig, dependencyTestEdge, blocker, newTree)
			}
			write := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{blocker}})
			if !row.hold {
				if answer := write.send(t, rig); answer.Code != http.StatusOK {
					t.Fatalf("write: %d %s", answer.Code, answer.Body)
				}
				got := trace.take()
				assertDependencyTrace(t, got, 1, 0)
				requireDependencyStatement(t, got, 1, treeWait, dependencyHash(t, rig, blocker), treeShared, true)
				if row.deep {
					requireDependencyStatement(t, got, 1, treeTry, dependencyHash(t, rig, newTree), treeShared, true)
				} else if slices.ContainsFunc(got, func(s dependencyRoundStatement) bool { return s.kind == treeTry }) {
					t.Fatalf("named trees should need no try: %+v", got)
				}
			} else {
				if row.learn {
					execDependencySQL(t, rig, dependencyTestEdge, newTree, further)
				}
				holder := holdDependencyTree(t, rig, newTree)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				var running sync.WaitGroup
				defer func() { cancel(); running.Wait() }()
				call := startDependencyWrite(t, ctx, rig, write, &running)
				id := dependencyHash(t, rig, newTree)
				waitOnDependencyTree(t, ctx, rig, call, holder, id)
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the write after the second-round wait", call.done)
				if call.answer.Code != http.StatusOK {
					t.Fatalf("write: %d %s", call.answer.Code, call.answer.Body)
				}
				got := trace.take()
				assertDependencyTrace(t, got, 2, 1)
				requireDependencyStatement(t, got, 1, treeTry, id, treeShared, false)
				requireDependencyStatement(t, got, 2, treeWait, id, treeShared, true)
				if row.learn {
					requireDependencyStatement(t, got, 2, treeWait, dependencyHash(t, rig, further), treeShared, true)
				}
				if slices.ContainsFunc(got, func(s dependencyRoundStatement) bool { return s.round == 2 && s.kind == treeTry }) {
					t.Fatalf("round two knew every tree but tried a lock: %+v", got)
				}
			}
			requireDependencyBlockers(t, rig, subject, blocker)
		})
	}
	t.Run("root moves between read and grant", testDependencyRootMove)
	t.Run("moved root needs an exclusive lock on a shared id", testDependencyWeakLock)
	t.Run("walk reaches a held id again", testDependencyRepeatedTree)
	t.Run("third miss", testDependencyThreeMisses)
	t.Run("257th lock id", testDependencyTreeLimit)
	t.Run("colliding roots", testDependencyHashCollision)
	t.Run("blocked_by walk on a parent chain past the cap", func(t *testing.T) {
		rig, trace, keys := seedDependencyTrace(t, 1)
		createTestProject(t, rig.handler, "BETA")
		// The API will not create this chain, so seed it directly.
		execDependencySQL(t, rig, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select 'BETA-' || n, 'BETA', n, 'Legacy ' || n,
			       case when n = 1 then null else 'BETA-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series(1, 41) n order by n
		`)
		subject := keys[0]
		answer := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{"BETA-41"}}).send(t, rig)
		if got := dependencyAnswerOf(t, answer); got != (dependencyAnswer{409, "DEPENDENCY_CYCLE"}) ||
			!strings.Contains(answer.Body.String(), "the dependency graph is deeper than 32 links") {
			t.Fatalf("write: %d %s; want the cycle walk's 32-link refusal", answer.Code, answer.Body)
		}
		got := trace.take()
		assertDependencyTrace(t, got, 1, 0)
		requireDependencyStatement(t, got, 1, treeWait, dependencyHash(t, rig, "BETA-9"), treeShared, true)
		requireDependencyStatement(t, got, 1, treeTry, dependencyHash(t, rig, "BETA-8"), treeShared, true)
		requireDependencyBlockers(t, rig, subject)
	})
}

func testDependencyRootMove(t *testing.T) {
	rig, trace, keys := seedDependencyTrace(t, 3)
	subject, blocker, newRoot := keys[0], keys[1], keys[2]
	holder := holdDependencyTree(t, rig, blocker)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	write := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{blocker}})
	call := startDependencyWrite(t, ctx, rig, write, &running)
	waitOnDependencyTree(t, ctx, rig, call, holder, dependencyHash(t, rig, blocker))
	dependencyTestExec(t, holder, `update issues set parent_key = $1 where key = $2`, newRoot, blocker)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the write to finish after the root moves", call.done)
	if call.answer.Code != http.StatusOK {
		t.Fatalf("write: %d %s", call.answer.Code, call.answer.Body)
	}
	got := trace.take()
	assertDependencyTrace(t, got, 2, 1)
	requireDependencyStatement(t, got, 2, treeWait, dependencyHash(t, rig, newRoot), treeShared, true)
	requireDependencyBlockers(t, rig, subject, blocker)
}

func testDependencyWeakLock(t *testing.T) {
	rig, trace, keys := seedDependencyTrace(t, 2)
	a, b := dependencyHash(t, rig, keys[0]), dependencyHash(t, rig, keys[1])
	if a == b {
		t.Fatal("weak-lock fixture must have two different lock ids")
	}
	if a > b {
		keys[0], keys[1], a = keys[1], keys[0], b
	}
	parent, subject := keys[0], keys[1]
	move := sync.OnceFunc(func() {
		if _, err := rig.database.Pool.Exec(t.Context(), `update issues set parent_key = $1 where key = $2`, parent, subject); err != nil {
			t.Error(err)
		}
	})
	trace.onStatement = func(stmt dependencyRoundStatement) {
		if stmt.round == 1 && stmt.kind == treeWait && stmt.id == a {
			move()
		}
	}
	// This blocker is the subject's new parent, so once the write holds the stronger lock it
	// must refuse the cycle; the move made by the fixture stays but the blocked_by never applies.
	answer := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{parent}}).send(t, rig)
	if got := dependencyAnswerOf(t, answer); got != (dependencyAnswer{409, "DEPENDENCY_CYCLE"}) {
		t.Fatalf("write: %d %s", answer.Code, answer.Body)
	}
	got := trace.take()
	assertDependencyTrace(t, got, 2, 1)
	requireDependencyStatement(t, got, 1, treeWait, a, treeShared, true)
	requireDependencyStatement(t, got, 2, treeWait, a, treeExclusive, true)
	requireDependencyBlockers(t, rig, subject)
}

func testDependencyRepeatedTree(t *testing.T) {
	rig, trace, keys := seedDependencyTrace(t, 3)
	subject, blocker, other := keys[0], keys[1], keys[2]
	execDependencySQL(t, rig, `update issues set parent_key = $1 where key = $2`, blocker, other)
	answer := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{blocker}}).send(t, rig)
	if answer.Code != http.StatusOK {
		t.Fatalf("write: %d %s", answer.Code, answer.Body)
	}
	got := trace.take()
	assertDependencyTrace(t, got, 1, 0)
	if slices.ContainsFunc(got, func(s dependencyRoundStatement) bool { return s.kind == treeTry }) {
		t.Fatalf("walk reached only a held tree but tried a lock: %+v", got)
	}
	requireDependencyBlockers(t, rig, subject, blocker)
}

func TestAContendedWriteAnswers503AndAppliesNothing(t *testing.T) {
	t.Parallel()
	testDependencyThreeMisses(t)
}

func testDependencyThreeMisses(t *testing.T) {
	rig, trace, keys := seedDependencyTrace(t, 6)
	subject, blocker, first, second, third, original := keys[0], keys[1], keys[2], keys[3], keys[4], keys[5]
	for _, edge := range [][2]string{{blocker, first}, {subject, original}} {
		execDependencySQL(t, rig, dependencyTestEdge, edge[0], edge[1])
	}
	titleBefore := readTestIssue(t, rig.handler, subject).Title
	roots := []string{first, second, third}
	holders := []pgx.Tx{holdDependencyTree(t, rig, first), holdDependencyTree(t, rig, second), holdDependencyTree(t, rig, third)}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	write := dependencyPatch("v1", subject, map[string]any{"blocked_by": []string{blocker}, "title": "Must not apply"})
	call := startDependencyWrite(t, ctx, rig, write, &running)
	for i, holder := range holders[:2] {
		waitOnDependencyTree(t, ctx, rig, call, holder, dependencyHash(t, rig, roots[i]))
		dependencyTestExec(t, holder, dependencyTestEdge, roots[i], roots[i+1])
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the third miss to answer while the last tree is still held", call.done)
	if got := dependencyAnswerOf(t, call.answer); got != (dependencyAnswer{503, "DEPENDENCY_CONTENDED"}) || call.answer.Header().Get("Retry-After") != "1" {
		t.Fatalf("write: %d Retry-After %q %s", call.answer.Code, call.answer.Header().Get("Retry-After"), call.answer.Body)
	}
	got := trace.take()
	assertDependencyTrace(t, got, 3, 3)
	for i, root := range roots {
		requireDependencyStatement(t, got, i+1, treeTry, dependencyHash(t, rig, root), treeShared, false)
	}
	requireDependencyBlockers(t, rig, subject, original)
	var title string
	if err := rig.database.Pool.QueryRow(ctx, `select title from issues where key = $1`, subject).Scan(&title); err != nil || title != titleBefore {
		t.Fatalf("refused write left title %q, want %q: %v", title, titleBefore, err)
	}
}

func TestAWriteWhoseWalkReadsMoreThan256TreesIsRefusedAndHoldsAtMost256(t *testing.T) {
	t.Parallel()
	testDependencyTreeLimit(t)
}

func testDependencyTreeLimit(t *testing.T) {
	rig, trace, keys := seedDependencyTrace(t, 1)
	createTestProject(t, rig.handler, "BETA")
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'BETA-' || n, 'BETA', n, 'Root ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, 280) n;
		insert into issue_links (issue_key, kind, target_key)
		select 'BETA-' || n, 'blocked_by', 'BETA-' || (20 + (n-1)*13 + b)
		from generate_series(1, 20) n cross join generate_series(1, 13) b
	`); err != nil {
		t.Fatal(err)
	}
	var distinct int
	if err := rig.database.Pool.QueryRow(ctx, `select count(distinct hashtext(key)) from issues`).Scan(&distinct); err != nil || distinct <= 256 {
		t.Fatalf("fixture has %d distinct tree ids, want more than 256: %v", distinct, err)
	}
	blockers := make([]string, 20)
	for i := range blockers {
		blockers[i] = fmt.Sprintf("BETA-%d", i+1)
	}
	answer := dependencyPatch("v1", keys[0], map[string]any{"blocked_by": blockers}).send(t, rig)
	if got := dependencyAnswerOf(t, answer); got != (dependencyAnswer{409, "DEPENDENCY_CYCLE"}) || !strings.Contains(answer.Body.String(), "the dependency graph reads more than 256 issue trees") {
		t.Fatalf("write: %d %s", answer.Code, answer.Body)
	}
	assertDependencyTrace(t, trace.take(), 1, 1)
	requireDependencyBlockers(t, rig, keys[0])
}

func TestTwoRootsWhoseKeysCollideTakeOneLockOnceInTheStrongestMode(t *testing.T) {
	t.Parallel()
	testDependencyHashCollision(t)
}

func testDependencyHashCollision(t *testing.T) {
	trace := new(dependencyTrace)
	rig := newDependencyRaceRigOn(t, testServerOptions{recordDependencyStatement: trace.record})
	// Find colliding root keys on PostgreSQL:
	// select array_agg(key order by key) from
	// (select 'TREE' || n || '-1' as key from generate_series(10000,210000) n) s
	// group by hashtext(key) having count(*) > 1 order by hashtext(min(key)) limit 1;
	createTestProject(t, rig.handler, "TREE109870", "TREE71935")
	left := seedDependencyIssue(t, rig, "TREE109870", "first root", "", nil)
	right := seedDependencyIssue(t, rig, "TREE71935", "second root", "", nil)
	id := dependencyHash(t, rig, left)
	if rhs := dependencyHash(t, rig, right); id != rhs {
		t.Fatalf("distinct roots %s and %s hash to %d and %d", left, right, id, rhs)
	}
	answer := dependencyPatch("v1", left, map[string]any{"blocked_by": []string{right}}).send(t, rig)
	if answer.Code != http.StatusOK {
		t.Fatalf("write: %d %s", answer.Code, answer.Body)
	}
	got := trace.take()
	assertDependencyTrace(t, got, 1, 0)
	requireDependencyStatement(t, got, 1, treeWait, id, treeExclusive, true)
	var locks int
	for _, stmt := range got {
		if stmt.kind == treeWait || stmt.kind == treeTry {
			locks++
		}
	}
	if locks != 1 {
		t.Fatalf("expected exactly one tree lock statement, got %d: %+v", locks, got)
	}
	requireDependencyBlockers(t, rig, left, right)
}

type dependencyFirstWriteProbe struct {
	mu             sync.Mutex
	armed, wrote   bool
	lockAfterWrite string
}

func (probe *dependencyFirstWriteProbe) see(sql string, args []any) {
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if !probe.armed {
		return
	}
	sql = strings.Join(strings.Fields(sql), " ")
	if probe.wrote && strings.Contains(sql, "advisory_xact_lock") &&
		(strings.Contains(sql, "dispatch-issue-dependencies") || (len(args) > 0 && (args[0] == advisorystore.DependencyTreeLockNamespace || args[0] == advisorystore.DependencyLockGateNamespace))) {
		probe.lockAfterWrite = sql
	}
	for _, prefix := range []string{"update issues ", "update projects set next_number", "insert into issues ", "insert into issue_links ", "delete from issue_links "} {
		if strings.HasPrefix(sql, prefix) {
			probe.wrote = true
		}
	}
}

func (probe *dependencyFirstWriteProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	probe.see(data.SQL, data.Args)
	return ctx
}
func (*dependencyFirstWriteProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (probe *dependencyFirstWriteProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		probe.see(query.SQL, query.Arguments)
	}
	return ctx
}
func (*dependencyFirstWriteProbe) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}
func (*dependencyFirstWriteProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestTheWalksAfterTheRowWriteTakeNoLock(t *testing.T) {
	t.Parallel()
	for _, row := range dependencyHeldTreeRows() {
		t.Run(row.name, func(t *testing.T) {
			probe := new(dependencyFirstWriteProbe)
			trace := new(dependencyTrace)
			rig := newDependencyRaceRigOn(t, testServerOptions{tracer: probe, recordDependencyStatement: func(stmt dependencyRoundStatement) {
				trace.record(stmt)
				probe.mu.Lock()
				defer probe.mu.Unlock()
				if probe.armed && probe.wrote && (stmt.kind == treeWait || stmt.kind == treeTry) {
					probe.lockAfterWrite = fmt.Sprint(stmt)
				}
			}})
			keys := seedDependencyHeldTrees(t, rig)
			trace.take()
			probe.mu.Lock()
			probe.armed = true
			probe.mu.Unlock()
			answer := row.write(keys).send(t, rig)
			if !dependencyAnswerOf(t, answer).success() {
				t.Fatalf("write: %d %s", answer.Code, answer.Body)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if !probe.wrote || probe.lockAfterWrite != "" {
				t.Fatalf("first row write seen = %t; dependency lock after row write = %q", probe.wrote, probe.lockAfterWrite)
			}
			if len(row.exclusive)+len(row.shared) > 0 && len(trace.take()) == 0 {
				t.Fatal("no tree statements recorded for a write that takes tree locks")
			}
		})
	}
}

func TestAProjectionWriteConflictKeepsItsPostgresCause(t *testing.T) {
	t.Parallel()
	pgErr := &pgconn.PgError{Code: "40001", Message: priorityMembersRowLockMessage}
	for _, row := range []struct {
		name string
		err  error
	}{
		{"direct", pgErr},
		{"wrapped", fmt.Errorf("commit issue write: %w", pgErr)},
	} {
		t.Run(row.name, func(t *testing.T) {
			conflict := priorityMembersWriteConflict(row.err)
			var refusal *apiError
			if !errors.As(conflict, &refusal) || refusal.code != apicode.WriteConflict || refusal.retryAfter != 1 {
				t.Fatalf("mapped %v to %v; want WRITE_CONFLICT with Retry-After 1", row.err, conflict)
			}
			if errors.Unwrap(refusal) != row.err || !errors.Is(conflict, row.err) {
				t.Fatalf("mapped error did not keep the original error %v as its cause", row.err)
			}
			var found *pgconn.PgError
			if !errors.As(conflict, &found) || found != pgErr {
				t.Fatalf("mapped error exposes PostgreSQL error %p, want original %p", found, pgErr)
			}
			for _, version := range []apiVersion{apiV1, apiV2} {
				response := httptest.NewRecorder()
				handler := withAPIVersion(version, func(w http.ResponseWriter, r *http.Request) {
					(&server{}).writeHandlerError(w, r, conflict)
				})
				handler(response, httptest.NewRequest(http.MethodPatch, "/api/scratch", nil))
				if got := dependencyAnswerOf(t, response); got != (dependencyAnswer{http.StatusServiceUnavailable, "WRITE_CONFLICT"}) ||
					response.Header().Get("Retry-After") != "1" {
					t.Fatalf("version %d: answered %d Retry-After %q %s", version, response.Code, response.Header().Get("Retry-After"), response.Body)
				}
			}
		})
	}
}

func TestOnlyTheProjectionTargetRowRefusalIsAWriteConflict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{"no error", nil},
		{"another serialization failure", &pgconn.PgError{Code: "40001", Message: "could not serialize access due to concurrent update"}},
		{"another SQLSTATE", &pgconn.PgError{Code: "55P03", Message: priorityMembersRowLockMessage}},
		{"matching text without a PostgreSQL error", errors.New(priorityMembersRowLockMessage)},
		{"an ordinary error", errors.New("commit failed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if conflict := priorityMembersWriteConflict(row.err); conflict != nil {
				t.Fatalf("mapped unrelated error %v to %v", row.err, conflict)
			}
		})
	}
}

// A projection write conflict writes one WARN line through logHandlerError: the answer's code, the
// cause's SQLSTATE, the site of the handler that answered it and the registered route, served
// through the access log's recorder as a route is. The line holds neither the PostgreSQL message
// nor the words of any wrapper, and no ERROR line calls the refusal a server fault. The caller is
// answered 503 WRITE_CONFLICT.
func TestAProjectionWriteConflictLogsItsRouteAndCause(t *testing.T) {
	// Not parallel: captureLogs swaps the default logger.
	logs := captureLogs(t)
	pgErr := &pgconn.PgError{Code: "40001", Message: priorityMembersRowLockMessage}
	conflict := priorityMembersWriteConflict(fmt.Errorf("commit issue write: %w", pgErr))
	const route = "PATCH /api/v2/issues/{key}"
	var site string
	handler := accesslog.HandlerFunc(route, withAPIVersion(apiV2, func(w http.ResponseWriter, r *http.Request) {
		pc, _, _, _ := runtime.Caller(0)
		site = path.Base(runtime.FuncForPC(pc).Name())
		(&server{}).writeHandlerError(w, r, fmt.Errorf("outer-caller-context: %w", conflict))
	}), nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPatch, "/api/v2/issues/ALPHA-1", nil))
	logged := logs.String()
	var warnings []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="dispatch: projection write conflicted with a write in flight"`) {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("logged %d projection-conflict lines, want 1:\n%s", len(warnings), logged)
	}
	for _, want := range []string{
		"level=WARN", "code=WRITE_CONFLICT", "error.sqlstate=40001", `route="` + route + `"`, "site=" + site + ":",
	} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("the conflict's line lacks %q: %s", want, warnings[0])
		}
	}
	for _, unwanted := range []string{priorityMembersRowLockMessage, "commit issue write:", "outer-caller-context", "level=ERROR"} {
		if strings.Contains(logged, unwanted) {
			t.Errorf("the log holds %q:\n%s", unwanted, logged)
		}
	}
	if got := dependencyAnswerOf(t, response); got != (dependencyAnswer{http.StatusServiceUnavailable, "WRITE_CONFLICT"}) {
		t.Fatalf("answered %d %s, want 503 WRITE_CONFLICT", response.Code, response.Body)
	}
}
