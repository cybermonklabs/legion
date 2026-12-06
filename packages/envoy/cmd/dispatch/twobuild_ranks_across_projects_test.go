//go:build twobuild

// Moves between equal neighbours of two projects, beside the rank-first release
// (rankFirstRelease, legion-envoy-v35.129.0) and beside this build alone. The rank-first release
// takes its project's rank lock before the issues' owner locks; this build takes the owner locks
// first. An equal move of this build rewrites a run of issues that can stand in other projects,
// so it only tries their rank locks: a failed try rolls the whole attempt back, owner locks
// included, waits for the contended key alone in a transaction of its own, and starts again
// (rankorder.LockPlacement, rankorder.WaitRankLock). Before any lock, it is refused 409
// RANK_CONTENDED while a process at rank_lock_order 0 is live (processes.EarlierRankLockOrder).
//
// Each row stages the wait cycle the two lock orders could close with lock-wait barriers read
// from pg_locks, never with sleeps, and requires the exact answer that schedule leads to, and no
// deadlock (SQLSTATE 40P01) in either build's log:
//
//   - the rank-first release live beside this build: its move holds Q's rank lock and waits for an
//     owner lock the test holds, and this build's equal move is refused before any lock;
//   - no earlier build live: two equal moves of this build, whose runs cross P and Q in opposite
//     directions, both finish;
//   - the rank-first release started while this build's equal move holds x and waits for a: once
//     a is free, the move's failed rank try gives x up, the release's move finishes, and the
//     move's retry is refused, since the release's row is live;
//   - the same schedule beside a release that serves while its row has lapsed, which the test
//     keeps so by holding the registry key: the move's retry finishes without that key.
//
// The board (seedRankAcrossBoard) holds owner keys y < x < a in public.owner_lock's ascending
// hashtext order, so each build takes the owner locks of the schedule in the order it needs.

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// ───── the board ────────────────────────────────────────────────────────────

// rankAcrossBoard is a rank-first row's board in the one order: y of project Q lowest, then a of
// P and x of Q at one rank, a first, then moved, of S, highest. This build's equal move puts moved
// between a and x, so its run is x and it locks the owners moved, a and x and the rank keys of S
// and Q; the rank-first release's move puts y after x, so it locks Q's rank key, then the owners y
// and x.
type rankAcrossBoard struct {
	p, q, s        string
	y, a, x, moved string
}

func (b rankAcrossBoard) keys() []string { return []string{b.y, b.a, b.x, b.moved} }

// moveBetween is this build's equal move: moved between a and x, which share a rank.
func (b rankAcrossBoard) moveBetween(current *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + b.moved, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, b.a, b.x)}
}

// moveAfter is the rank-first release's move of y after x, both of Q.
func (b rankAcrossBoard) moveAfter(older *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{older, http.MethodPatch, "/api/v1/issues/" + b.y, fmt.Sprintf(`{"rank":{"after":%q}}`, b.x)}
}

// rankAcrossOwnerOrder draws project keys P and Q until the owner keys of Q's first two issues
// both hash below the owner key of P's first, and answers them: y the lower of Q's two, x the
// higher, and a P's first. An issue's key is its project's and its number, so the order is chosen
// before any issue exists; one draw in three holds it.
func rankAcrossOwnerOrder(t *testing.T, ctx context.Context, database *store.Store) (p, q, y, x, a string) {
	t.Helper()
	for range 200 {
		p, q = uniqueProjectKey(t, "RFP"), uniqueProjectKey(t, "RFQ")
		first, second := q+"-1", q+"-2"
		a = p + "-1"
		var hashFirst, hashSecond, hashA int32
		if err := database.Pool.QueryRow(ctx, `select hashtext($1), hashtext($2), hashtext($3)`,
			store.IssueOwner(first).LockKey(), store.IssueOwner(second).LockKey(), store.IssueOwner(a).LockKey()).
			Scan(&hashFirst, &hashSecond, &hashA); err != nil {
			t.Fatalf("hash the owner keys of %s, %s and %s: %v", first, second, a, err)
		}
		switch {
		case hashFirst < hashSecond && hashSecond < hashA:
			return p, q, first, second, a
		case hashSecond < hashFirst && hashFirst < hashA:
			return p, q, second, first, a
		}
	}
	t.Fatal("no draw of 200 pairs of project keys put the owner keys of Q's two issues below P's first issue's")
	return "", "", "", "", ""
}

