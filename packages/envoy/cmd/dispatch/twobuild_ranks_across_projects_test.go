//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const rankFirstRegistryLock int64 = 0x4450524F43524547

type rankAcrossBoard struct {
	p, q, s        string
	y, a, x, moved string
}

func (b rankAcrossBoard) keys() []string { return []string{b.y, b.a, b.x, b.moved} }

func (b rankAcrossBoard) moveBetween(current *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{current, http.MethodPatch, "/api/v1/issues/" + b.moved, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, b.a, b.x)}
}

func (b rankAcrossBoard) moveAfter(older *dispatchProcess) crossBuildWrite {
	return crossBuildWrite{older, http.MethodPatch, "/api/v1/issues/" + b.y, fmt.Sprintf(`{"rank":{"after":%q}}`, b.x)}
}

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

func seedRankAcrossBoard(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess) rankAcrossBoard {
	t.Helper()
	p, q, y, x, a := rankAcrossOwnerOrder(t, ctx, database)
	s := uniqueProjectKey(t, "RFS")
	b := rankAcrossBoard{p: p, q: q, s: s, y: y, a: a, x: x, moved: s + "-1"}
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

func requireRankAcrossUnchanged(t *testing.T, ctx context.Context, database *store.Store, before map[string]string, keys ...string) {
	t.Helper()
	after := rankAcrossRanks(t, ctx, database, keys...)
	for _, key := range keys {
		if after[key] != before[key] {
			t.Errorf("%s's rank changed from %q to %q; want it as it was", key, before[key], after[key])
		}
	}
}

func rankAcrossCursor(t *testing.T, ctx context.Context, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&cursor); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return cursor
}

type rankAcrossEvent struct {
	Issue, Type, Rank, Changed, CauseKind, Cause string
}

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

func requireRankAcrossAnswer(t *testing.T, answer httpAnswer, status int, code, what string) {
	t.Helper()
	if answer.status != status || (code != "" && answer.code() != code) {
		t.Errorf("%s answered %s; want exactly %d %s", what, answer, status, code)
	}
}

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

func awaitRankFirstLive(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the rank-first release's process to register live with no rank lock order", func() bool {
		return rankFirstLive(t, ctx, database)
	})
}

func requireNoEarlierRankLockOrder(t *testing.T, ctx context.Context, database *store.Store, why string) {
	t.Helper()
	if earlier, err := processes.EarlierRankLockOrder(ctx, database.Pool); err != nil || earlier {
		t.Fatalf("a live process with no rank lock order %s: %t (%v); want none", why, earlier, err)
	}
}

const answerBound = 60 * time.Second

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

