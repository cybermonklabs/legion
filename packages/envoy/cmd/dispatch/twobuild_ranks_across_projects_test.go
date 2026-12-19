//go:build twobuild

// Moves between equal neighbours of projects, beside the rank-first release (rankFirstRelease,
// legion-envoy-v35.129.0) and beside this build alone. The rank-first release takes its project's
// board rank lock before the issues' owner locks. A move of this build between two neighbours of
// one rank rewrites a run of that rank that can stand in other projects, so it takes the owner
// locks first and only then tries the rank keys (boardrank.TryRankKeys): a refused try rolls the
// whole attempt back, waits for that key alone in a transaction of its own (boardrank.WaitKey) and
// starts again. Before any lock, it is refused 409 RANK_CONTENDED while a live process records no
// rank lock order (processes.EarlierRankLockOrder).
//
// Each row stages the wait cycle the two lock orders could close with lock-wait barriers read
// from pg_locks, never with sleeps, requires the exact answer that schedule leads to, and fails
// when either build's log names a deadlock (SQLSTATE 40P01, failOnDeadlockLogged):
//
//   - the rank-first release live beside this build: its move holds Q's rank lock and waits for an
//     owner lock the test holds, and this build's equal move is refused before any lock;
//   - no earlier build live: two equal moves of this build, whose runs cross P and Q in opposite
//     directions, both finish;
//   - the rank-first release started while this build's equal move, past its probe of the
//     registry, holds x and waits for a: once a is free, the move's refused rank try gives x up,
//     the release's move finishes, and the move's retry is refused, since the release's row is live;
//   - the same schedule beside a release that serves while its row has lapsed, which the test
//     keeps so by holding the registry's lock its heartbeat takes: the retry finishes without
//     waiting for that lock.
//
// The board (seedRankAcrossBoard) holds owner keys y < x < a in the ascending hashtext order
// store.LockOwners takes them in, so each build takes the schedule's owner locks in the order it
// needs.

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// rankFirstRegistryLock is the registry's lock (processes.registryLock), the first statement of
// every heartbeat (Registration.renew) in this tree and in rankFirstRelease alike: while the test
// holds it, no process stamps its row.
const rankFirstRegistryLock int64 = 0x4450524F43524547

// ───── the board ────────────────────────────────────────────────────────────

// rankAcrossBoard is a rank-first row's board in the one order: y of project q lowest, then a of
// p and x of q at one rank, a first, then moved, of s, highest. This build's equal move puts moved
// between a and x, so its run is x: it locks the owners of moved, a and x and tries the rank keys
// of s and q. The rank-first release's move puts y after x, so it locks q's rank key, then the
// owners of y and x.
type rankAcrossBoard struct {
	p, q, s        string
	y, a, x, moved string
}

func (b rankAcrossBoard) keys() []string { return []string{b.y, b.a, b.x, b.moved} }

// moveBetween is this build's equal move: moved between a and x, which share a rank.
func (b rankAcrossBoard) moveBetween(current *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + b.moved, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, b.a, b.x)}
}

// moveAfter is the rank-first release's move of y after x, both of q.
func (b rankAcrossBoard) moveAfter(older *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{older, http.MethodPatch, "/api/v1/issues/" + b.y, fmt.Sprintf(`{"rank":{"after":%q}}`, b.x)}
}

// rankAcrossOwnerOrder draws project keys p and q until the owner keys of q's first two issues
// both hash below the owner key of p's first, and answers them: y the lower of q's two, x the
// higher, and a p's first. An issue's key is its project's and its number, so the order is chosen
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
	t.Fatal("no draw of 200 pairs of project keys put the owner keys of q's two issues below p's first issue's")
	return "", "", "", "", ""
}