// seedRankAcrossBoard creates the board's projects and issues through process, then sets their
// ranks and creation times (setRankAcrossCards): y "K", a and x "U", a created first, and moved
// "k".
func seedRankAcrossBoard(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess) rankAcrossBoard {
	t.Helper()
	b := rankAcrossBoard{s: uniqueProjectKey(t, "RFS")}
	b.p, b.q, b.y, b.x, b.a = rankAcrossOwnerOrder(t, ctx, database)
	b.moved = b.s + "-1"
	for _, project := range []string{b.p, b.q, b.s} {
		process.createProject(t, project, "Rank across projects")
	}
	created := make([]string, 0, 4)
	for i, project := range []string{b.p, b.q, b.q, b.s} {
		key, _ := process.createIssueIn(t, project, fmt.Sprintf("Board card %d", i+1), "A spec.\n")
		created = append(created, key)
	}
	if want := []string{b.a, b.q + "-1", b.q + "-2", b.moved}; !slices.Equal(created, want) {
		t.Fatalf("seeded issues %v, want %v", created, want)
	}
	setRankAcrossCards(t, ctx, database, [][2]string{{b.y, "K"}, {b.a, "U"}, {b.x, "U"}, {b.moved, "k"}})
	if order := rankAcrossOrder(t, ctx, database, b.keys()...); !slices.Equal(order, b.keys()) {
		t.Fatalf("the seeded board's one order is %v, want %v", order, b.keys())
	}
	return b
}

// setRankAcrossCards sets each card's rank, its key first and its rank second, and creation
// times one second apart in the cards' order, which order the cards of one rank. No route writes
// a chosen rank, so the test writes them.
func setRankAcrossCards(t *testing.T, ctx context.Context, database *store.Store, cards [][2]string) {
	t.Helper()
	keys, ranks, created := make([]string, len(cards)), make([]string, len(cards)), make([]time.Time, len(cards))
	for i, card := range cards {
		keys[i], ranks[i] = card[0], card[1]
		created[i] = time.Date(2026, 1, 1, 0, 0, i+1, 0, time.UTC)
	}
	tag, err := database.Pool.Exec(ctx, `update issues set rank = seed.rank, created_at = seed.created_at
		from unnest($1::text[], $2::text[], $3::timestamptz[]) as seed (key, rank, created_at)
		where issues.key = seed.key`, keys, ranks, created)
	if err != nil || tag.RowsAffected() != int64(len(cards)) {
		t.Fatalf("set the board's ranks: %v (%d of %d rows)", err, tag.RowsAffected(), len(cards))
	}
}

// rankAcrossOrder is keys in the one order: rank as bytes, then creation time, then key.
func rankAcrossOrder(t *testing.T, ctx context.Context, database *store.Store, keys ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key from issues where key = any($1) order by rank, created_at, key`, keys)
	if err != nil {
		t.Fatalf("read the board's one order: %v", err)
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the board's one order: %v", err)
	}
	return order
}

// rankAcrossRow is what a move writes on an issue's row: its rank, and updated_at, which every
// event appended on the issue moves.
type rankAcrossRow struct {
	Key, Rank string
	Updated   time.Time
}

// rankAcrossRows reads the rows of keys, by key.
func rankAcrossRows(t *testing.T, ctx context.Context, database *store.Store, keys ...string) map[string]rankAcrossRow {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key, rank, updated_at from issues where key = any($1)`, keys)
	if err != nil {
		t.Fatalf("read the board's rows: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rankAcrossRow])
	if err != nil {
		t.Fatalf("read the board's rows: %v", err)
	}
	byKey := make(map[string]rankAcrossRow, len(read))
	for _, row := range read {
		byKey[row.Key] = row
	}
	if len(byKey) != len(keys) {
		t.Fatalf("read the rows %v of the issues %v", read, keys)
	}
	return byKey
}

// requireRankAcrossUnchanged holds the row of each of keys to its row in before: nothing a move
// refused or rolled back is stored.
func requireRankAcrossUnchanged(t *testing.T, ctx context.Context, database *store.Store, before map[string]rankAcrossRow, keys ...string) {
	t.Helper()
	after := rankAcrossRows(t, ctx, database, keys...)
	for _, key := range keys {
		if after[key].Rank != before[key].Rank || !after[key].Updated.Equal(before[key].Updated) {
			t.Errorf("%s changed from %+v to %+v; want its row as it was", key, before[key], after[key])
		}
	}
}

// rankAcrossCursor is the newest event's id, after which a row reads the events its moves append.
func rankAcrossCursor(t *testing.T, ctx context.Context, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&cursor); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return cursor
}