func rankAcrossHasOwner(t *testing.T, ctx context.Context, database *store.Store, pid uint32, owner store.Owner, granted bool) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select from pg_locks where pid = $1 and granted = $2
		and locktype = 'advisory' and mode = 'ExclusiveLock' and objsubid = 2
		and classid::bigint = $3 and objid = (hashtext($4)::bigint & 4294967295)::oid
	)`, pid, granted, store.OwnerLockNamespace, owner.LockKey()).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

type rankAcrossTry struct {
	Took    []store.Owner
	Holders []string
}

func rankAcrossOwnerHolders(t *testing.T, ctx context.Context, database *store.Store, owners ...store.Owner) []string {
	t.Helper()
	keys := make([]string, len(owners))
	for i, owner := range owners {
		keys[i] = owner.LockKey()
	}
	rows, err := database.Pool.Query(ctx, `select format('%s: backend %s (%s, %s, transaction %s old): %s', held.key, l.pid, l.mode,
			a.application_name, now() - a.xact_start, left(regexp_replace(a.query, '\s+', ' ', 'g'), 200))
		from unnest($2::text[]) as held (key)
		join pg_locks l on l.locktype = 'advisory' and l.granted and l.objsubid = 2
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid::bigint = $1 and l.objid = (hashtext(held.key)::bigint & 4294967295)::oid
		join pg_stat_activity a on a.pid = l.pid
		order by held.key, l.pid`, store.OwnerLockNamespace, keys)
	if err != nil {
		t.Fatalf("read the holders of the owner locks of %v: %v", keys, err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the holders of the owner locks of %v: %v", keys, err)
	}
	return holders
}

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

func failOnDeadlockLogged(t *testing.T, builds *twoBuilds) {
	t.Helper()
	t.Cleanup(func() {
		for _, p := range []*dispatchProcess{builds.previous(), builds.current()} {
			if p == nil {
				continue
			}
			var deadlocks []string
			for line := range strings.Lines(p.Output.String()) {
				if logLineNamesDeadlock(line) {
					deadlocks = append(deadlocks, strings.TrimSpace(line))
				}
			}
			if len(deadlocks) > 0 {
				t.Errorf("the %s logged a deadlock (SQLSTATE %s):\n%s", builds.buildName(p), pgerrcode.DeadlockDetected, strings.Join(deadlocks, "\n"))
			}
		}
	})
}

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
		rows, err := database.Pool.Query(ctx, `select format('DIAG backend %s%s (%s, %s, state %s, wait %s/%s, transaction %s old): %s; advisory: %s',
			a.pid, case when a.pid = $1 then ' [the waiter found]' else '' end, a.application_name, a.backend_type, a.state, a.wait_event_type, a.wait_event,
			now() - a.xact_start, left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 400),
			(select string_agg(format('%s/%s/%s %s granted=%s', l.classid, l.objid, l.objsubid, l.mode, l.granted), '; ' order by l.granted, l.objid)
				from pg_locks l where l.pid = a.pid and l.locktype = 'advisory'))
			from pg_stat_activity a where a.datname = current_database() and a.pid <> pg_backend_pid() order by a.pid`, olderPID)
		if err == nil {
			lines, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			t.Logf("DIAG at the failing check, rank key %q, owners %s=%v %s=%v:\n%s", "issue-rank:"+b.q,
				b.x, store.IssueOwner(b.x).LockKey(), b.y, store.IssueOwner(b.y).LockKey(), strings.Join(lines, "\n"))
		} else {
			t.Logf("DIAG read the backends: %v", err)
		}
		t.Logf("DIAG holders of %s and %s: %v", b.x, b.y, rankAcrossOwnerHolders(t, ctx, database, store.IssueOwner(b.x), store.IssueOwner(b.y)))
		t.Fatalf("the rank-first release's move waits for %s's owner lock without holding %s's rank key and %s's owner lock: it is no release that takes the rank lock first",
			b.x, b.q, b.y)
	}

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
	reads := context.WithoutCancel(ctx)
	testwait.Until(t, "a try of the owner locks of "+b.a+" and "+b.moved+", while this build's equal move waits for "+b.q+"'s rank key, to take both: the move gave them up",
		func() (rankAcrossTry, bool) {
			select {
			case early := <-currentAnswered:
				t.Fatalf("this build's equal move answered before the rank-first release's move finished: %s", early)
			default:
			}
			owners := []store.Owner{store.IssueOwner(b.a), store.IssueOwner(b.moved)}
			took, err := store.TryLockOwners(reads, database.Pool, owners...)
			if err != nil {
				t.Fatalf("try the owner locks of %s and %s: %v", b.a, b.moved, err)
			}
			if len(took) == len(owners) {
				return rankAcrossTry{Took: took}, true
			}
			return rankAcrossTry{Took: took, Holders: rankAcrossOwnerHolders(t, reads, database, owners...)}, false
		})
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

func TestTwoEqualMovesOfThisBuildWhoseRunsCrossTwoProjectsBothFinish(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	failOnDeadlockLogged(t, builds)
	diagLogBuildErrors(t, builds)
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

func TestTheRankFirstReleaseStartedDuringAnEqualMoveFinishesItsMoveAndTheRetryIsRefused(t *testing.T) {
	t.Parallel()
	builds := newRankFirstBuilds(t)
	dispatchSlots.reserve(t, 2)
	failOnDeadlockLogged(t, builds)
	diagLogBuildErrors(t, builds)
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

func diagLogBuildErrors(t *testing.T, builds *twoBuilds) {
	start := time.Now()
	sampleCtx, stopSampling := context.WithCancel(context.Background())
	sampled := make(chan []string, 1)
	go func() {
		var kept []string
		last := ""
		defer func() { sampled <- kept }()
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-sampleCtx.Done():
				return
			case <-tick.C:
			}
			rows, err := builds.database.Pool.Query(sampleCtx, `select
				format('%s/%s/%s/%s/%s', a.pid, a.state, a.wait_event_type, a.wait_event, pg_blocking_pids(a.pid)),
				format('DIAG w %s +%ss pid %s (%s, %s) %s/%s for %s, blocked by %s, transaction %s old: %s',
					to_char(clock_timestamp(), 'HH24:MI:SS.MS'), round(extract(epoch from clock_timestamp() - $1::timestamptz)::numeric, 2),
					a.pid, a.application_name, a.state, a.wait_event_type, a.wait_event,
					date_trunc('milliseconds', clock_timestamp() - a.state_change), pg_blocking_pids(a.pid),
					date_trunc('milliseconds', clock_timestamp() - a.xact_start), left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 220))
				from pg_stat_activity a
				where a.datname = current_database() and a.pid <> pg_backend_pid() and (
					(a.state = 'active' and a.wait_event_type in ('Lock', 'LWLock', 'IO', 'IPC', 'BufferPin') and clock_timestamp() - a.state_change > interval '300 milliseconds')
					or a.pid in (select unnest(pg_blocking_pids(b.pid)) from pg_stat_activity b where b.datname = current_database()))
				order by a.pid`, start)
			if err != nil {
				continue
			}
			type sample struct{ Key, Line string }
			got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sample])
			if err != nil {
				continue
			}
			keys := make([]string, len(got))
			for i, s := range got {
				keys[i] = s.Key
			}
			if key := strings.Join(keys, ";"); key != last {
				last = key
				if len(got) == 0 {
					kept = append(kept, fmt.Sprintf("DIAG w +%.2fs no waits", time.Since(start).Seconds()))
				}
				for _, s := range got {
					if len(kept) < 400 {
						kept = append(kept, s.Line)
					}
				}
			}
		}
	}()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, p := range []*dispatchProcess{builds.previous(), builds.current()} {
			if p == nil {
				continue
			}
			n := 0
			for line := range strings.Lines(p.Output.String()) {
				if n < 80 && (strings.Contains(line, "level=ERROR") || strings.Contains(line, "status=500") || strings.Contains(line, "panic") || strings.Contains(line, "SQLSTATE")) {
					t.Logf("DIAG %s: %s", builds.buildName(p), strings.TrimSpace(line))
					n++
				}
			}
		}
	})
	t.Cleanup(func() {
		stopSampling()
		kept := <-sampled
		elapsed := time.Since(start).Round(time.Millisecond)
		if !t.Failed() && elapsed < 15*time.Second {
			return
		}
		t.Logf("DIAG waits sampled over %s, %d lines:\n%s", elapsed, len(kept), strings.Join(kept, "\n"))
		if !t.Failed() {
			t.Errorf("DIAG slow run: %s", elapsed)
		}
	})
}