// seedRankAcrossBoard creates the board's projects and issues through process, then sets their
// ranks and creation times (setRankAcrossCards): y "K", a and x "U", a created first, and moved
// "k". It answers once the board's spec documents owe no background work
// (awaitRankAcrossDocumentsIdle).
func seedRankAcrossBoard(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess) rankAcrossBoard {
	t.Helper()
	p, q, y, x, a := rankAcrossOwnerOrder(t, ctx, database)
	s := uniqueProjectKey(t, "RFS")
	b := rankAcrossBoard{p: p, q: q, s: s, y: y, a: a, x: x, moved: s + "-1"}
	for _, project := range []string{b.p, b.q, b.s} {
		process.createProject(t, project, "Rank across projects")
	}
	created, specs := make([]string, 0, 4), make([]string, 0, 4)
	for i, project := range []string{b.p, b.q, b.q, b.s} {
		key, spec := process.createIssueIn(t, project, fmt.Sprintf("Board card %d", i+1), "A spec.\n")
		created, specs = append(created, key), append(specs, spec)
	}
	if want := []string{b.a, b.q + "-1", b.q + "-2", b.moved}; !slices.Equal(created, want) {
		t.Fatalf("seeded issues %v, want %v", created, want)
	}
	setRankAcrossCards(t, ctx, database, [][2]string{{b.y, "K"}, {b.a, "U"}, {b.x, "U"}, {b.moved, "k"}})
	if order := rankAcrossOrder(t, ctx, database, b.keys()...); !slices.Equal(order, b.keys()) {
		t.Fatalf("the seeded board's one order is %v, want %v", order, b.keys())
	}
	awaitRankAcrossDocumentsIdle(t, ctx, database, specs)
	return b
}