// rankAcrossEvent is an event appended on an issue of a board: its type, the rank its payload
// carries and the issue its payload names as its cause.
type rankAcrossEvent struct {
	Issue, Type, Rank, Cause string
}

// requireRankAcrossEvents holds the events appended on keys after since to one issue.updated on
// each issue of causes, which are the issues whose rank a move changed, carrying the rank the
// issue holds now and causes' value as its cause: "" for a moved issue, the moved issue for an
// issue of its run. Any other event fails the test, such as one of an attempt that a move rolled
// back or of a move that was refused.
func requireRankAcrossEvents(t *testing.T, ctx context.Context, database *store.Store, since int64, keys []string, causes map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select issue_key, type, coalesce(payload->>'rank', ''), coalesce(payload->'cause'->>'issue', '')
		from events where id > $1 and issue_key = any($2) order by id`, since, keys)
	if err != nil {
		t.Fatalf("read the board's events: %v", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rankAcrossEvent])
	if err != nil {
		t.Fatalf("read the board's events: %v", err)
	}
	now := rankAcrossRows(t, ctx, database, keys...)
	counts := map[string]int{}
	for _, event := range events {
		counts[event.Issue]++
		cause, changed := causes[event.Issue]
		if !changed || event.Type != "issue.updated" || event.Rank != now[event.Issue].Rank || event.Cause != cause {
			t.Errorf("event %+v appended by the moves; want one issue.updated on each issue whose rank changed (%v), carrying the issue's rank %q and the cause %q",
				event, causes, now[event.Issue].Rank, cause)
		}
	}
	for issue := range causes {
		if counts[issue] != 1 {
			t.Errorf("%s has %d events appended by the moves, want one issue.updated: %+v", issue, counts[issue], events)
		}
	}
}

// ───── the answers ──────────────────────────────────────────────────────────

// requireRankAcrossAnswer holds answer to exactly status, and to the error code code where code
// is not "".
func requireRankAcrossAnswer(t *testing.T, answer httpAnswer, status int, code, what string) {
	t.Helper()
	if answer.status != status || (code != "" && answer.code() != code) {
		t.Errorf("%s answered %s; want exactly %d %s", what, answer, status, code)
	}
}

// requireRankAcrossNoDeadlock fails the test for each process whose log names SQLSTATE 40P01, a
// deadlock Postgres broke by ending one of its transactions.
func requireRankAcrossNoDeadlock(t *testing.T, builds *twoBuilds, served ...*dispatchProcess) {
	t.Helper()
	for _, p := range served {
		if output := p.Output.String(); strings.Contains(output, "40P01") {
			t.Errorf("the %s logged a deadlock:\n%s", builds.buildName(p), output)
		}
	}
}

// ───── the registry ─────────────────────────────────────────────────────────

// rankFirstLive reports whether the registry holds a live row of the rank-first release, at
// rank_lock_order 0, the column's default, which a release before the column writes: the row
// processes.EarlierRankLockOrder refuses an equal move for.
func rankFirstLive(t *testing.T, ctx context.Context, database *store.Store) bool {
	t.Helper()
	var live bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from server_processes
		where commit = $1 and rank_lock_order = 0 and heartbeat_at > now() - make_interval(secs => $2))`,
		rankFirstRelease, processes.LiveWindow.Seconds()).Scan(&live); err != nil {
		t.Fatalf("read the rank-first release's registration: %v", err)
	}
	return live
}

// requireNoEarlierRankLockOrder fails the test while a live process at rank_lock_order 0 would
// refuse an equal move before its locks.
func requireNoEarlierRankLockOrder(t *testing.T, ctx context.Context, database *store.Store, why string) {
	t.Helper()
	if earlier, err := processes.EarlierRankLockOrder(ctx, database.Pool); err != nil || earlier {
		t.Fatalf("a live process at rank_lock_order 0 %s: %t (%v); want none", why, earlier, err)
	}
}

// ───── the lock waits ───────────────────────────────────────────────────────

// rankAcrossWaiter waits for a backend of application to queue on an advisory lock while waits
// answers true of it, and answers its pid. A write whose answer comes first fails the test: it
// never waited where the schedule needs it to.
func rankAcrossWaiter(t *testing.T, ctx context.Context, database *store.Store, application, what string, answer <-chan httpAnswer, waits func(pid uint32) bool) uint32 {
	t.Helper()
	var waiter uint32
	testwait.Eventually(t, what, func() bool {
		select {
		case early := <-answer:
			t.Fatalf("%s: the write answered before it waited there: %s", what, early)
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("advisory"), application)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			if waits(pid) {
				waiter = pid
				return true
			}
		}
		return false
	})
	return waiter
}

// rankAcrossSeparateWait waits for this build's equal move to wait for project's rank lock in
// the transaction of its own that a failed rank try leads to (rankorder.WaitRankLock), and
// requires that backend to hold no advisory lock: the attempt, its owner locks and the rank locks
// its try took, has rolled back first.
func rankAcrossSeparateWait(t *testing.T, ctx context.Context, database *store.Store, project string, answer <-chan httpAnswer) uint32 {
	t.Helper()
	pid := rankAcrossWaiter(t, ctx, database, currentApplication, "this build's equal move to wait for "+project+"'s rank lock alone", answer, func(pid uint32) bool {
		return rankLaneHasBoardLock(t, ctx, database, pid, project, false)
	})
	var held []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(format('%s/%s/%s', classid, objid, objsubid)), '{}')
		from pg_locks where pid = $1 and locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())`, pid).Scan(&held); err != nil {
		t.Fatalf("read the advisory locks of this build's waiting move: %v", err)
	}
	if len(held) > 0 {
		t.Fatalf("this build's equal move waits for %s's rank lock holding the advisory locks %v (classid/objid/objsubid); want none: a failed rank try rolls the attempt back before it waits",
			project, held)
	}
	return pid
}

// rankAcrossHoldsRegistryKey reports whether the backend pid holds the database's process
// registry key (advisorystore.ProcessRegistryKey).
func rankAcrossHoldsRegistryKey(t *testing.T, ctx context.Context, database *store.Store, pid uint32) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
		where pid = $1 and granted and locktype = 'advisory' and objsubid = 1
			and ((classid::bigint << 32) | objid::bigint) = $2
			and database = (select oid from pg_database where datname = current_database()))`,
		pid, advisorystore.ProcessRegistryKey).Scan(&held); err != nil {
		t.Fatalf("read the registry key's holder: %v", err)
	}
	return held
}