// awaitRankAcrossDocumentsIdle waits until each of the board's spec documents, specs, owes no
// background work: no settlement, and a block index and windows that stand for its stored
// version, the document clauses of freeze_warm_test.go's wait for a fixture's owners. It waits
// with Until, as that wait does: only the block index's tick writes a document's windows, every
// docs.BlockIndexReconcileInterval (30 s), which can take longer than Eventually's minute. Each
// create writes its issue's spec, which this build settles a moment later and the block-index
// tick of either build windows; each takes the issue's owner lock, the lock every writer of the
// issue's documents takes. A row's schedule reads who holds the board's owner locks, so it starts
// only once that work is done (INFRA-8196): otherwise the settlement of a waits behind the test's
// hold of a's owner lock and takes it the moment the test lets it go, and the tick of the
// rank-first release that starts mid-schedule windows the board's documents, each beside the
// moves the row stages.
func awaitRankAcrossDocumentsIdle(t *testing.T, ctx context.Context, database *store.Store, specs []string) {
	t.Helper()
	testwait.Until(t, "the board's spec documents to be settled, indexed and windowed", func() (bool, bool) {
		var idle bool
		if err := database.Pool.QueryRow(ctx, `select not exists (select from doc_settlements_pending where artifact_id = any($1::uuid[]))
			and (select count(*) from document_block_versions where artifact_id = any($1::uuid[])
				and version > 0 and store_version = version and store_owed_at is null and windows_owed_at is null) = cardinality($1::uuid[])`,
			specs).Scan(&idle); err != nil {
			t.Fatalf("read whether the board's spec documents owe background work: %v", err)
		}
		return idle, idle
	})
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

// rankAcrossOrder is keys in the one order: rank as bytes, then creation time, then key as bytes.
func rankAcrossOrder(t *testing.T, ctx context.Context, database *store.Store, keys ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key from issues where key = any($1) order by rank, created_at, key collate "C"`, keys)
	if err != nil {
		t.Fatalf("read the board's one order: %v", err)
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the board's one order: %v", err)
	}
	return order
}

// rankAcrossRanks is the rank of each of keys, by key.
func rankAcrossRanks(t *testing.T, ctx context.Context, database *store.Store, keys ...string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select key, rank from issues where key = any($1)`, keys)
	if err != nil {
		t.Fatalf("read the board's ranks: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Key, Rank string }])
	if err != nil {
		t.Fatalf("read the board's ranks: %v", err)
	}
	ranks := make(map[string]string, len(read))
	for _, row := range read {
		ranks[row.Key] = row.Rank
	}
	if len(ranks) != len(keys) {
		t.Fatalf("read the ranks %v of the issues %v", ranks, keys)
	}
	return ranks
}

// requireRankAcrossUnchanged holds the rank of each of keys to its rank in before: no move a row
// refused or rolled back stored one.
func requireRankAcrossUnchanged(t *testing.T, ctx context.Context, database *store.Store, before map[string]string, keys ...string) {
	t.Helper()
	after := rankAcrossRanks(t, ctx, database, keys...)
	for _, key := range keys {
		if after[key] != before[key] {
			t.Errorf("%s's rank changed from %q to %q; want it as it was", key, before[key], after[key])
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

// rankAcrossEvent is an issue event appended on an issue of a board: its type, and the rank, the
// changed fields and the cause its payload carries.
type rankAcrossEvent struct {
	Issue, Type, Rank, Changed, CauseKind, Cause string
}

// requireRankAcrossEvents holds the issue events appended on keys after since to one
// issue.updated on each issue of causes, the issues whose rank a move changed, carrying the rank
// the issue holds now. causes' value is the issue's cause: "" for a moved issue, whose event names
// none, and the moved issue for an issue of its run, whose event's changed is rank alone and whose
// cause is {kind: "rank", issue: the moved issue}. Any other issue event fails the test, such as
// one of an attempt a move rolled back or of a move that was refused. The events of an issue's
// documents are no write of a move, so the read leaves them out.
func requireRankAcrossEvents(t *testing.T, ctx context.Context, database *store.Store, since int64, keys []string, causes map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select issue_key, type, coalesce(payload->>'rank', ''), coalesce(payload->>'changed', ''),
			coalesce(payload->'cause'->>'kind', ''), coalesce(payload->'cause'->>'issue', '')
		from events where id > $1 and issue_key = any($2) and type like 'issue.%' order by id`, since, keys)
	if err != nil {
		t.Fatalf("read the board's events: %v", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rankAcrossEvent])
	if err != nil {
		t.Fatalf("read the board's events: %v", err)
	}
	now := rankAcrossRanks(t, ctx, database, keys...)
	counts := map[string]int{}
	for _, event := range events {
		counts[event.Issue]++
		cause, changed := causes[event.Issue]
		want := rankAcrossEvent{Issue: event.Issue, Type: "issue.updated", Rank: now[event.Issue], Changed: event.Changed}
		if cause != "" {
			want.Changed, want.CauseKind, want.Cause = `["rank"]`, model.IssueEventCauseRank, cause
		}
		if !changed || event != want {
			t.Errorf("event %+v appended by the moves; want one issue.updated on each issue whose rank changed (%v), here %+v", event, causes, want)
		}
	}
	for issue := range causes {
		if counts[issue] != 1 {
			t.Errorf("%s has %d issue events appended by the moves, want one issue.updated: %+v", issue, counts[issue], events)
		}
	}
}

// requireRankAcrossAnswer holds answer to exactly status, and to the error code code where code
// is not "".
func requireRankAcrossAnswer(t *testing.T, answer httpAnswer, status int, code, what string) {
	t.Helper()
	if answer.status != status || (code != "" && answer.code() != code) {
		t.Errorf("%s answered %s; want exactly %d %s", what, answer, status, code)
	}
}

// ───── the registry ─────────────────────────────────────────────────────────

// rankFirstLive reports whether the registry holds a live row of the rank-first release with no
// rank lock order or one at 0: the row processes.EarlierRankLockOrder refuses an equal move for.
// The rank-first release writes no row of server_process_rank_lock_order.
func rankFirstLive(t *testing.T, ctx context.Context, database *store.Store) bool {
	t.Helper()
	var live bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from server_processes
		where commit = $1 and heartbeat_at > now() - make_interval(secs => $2)
			and coalesce((select r.rank_lock_order from server_process_rank_lock_order r where r.instance = server_processes.instance), 0) = 0)`,
		rankFirstRelease, processes.LiveWindow.Seconds()).Scan(&live); err != nil {
		t.Fatalf("read the rank-first release's registration: %v", err)
	}
	return live
}

// awaitRankFirstLive waits for the rank-first release's process to register live (rankFirstLive).
func awaitRankFirstLive(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the rank-first release's process to register live with no rank lock order", func() bool {
		return rankFirstLive(t, ctx, database)
	})
}

// requireNoEarlierRankLockOrder fails the test while a live process with no rank lock order or
// one at 0 would refuse an equal move before its locks.
func requireNoEarlierRankLockOrder(t *testing.T, ctx context.Context, database *store.Store, why string) {
	t.Helper()
	if earlier, err := processes.EarlierRankLockOrder(ctx, database.Pool); err != nil || earlier {
		t.Fatalf("a live process with no rank lock order %s: %t (%v); want none", why, earlier, err)
	}
}

// ───── the lock waits ───────────────────────────────────────────────────────

// rankAcrossHolder begins a transaction of the test's, rolled back at the end of the test unless
// the test ends it first (releaseRankAcrossHolder).
func rankAcrossHolder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	return holder
}

func releaseRankAcrossHolder(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// rankAcrossWaiter waits for a backend whose application_name is one of applications to wait on an
// advisory lock while waits answers true of it, and answers its pid. A write whose answer comes
// first fails the test: it never waited where the schedule needs it to.
func rankAcrossWaiter(t *testing.T, ctx context.Context, database *store.Store, applications []string, what string, answer <-chan httpAnswer, waits func(pid uint32) bool) uint32 {
	t.Helper()
	return testwait.Until(t, what, func() (uint32, bool) {
		select {
		case early := <-answer:
			t.Fatalf("%s: the write answered before it waited there: %s", what, early)
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = any($1) and `+lockwaittest.WaitingOn("advisory"), applications)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			if waits(pid) {
				return pid, true
			}
		}
		return 0, false
	})
}

// rankAcrossOwnerLockMatch is the pg_locks predicate, over the alias l, of an owner's lock in this
// database: the two-key advisory lock store.LockOwners takes, OwnerLockNamespace ($1) and the
// hashtext of the owner's lock key ($2).
const rankAcrossOwnerLockMatch = `l.locktype = 'advisory' and l.objsubid = 2
	and l.classid::bigint = $1 and l.objid = (hashtext($2)::bigint & 4294967295)::oid
	and l.database = (select oid from pg_database where datname = current_database())`

// rankAcrossHasOwner reports whether the backend pid holds (granted) or waits for (not granted)
// owner's lock (rankAcrossOwnerLockMatch).
func rankAcrossHasOwner(t *testing.T, ctx context.Context, database *store.Store, pid uint32, owner store.Owner, granted bool) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks l where `+rankAcrossOwnerLockMatch+`
		and l.pid = $3 and l.granted = $4 and l.mode = 'ExclusiveLock')`,
		store.OwnerLockNamespace, owner.LockKey(), pid, granted).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// rankAcrossHasRankKey reports whether the backend pid holds (granted) or waits for (not granted)
// project's board rank key, the one-key advisory lock hashtext('issue-rank:' || project).
func rankAcrossHasRankKey(t *testing.T, ctx context.Context, database *store.Store, pid uint32, project string, granted bool) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select from pg_locks where pid = $1 and granted = $2
		and locktype = 'advisory' and mode = 'ExclusiveLock' and objsubid = 1
		and ((classid::bigint << 32) | objid::bigint) = hashtext($3)::bigint
	)`, pid, granted, "issue-rank:"+project).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// rankAcrossOwnerHolders names each backend that holds one of owners' locks
// (rankAcrossOwnerLockMatch) as pg_locks and pg_stat_activity read it: the owner, the backend's
// pid, application name, lock mode, state, transaction start and query. A lock a try met but no
// backend holds at this read was released between them. A read that fails is named in the answer
// in place of that owner's holders, so the message it goes into stays the try's.
func rankAcrossOwnerHolders(ctx context.Context, database *store.Store, owners ...store.Owner) string {
	var held []string
	for _, owner := range owners {
		rows, err := database.Pool.Query(ctx, `select format('%s held by pid %s (%s, %s, %s, transaction since %s): %s', $3::text,
				a.pid, a.application_name, l.mode, a.state, to_char(a.xact_start, 'HH24:MI:SS.MS'),
				left(regexp_replace(a.query, '\s+', ' ', 'g'), 400))
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.granted and `+rankAcrossOwnerLockMatch,
			store.OwnerLockNamespace, owner.LockKey(), owner.Key)
		var holders []string
		if err == nil {
			holders, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			held = append(held, fmt.Sprintf("%s's holders unread: %v", owner.Key, err))
			continue
		}
		held = append(held, holders...)
	}
	if len(held) == 0 {
		return "none"
	}
	return strings.Join(held, "; ")
}

// rankAcrossAnswerBeforeLock waits for answered, this build's equal move of b's moved issue, and
// fails the test at once where a backend of this build waits for a board rank key of b's projects
// or an owner lock of b's issues first: a move the probe refuses takes no lock, so one that waits
// for a lock of the move has passed the probe.
func rankAcrossAnswerBeforeLock(t *testing.T, ctx context.Context, database *store.Store, b rankAcrossBoard, answered <-chan httpAnswer, what string) httpAnswer {
	t.Helper()
	return testwait.Until(t, what+" to answer", func() (httpAnswer, bool) {
		select {
		case answer := <-answered:
			return answer, true
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = any($1) and `+lockwaittest.WaitingOn("advisory"), currentWriters)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			for _, project := range []string{b.p, b.q, b.s} {
				if rankAcrossHasRankKey(t, ctx, database, pid, project, false) {
					t.Fatalf("%s waits for %s's board rank key (backend %d) before it answers; want 409 RANK_CONTENDED before any lock", what, project, pid)
				}
			}
			for _, key := range b.keys() {
				if rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(key), false) {
					t.Fatalf("%s waits for %s's owner lock (backend %d) before it answers; want 409 RANK_CONTENDED before any lock", what, key, pid)
				}
			}
		}
		return httpAnswer{}, false
	})
}

// rankAcrossSeparateWait waits for this build's equal move to wait for project's rank key in the
// transaction of its own that a refused rank try leads to (boardrank.WaitKey), and requires that
// backend to hold no advisory lock: the attempt, with its owner locks and the rank keys its try
// took, has rolled back first. A move that waits holding them can close a wait cycle with the
// rank-first release's move; where it has, the failure waits the moment Postgres takes to break
// it, so it names the answer the deadlock left as well as the locks.
func rankAcrossSeparateWait(t *testing.T, ctx context.Context, database *store.Store, project string, answer <-chan httpAnswer) uint32 {
	t.Helper()
	pid := rankAcrossWaiter(t, ctx, database, currentWriters, "this build's equal move to wait for "+project+"'s rank key alone", answer, func(pid uint32) bool {
		return rankAcrossHasRankKey(t, ctx, database, pid, project, false)
	})
	var held []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(format('%s/%s/%s', classid, objid, objsubid)), '{}')
		from pg_locks where pid = $1 and locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())`, pid).Scan(&held); err != nil {
		t.Fatalf("read the advisory locks of this build's waiting move: %v", err)
	}
	if len(held) > 0 {
		var cycle bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from unnest(pg_blocking_pids($1::int)) as blocker (pid)
			where $1::int = any(pg_blocking_pids(blocker.pid)))`, pid).Scan(&cycle); err != nil {
			t.Fatalf("read whether this build's waiting move is in a wait cycle: %v", err)
		}
		ended := "it is in no wait cycle"
		if cycle {
			ended = "it is in a wait cycle, and then answered " + awaitAnswer(t, answer, "this build's equal move in a wait cycle").String()
		}
		t.Fatalf("this build's equal move waits for %s's rank key holding the advisory locks %v (classid/objid/objsubid); want none: a refused rank try rolls the attempt back before it waits. %s",
			project, held, ended)
	}
	return pid
}