// rankFirstInversion runs the schedule both late rows share, from this build's equal move on.
// The test holds a's owner lock; the move takes x's and waits for a's. Then startOlder answers the
// rank-first release's process (the late-registration row starts it there), whose move of y takes
// Q's rank lock and y's owner lock and waits for x's. The test takes y's row and lets a go. The
// move's rank try then fails on Q's rank lock, and it must give x up and wait for Q's rank lock
// alone, holding nothing, so the release's move takes x and queues on y's row, and the owners of a
// and moved are free; then the test lets y's row go. It answers the release's answer, which it
// requires first, and this build's. waited, where not nil, reads each of the move's two waits.
func rankFirstInversion(t *testing.T, ctx context.Context, builds *twoBuilds, b rankAcrossBoard, startOlder func() *dispatchProcess, waited func(pid uint32, what string)) (older, current httpAnswer) {
	t.Helper()
	database := builds.database
	ownerHolder := rankLaneHolder(t, ctx, database)
	if err := store.LockOwner(ctx, ownerHolder, store.IssueOwner(b.a)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", b.a, err)
	}
	currentAnswered := b.moveBetween(builds.current()).send()
	movePID := rankAcrossWaiter(t, ctx, database, currentApplication, "this build's equal move to hold "+b.x+"'s owner lock and wait for "+b.a+"'s", currentAnswered, func(pid uint32) bool {
		return rankLaneHasOwner(t, ctx, database, pid, store.IssueOwner(b.a), false) &&
			rankLaneHasOwner(t, ctx, database, pid, store.IssueOwner(b.x), true)
	})
	if waited != nil {
		waited(movePID, "waiting for "+b.a+"'s owner lock")
	}

	olderAnswered := b.moveAfter(startOlder()).send()
	olderPID := rankAcrossWaiter(t, ctx, database, previousApplication, "the rank-first release's move of "+b.y+" to wait for "+b.x+"'s owner lock", olderAnswered, func(pid uint32) bool {
		return rankLaneHasOwner(t, ctx, database, pid, store.IssueOwner(b.x), false)
	})
	if !rankLaneHasBoardLock(t, ctx, database, olderPID, b.q, true) || !rankLaneHasOwner(t, ctx, database, olderPID, store.IssueOwner(b.y), true) {
		t.Fatalf("the rank-first release's move waits for %s's owner lock without holding %s's rank lock and %s's owner lock: it is no release that takes the rank lock first",
			b.x, b.q, b.y)
	}

	// The test takes y's row: the release's move, once it has x's owner lock, queues there before
	// it writes, so the test reads the schedule's middle before either move answers. The bound
	// fails the row, rather than hanging it, should anything hold y's row already.
	rowHolder := rankLaneHolder(t, ctx, database)
	if _, err := rowHolder.Exec(ctx, fmt.Sprintf("set local lock_timeout = %d", answerBound.Milliseconds())); err != nil {
		t.Fatalf("bound the wait for %s's row: %v", b.y, err)
	}
	if _, err := rowHolder.Exec(ctx, `select 1 from issues where key = $1 for update`, b.y); err != nil {
		t.Fatalf("hold %s's row: %v", b.y, err)
	}
	releaseRankLaneHolder(t, ctx, ownerHolder)

	waitPID := rankAcrossSeparateWait(t, ctx, database, b.q, currentAnswered)
	if waited != nil {
		waited(waitPID, "waiting for "+b.q+"'s rank lock")
	}
	rowPID := rowHolder.Conn().PgConn().PID()
	testwait.Eventually(t, "the rank-first release's move, given "+b.x+"'s owner lock, to queue on "+b.y+"'s row", func() bool {
		select {
		case early := <-olderAnswered:
			t.Fatalf("the rank-first release's move answered while the test held %s's row: %s", b.y, early)
		default:
		}
		blockers, err := storetest.BackendLockBlockers(ctx, database.Pool, []uint32{olderPID})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(blockers[olderPID], rowPID)
	})
	if !rankLaneHasOwner(t, ctx, database, olderPID, store.IssueOwner(b.x), true) {
		t.Fatalf("the rank-first release's move queues on %s's row without %s's owner lock", b.y, b.x)
	}
	if taken, err := store.TryLockOwners(ctx, database.Pool, store.IssueOwner(b.a), store.IssueOwner(b.moved)); err != nil || len(taken) != 2 {
		t.Fatalf("while this build's equal move waits for %s's rank lock, a try of the owner locks of %s and %s took %v (%v); want both: the move gave them up",
			b.q, b.a, b.moved, taken, err)
	}
	select {
	case early := <-currentAnswered:
		t.Fatalf("this build's equal move answered before the rank-first release's move finished: %s", early)
	default:
	}

	releaseRankLaneHolder(t, ctx, rowHolder)
	older = answerWithin(t, olderAnswered, answerBound, "the rank-first release's move of "+b.y)
	current = answerWithin(t, currentAnswered, answerBound, "this build's equal move of "+b.moved)
	return older, current
}