// failOnDeadlockLogged fails the test, as it ends, for each line of either build's log that names
// SQLSTATE 40P01, a deadlock Postgres broke by ending one of its transactions. Registered before a
// row starts its processes, it runs after their own cleanups have stopped them, so it reads each
// log whole, and a row that failed on a deadlock's answer names the deadlock too.
func failOnDeadlockLogged(t *testing.T, builds *twoBuilds) {
	t.Helper()
	t.Cleanup(func() {
		for _, p := range []*dispatchProcess{builds.previous(), builds.current()} {
			if p == nil {
				continue
			}
			var deadlocks []string
			for line := range strings.Lines(p.Output.String()) {
				if strings.Contains(line, "40P01") {
					deadlocks = append(deadlocks, strings.TrimSpace(line))
				}
			}
			if len(deadlocks) > 0 {
				t.Errorf("the %s logged a deadlock (SQLSTATE 40P01):\n%s", builds.buildName(p), strings.Join(deadlocks, "\n"))
			}
		}
	})
}

// rankFirstInversion runs the schedule both late rows share, from this build's equal move on.
// The test holds a's owner lock; the move takes x's and waits for a's. Then startOlder answers the
// rank-first release's process (the late-registration row starts it there), whose move of y takes
// q's rank key and y's owner lock and waits for x's. The test takes y's row and lets a go. The
// move's rank try is then refused on q's rank key, and the move must give x up and wait for q's
// rank key alone, holding nothing, so the release's move takes x and queues on y's row, and the
// owners of a and moved are free; then the test lets y's row go. It answers the release's answer
// and this build's. waited, where not nil, reads each of the move's two waits.
func rankFirstInversion(t *testing.T, ctx context.Context, builds *twoBuilds, b rankAcrossBoard, startOlder func() *dispatchProcess, waited func(pid uint32, what string)) (older, current httpAnswer) {
	t.Helper()
	database := builds.database
	ownerHolder := rankAcrossHolder(t, ctx, database)
	if err := store.LockOwner(ctx, ownerHolder, store.IssueOwner(b.a)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", b.a, err)
	}
	currentAnswered := b.moveBetween(builds.current()).send()
	movePID := rankAcrossWaiter(t, ctx, database, currentWriters, "this build's equal move to hold "+b.x+"'s owner lock and wait for "+b.a+"'s", currentAnswered, func(pid uint32) bool {
		return rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(b.a), false) &&
			rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(b.x), true)
	})
	if waited != nil {
		waited(movePID, "waiting for "+b.a+"'s owner lock")
	}

	olderAnswered := b.moveAfter(startOlder()).send()
	olderPID := rankAcrossWaiter(t, ctx, database, previousWriters, "the rank-first release's move of "+b.y+" to wait for "+b.x+"'s owner lock", olderAnswered, func(pid uint32) bool {
		return rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(b.x), false)
	})
	if !rankAcrossHasRankKey(t, ctx, database, olderPID, b.q, true) || !rankAcrossHasOwner(t, ctx, database, olderPID, store.IssueOwner(b.y), true) {
		t.Fatalf("the rank-first release's move waits for %s's owner lock without holding %s's rank key and %s's owner lock: it is no release that takes the rank lock first",
			b.x, b.q, b.y)
	}

	// The test takes y's row: the release's move, once it has x's owner lock, queues there before
	// it writes, so the test reads the schedule's middle before either move answers. The bound
	// fails the row, rather than hanging it, should anything hold y's row already.
	rowHolder := rankAcrossHolder(t, ctx, database)
	if _, err := rowHolder.Exec(ctx, fmt.Sprintf("set local lock_timeout = %d", answerBound.Milliseconds())); err != nil {
		t.Fatalf("bound the wait for %s's row: %v", b.y, err)
	}
	if _, err := rowHolder.Exec(ctx, `select 1 from issues where key = $1 for update`, b.y); err != nil {
		t.Fatalf("hold %s's row: %v", b.y, err)
	}
	releaseRankAcrossHolder(t, ctx, ownerHolder)

	waitPID := rankAcrossSeparateWait(t, ctx, database, b.q, currentAnswered)
	if waited != nil {
		waited(waitPID, "waiting for "+b.q+"'s rank key")
	}
	testwait.Eventually(t, "the rank-first release's move, given "+b.x+"'s owner lock, to queue on "+b.y+"'s row", func() bool {
		select {
		case early := <-olderAnswered:
			t.Fatalf("the rank-first release's move answered while the test held %s's row: %s", b.y, early)
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, rowHolder, olderPID)
		if err != nil {
			t.Fatal(err)
		}
		return queued
	})
	if !rankAcrossHasOwner(t, ctx, database, olderPID, store.IssueOwner(b.x), true) {
		t.Fatalf("the rank-first release's move queues on %s's row without %s's owner lock", b.y, b.x)
	}
	if taken, err := store.TryLockOwners(ctx, database.Pool, store.IssueOwner(b.a), store.IssueOwner(b.moved)); err != nil || len(taken) != 2 {
		t.Fatalf("while this build's equal move waits for %s's rank key, a try of the owner locks of %s and %s took %v (%v); want both: the move gave them up. Holders read after the try: %s",
			b.q, b.a, b.moved, taken, err, rankAcrossOwnerHolders(ctx, database, store.IssueOwner(b.a), store.IssueOwner(b.moved)))
	}
	select {
	case early := <-currentAnswered:
		t.Fatalf("this build's equal move answered before the rank-first release's move finished: %s", early)
	default:
	}

	releaseRankAcrossHolder(t, ctx, rowHolder)
	older = awaitAnswer(t, olderAnswered, "the rank-first release's move of "+b.y)
	current = awaitAnswer(t, currentAnswered, "this build's equal move of "+b.moved)
	return older, current
}

// ───── the rows ─────────────────────────────────────────────────────────────

// The rank-first release serving beside this build, its move first: holding Q's rank key, its
// move of y waits for y's owner lock, which the test holds. This build's equal move, whose run is
// x of Q, is refused before any lock, as the release's row is live: had it taken x's owner lock
// and waited for Q's rank key, the release's move, once given y, would wait for x, a deadlock.
func TestTheRankFirstReleaseLiveBesideThisBuildFinishesItsMoveAndThisBuildsEqualMoveIsRefused(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	dispatchSlots.reserve(t, 2)
	failOnDeadlockLogged(t, builds)
	older := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	awaitRankFirstLive(t, ctx, database)
	b := seedRankAcrossBoard(t, ctx, database, current)
	before, since := rankAcrossRanks(t, ctx, database, b.keys()...), rankAcrossCursor(t, ctx, database)

	holder := rankAcrossHolder(t, ctx, database)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(b.y)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", b.y, err)
	}
	olderAnswered := b.moveAfter(older).send()
	olderPID := rankAcrossWaiter(t, ctx, database, previousWriters, "the rank-first release's move of "+b.y+" to wait for its owner lock", olderAnswered, func(pid uint32) bool {
		return rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(b.y), false)
	})
	if !rankAcrossHasRankKey(t, ctx, database, olderPID, b.q, true) {
		t.Fatalf("the rank-first release's move of %s does not hold %s's rank key while it waits for %s's owner lock: it is no release that takes the rank lock first",
			b.y, b.q, b.y)
	}
	if queued, err := storetest.QueuedBehind(ctx, holder, olderPID); err != nil || !queued {
		t.Fatalf("the rank-first release's move of %s waits for its owner lock but not behind the test's hold of it: %t (%v)", b.y, queued, err)
	}

	refused := rankAcrossAnswerBeforeLock(t, ctx, database, b, b.moveBetween(current).send(), "this build's equal move beside the live rank-first release")
	select {
	case early := <-olderAnswered:
		t.Fatalf("the rank-first release's move answered while the test held %s's owner lock: %s", b.y, early)
	default:
	}
	requireRankAcrossAnswer(t, refused, http.StatusConflict, "RANK_CONTENDED", "this build's equal move beside the live rank-first release")
	requireRankAcrossUnchanged(t, ctx, database, before, b.keys()...)

	releaseRankAcrossHolder(t, ctx, holder)
	moved := awaitAnswer(t, olderAnswered, "the rank-first release's move of "+b.y)
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y)
	if order, want := rankAcrossOrder(t, ctx, database, b.keys()...), []string{b.a, b.x, b.y, b.moved}; !slices.Equal(order, want) {
		t.Errorf("the one order after the rank-first release's move of %s after %s is %v; want %v", b.y, b.x, order, want)
	}
	requireRankAcrossUnchanged(t, ctx, database, before, b.a, b.x, b.moved)
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: ""})
}