// ───── the rows ─────────────────────────────────────────────────────────────

// The rank-first release serving beside this build, its move first: holding Q's rank lock, its
// move of y waits for y's owner lock, which the test holds. This build's equal move, whose run is
// x of Q, is refused before any lock, as the release's row is live: had it taken x's owner lock
// and waited for Q's rank lock, the release's move, once given y, would wait for x, a deadlock.
func TestTheRankFirstReleaseLiveBesideThisBuildFinishesItsMoveAndThisBuildsEqualMoveIsRefused(t *testing.T) {
	// Not parallel: it holds each write's answer to answerBound, a wall-clock bound the load of
	// parallel tests could make it miss.
	builds := newTwoBuildsOf(t, openRankFirstBuild(t))
	older := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	testwait.Eventually(t, "the rank-first release's process to register live at rank_lock_order 0", func() bool {
		return rankFirstLive(t, ctx, database)
	})
	b := seedRankAcrossBoard(t, ctx, database, current)
	before, since := rankAcrossRows(t, ctx, database, b.keys()...), rankAcrossCursor(t, ctx, database)

	holder := rankLaneHolder(t, ctx, database)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(b.y)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", b.y, err)
	}
	olderAnswered := b.moveAfter(older).send()
	olderPID, _ := queuedBackend(t, database, holder, previousApplication, ownerLockStatement, rankLaneWaitBound)
	if !rankLaneHasOwner(t, ctx, database, olderPID, store.IssueOwner(b.y), false) || !rankLaneHasBoardLock(t, ctx, database, olderPID, b.q, true) {
		t.Fatalf("the rank-first release's move of %s does not hold %s's rank lock while it waits for %s's owner lock: it is no release that takes the rank lock first",
			b.y, b.q, b.y)
	}

	refused := answerWithin(t, b.moveBetween(current).send(), answerBound, "this build's equal move beside the live rank-first release")
	select {
	case early := <-olderAnswered:
		t.Fatalf("the rank-first release's move answered while the test held %s's owner lock: %s", b.y, early)
	default:
	}
	requireRankAcrossAnswer(t, refused, http.StatusConflict, "RANK_CONTENDED", "this build's equal move beside the live rank-first release")
	requireRankAcrossUnchanged(t, ctx, database, before, b.keys()...)

	releaseRankLaneHolder(t, ctx, holder)
	moved := answerWithin(t, olderAnswered, answerBound, "the rank-first release's move of "+b.y)
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y)
	if order := rankAcrossOrder(t, ctx, database, b.keys()...); !slices.Equal(order, []string{b.a, b.x, b.y, b.moved}) {
		t.Errorf("the one order after the rank-first release's move of %s after %s is %v; want %v", b.y, b.x, order, []string{b.a, b.x, b.y, b.moved})
	}
	requireRankAcrossUnchanged(t, ctx, database, before, b.a, b.x, b.moved)
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: ""})
	requireRankAcrossNoDeadlock(t, builds, older, current)
}