// Two equal moves of this build at once, with no earlier build live: m1 of P between p1 and q1,
// whose run is q1 of Q, and m2 of Q between q2 and p2, whose run is p2 of P. Each takes its owner
// locks, then tries the rank keys of P and Q in one order of keys, so neither waits for a rank
// key while it holds an owner lock, and both finish.
func TestTwoEqualMovesOfThisBuildWhoseRunsCrossTwoProjectsBothFinish(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	failOnDeadlockLogged(t, builds)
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
	holder := rankAcrossHolder(t, ctx, database)
	if err := store.LockOwners(ctx, holder, store.IssueOwner(m1), store.IssueOwner(m2)); err != nil {
		t.Fatalf("hold the owner locks of %s and %s: %v", m1, m2, err)
	}
	first := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + m1, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, p1, q1)}.send()
	second := crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + m2, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, q2, p2)}.send()
	for _, move := range []struct {
		issue  string
		answer <-chan httpAnswer
	}{{m1, first}, {m2, second}} {
		rankAcrossWaiter(t, ctx, database, currentWriters, "the equal move of "+move.issue+" to wait for its owner lock", move.answer, func(pid uint32) bool {
			return rankAcrossHasOwner(t, ctx, database, pid, store.IssueOwner(move.issue), false)
		})
	}
	releaseRankAcrossHolder(t, ctx, holder)

	requireRankAcrossAnswer(t, awaitAnswer(t, first, "the equal move of "+m1), http.StatusOK, "", "the equal move of "+m1)
	requireRankAcrossAnswer(t, awaitAnswer(t, second, "the equal move of "+m2), http.StatusOK, "", "the equal move of "+m2)
	if order, want := rankAcrossOrder(t, ctx, database, board...), []string{p1, m1, q1, q2, m2, p2}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v, each moved issue directly between its neighbours and every other issue in its place", order, want)
	}
	requireRankAcrossEvents(t, ctx, database, since, board, map[string]string{m1: "", q1: m1, m2: "", p2: m2})
}