// Two equal moves of this build at once, with no earlier build live: m1 of P between p1 and q1,
// whose run is q1 of Q, and m2 of Q between q2 and p2, whose run is p2 of P. Each takes its owner
// locks, then tries the rank locks of P and Q in one order of keys, so neither waits for a rank
// lock while it holds an owner lock, and both finish.
func TestTwoEqualMovesOfThisBuildWhoseRunsCrossTwoProjectsBothFinish(t *testing.T) {
	// Not parallel: it holds each write's answer to answerBound, a wall-clock bound the load of
	// parallel tests could make it miss.
	builds := newTwoBuildsOf(t, openRankFirstBuild(t))
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	requireNoEarlierRankLockOrder(t, ctx, database, "beside this build alone")

	p, q := uniqueProjectKey(t, "RFP"), uniqueProjectKey(t, "RFQ")
	for _, project := range []string{p, q} {
		current.createProject(t, project, "Rank across projects")
	}
	created := make([]string, 0, 6)
	for i, project := range []string{p, p, p, q, q, q} {
		key, _ := current.createIssueIn(t, project, fmt.Sprintf("Board card %d", i+1), "A spec.\n")
		created = append(created, key)
	}
	p1, p2, m1, q1, q2, m2 := p+"-1", p+"-2", p+"-3", q+"-1", q+"-2", q+"-3"
	if want := []string{p1, p2, m1, q1, q2, m2}; !slices.Equal(created, want) {
		t.Fatalf("seeded issues %v, want %v", created, want)
	}
	setRankAcrossCards(t, ctx, database, [][2]string{{m1, "E"}, {m2, "F"}, {p1, "U"}, {q1, "U"}, {q2, "k"}, {p2, "k"}})
	board := []string{m1, m2, p1, q1, q2, p2}
	if order := rankAcrossOrder(t, ctx, database, board...); !slices.Equal(order, board) {
		t.Fatalf("the seeded board's one order is %v, want %v", order, board)
	}
	since := rankAcrossCursor(t, ctx, database)

	// The moves' owner sets are apart; each waits for its own moved issue's, which the test
	// holds, and both go on at once when it lets them go.
	holder := rankLaneHolder(t, ctx, database)
	if err := store.LockOwners(ctx, holder, store.IssueOwner(m1), store.IssueOwner(m2)); err != nil {
		t.Fatalf("hold the owner locks of %s and %s: %v", m1, m2, err)
	}
	first := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + m1, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, p1, q1)}.send()
	second := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + m2, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, q2, p2)}.send()
	for _, move := range []struct {
		issue  string
		answer <-chan httpAnswer
	}{{m1, first}, {m2, second}} {
		rankAcrossWaiter(t, ctx, database, currentApplication, "the equal move of "+move.issue+" to wait for its owner lock", move.answer, func(pid uint32) bool {
			return rankLaneHasOwner(t, ctx, database, pid, store.IssueOwner(move.issue), false)
		})
	}
	releaseRankLaneHolder(t, ctx, holder)

	requireRankAcrossAnswer(t, answerWithin(t, first, answerBound, "the equal move of "+m1), http.StatusOK, "", "the equal move of "+m1)
	requireRankAcrossAnswer(t, answerWithin(t, second, answerBound, "the equal move of "+m2), http.StatusOK, "", "the equal move of "+m2)
	if order, want := rankAcrossOrder(t, ctx, database, board...), []string{p1, m1, q1, q2, m2, p2}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v, each moved issue directly between its neighbours and every other issue in its place", order, want)
	}
	requireRankAcrossEvents(t, ctx, database, since, board, map[string]string{m1: "", q1: m1, m2: "", p2: m2})
	requireRankAcrossNoDeadlock(t, builds, current)
}

// The rank-first release registers while this build's equal move, past its probe of the
// registry, holds x's owner lock and waits for a's (rankFirstInversion). Once a is free, the
// move's rank try fails on Q's rank lock, which the release's move holds while it waits for x;
// the move gives x up, the release's move finishes, and the move's retry, which reads the
// release's row live, is refused 409 RANK_CONTENDED with nothing of it stored.
func TestTheRankFirstReleaseStartedDuringAnEqualMoveFinishesItsMoveAndTheRetryIsRefused(t *testing.T) {
	// Not parallel: it holds each write's answer to answerBound, a wall-clock bound the load of
	// parallel tests could make it miss.
	builds := newTwoBuildsOf(t, openRankFirstBuild(t))
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	b := seedRankAcrossBoard(t, ctx, database, current)
	requireNoEarlierRankLockOrder(t, ctx, database, "before the rank-first release starts")
	before, since := rankAcrossRows(t, ctx, database, b.keys()...), rankAcrossCursor(t, ctx, database)

	var older *dispatchProcess
	moved, refused := rankFirstInversion(t, ctx, builds, b, func() *dispatchProcess {
		older = builds.startNamed(t, true, previousApplication)
		testwait.Eventually(t, "the rank-first release's process to register live at rank_lock_order 0", func() bool {
			return rankFirstLive(t, ctx, database)
		})
		return older
	}, nil)
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y)
	requireRankAcrossAnswer(t, refused, http.StatusConflict, "RANK_CONTENDED", "this build's equal move, retried beside the live rank-first release")
	if !rankFirstLive(t, ctx, database) {
		t.Errorf("the rank-first release's row lapsed during the row; this build's retry must read it live")
	}
	if order := rankAcrossOrder(t, ctx, database, b.keys()...); !slices.Equal(order, []string{b.a, b.x, b.y, b.moved}) {
		t.Errorf("the one order after both moves is %v; want %v", order, []string{b.a, b.x, b.y, b.moved})
	}
	requireRankAcrossUnchanged(t, ctx, database, before, b.a, b.x, b.moved)
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: ""})
	requireRankAcrossNoDeadlock(t, builds, older, current)
}

// The rank-first release serves while its registry row has lapsed: the test holds the database's
// registry key, which every heartbeat takes (processes' Registration.renew), and sets the row's
// heartbeat past processes.LiveWindow, so this build's probe reads no earlier process. The same
// schedule as the late registration (rankFirstInversion): the move gives x up, the release's move
// finishes, and the move's retry finishes too, with the registry key still held, so it never
// takes that key. Both moves keep their places and their events.
func TestTheRankFirstReleaseServingWithALapsedRowFinishesItsMoveAndTheEqualMoveThenFinishes(t *testing.T) {
	// Not parallel: it holds each write's answer to answerBound, a wall-clock bound the load of
	// parallel tests could make it miss.
	builds := newTwoBuildsOf(t, openRankFirstBuild(t))
	older := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	testwait.Eventually(t, "the rank-first release's process to register live at rank_lock_order 0", func() bool {
		return rankFirstLive(t, ctx, database)
	})
	b := seedRankAcrossBoard(t, ctx, database, current)

	registry := rankLaneHolder(t, ctx, database)
	if _, err := advisorystore.LockProcessRegistry().Exec(ctx, registry); err != nil {
		t.Fatalf("hold the registry key: %v", err)
	}
	aged, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - make_interval(secs => $2)
		where commit = $1 and rank_lock_order = 0`, rankFirstRelease, 2*processes.LiveWindow.Seconds())
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("lapse the rank-first release's row: %v (%d rows)", err, aged.RowsAffected())
	}
	requireNoEarlierRankLockOrder(t, ctx, database, "once the rank-first release's row has lapsed")
	since := rankAcrossCursor(t, ctx, database)

	registryPID := registry.Conn().PgConn().PID()
	moved, finished := rankFirstInversion(t, ctx, builds, b, func() *dispatchProcess { return older }, func(pid uint32, what string) {
		if queued, err := storetest.QueuedBehind(ctx, registry, pid); err != nil {
			t.Fatalf("read whether this build's equal move queues behind the registry key: %v", err)
		} else if queued {
			t.Errorf("this build's equal move, %s, queues behind the registry key the test holds", what)
		}
	})
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y+", its row lapsed")
	requireRankAcrossAnswer(t, finished, http.StatusOK, "", "this build's equal move, retried beside the rank-first release whose row lapsed")
	if !rankAcrossHoldsRegistryKey(t, ctx, database, registryPID) {
		t.Errorf("the test no longer holds the registry key when this build's equal move answers")
	}
	requireNoEarlierRankLockOrder(t, ctx, database, "once both moves answered, the registry key held")
	if order, want := rankAcrossOrder(t, ctx, database, b.keys()...), []string{b.a, b.moved, b.x, b.y}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v: %s directly between %s and %s, and %s after %s",
			order, want, b.moved, b.a, b.x, b.y, b.x)
	}
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: "", b.moved: "", b.x: b.moved})
	releaseRankLaneHolder(t, ctx, registry)
	requireRankAcrossNoDeadlock(t, builds, older, current)
}