// The rank-first release registers while this build's equal move, past its probe of the
// registry, holds x's owner lock and waits for a's (rankFirstInversion). Once a is free, the
// move's rank try is refused on Q's rank key, which the release's move holds while it waits for x;
// the move gives x up, the release's move finishes, and the move's retry, which reads the
// release's row live, is refused 409 RANK_CONTENDED with nothing of it stored.
func TestTheRankFirstReleaseStartedDuringAnEqualMoveFinishesItsMoveAndTheRetryIsRefused(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	dispatchSlots.reserve(t, 2)
	failOnDeadlockLogged(t, builds)
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	b := seedRankAcrossBoard(t, ctx, database, current)
	requireNoEarlierRankLockOrder(t, ctx, database, "before the rank-first release starts")
	before, since := rankAcrossRanks(t, ctx, database, b.keys()...), rankAcrossCursor(t, ctx, database)

	moved, refused := rankFirstInversion(t, ctx, builds, b, func() *dispatchProcess {
		older := builds.startNamed(t, true, previousApplication)
		awaitRankFirstLive(t, ctx, database)
		return older
	}, nil)
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y)
	requireRankAcrossAnswer(t, refused, http.StatusConflict, "RANK_CONTENDED", "this build's equal move, retried beside the live rank-first release")
	if !rankFirstLive(t, ctx, database) {
		t.Errorf("the rank-first release's row lapsed during the row; this build's retry must read it live")
	}
	if order, want := rankAcrossOrder(t, ctx, database, b.keys()...), []string{b.a, b.x, b.y, b.moved}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v", order, want)
	}
	requireRankAcrossUnchanged(t, ctx, database, before, b.a, b.x, b.moved)
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: ""})
}

// The rank-first release serves while its registry row has lapsed: the test holds the registry's
// lock, which every heartbeat takes first (rankFirstRegistryLock), and sets the row's heartbeat
// past processes.LiveWindow, so this build's probe reads no earlier process. The same schedule as
// the late registration (rankFirstInversion): the move gives x up, the release's move finishes,
// and the move's retry finishes too, with the registry's lock still held, so it never waits for
// that lock. Both moves keep their places and their events.
func TestTheRankFirstReleaseServingWithALapsedRowFinishesItsMoveAndTheEqualMoveThenFinishes(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	dispatchSlots.reserve(t, 2)
	failOnDeadlockLogged(t, builds)
	older := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	database, ctx := builds.database, testwait.Context(t)
	awaitRankFirstLive(t, ctx, database)
	b := seedRankAcrossBoard(t, ctx, database, current)

	registry := rankAcrossHolder(t, ctx, database)
	if _, err := registry.Exec(ctx, `select pg_advisory_xact_lock($1)`, rankFirstRegistryLock); err != nil {
		t.Fatalf("hold the registry's lock: %v", err)
	}
	aged, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - make_interval(secs => $2)
		where commit = $1
			and coalesce((select r.rank_lock_order from server_process_rank_lock_order r where r.instance = server_processes.instance), 0) = 0`,
		rankFirstRelease, 2*processes.LiveWindow.Seconds())
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("lapse the rank-first release's row: %v (%d rows)", err, aged.RowsAffected())
	}
	requireNoEarlierRankLockOrder(t, ctx, database, "once the rank-first release's row has lapsed")
	since := rankAcrossCursor(t, ctx, database)

	moved, finished := rankFirstInversion(t, ctx, builds, b, func() *dispatchProcess { return older }, func(pid uint32, what string) {
		if queued, err := storetest.QueuedBehind(ctx, registry, pid); err != nil {
			t.Fatalf("read whether this build's equal move queues behind the registry's lock: %v", err)
		} else if queued {
			t.Errorf("this build's equal move, %s, queues behind the registry's lock the test holds", what)
		}
	})
	requireRankAcrossAnswer(t, moved, http.StatusOK, "", "the rank-first release's move of "+b.y+", its row lapsed")
	requireRankAcrossAnswer(t, finished, http.StatusOK, "", "this build's equal move, retried beside the rank-first release whose row lapsed")
	requireNoEarlierRankLockOrder(t, ctx, database, "once both moves answered, the registry's lock held")
	if order, want := rankAcrossOrder(t, ctx, database, b.keys()...), []string{b.a, b.moved, b.x, b.y}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v: %s directly between %s and %s, and %s after %s",
			order, want, b.moved, b.a, b.x, b.y, b.x)
	}
	requireRankAcrossEvents(t, ctx, database, since, b.keys(), map[string]string{b.y: "", b.moved: "", b.x: b.moved})
	releaseRankAcrossHolder(t, ctx, registry)
}
