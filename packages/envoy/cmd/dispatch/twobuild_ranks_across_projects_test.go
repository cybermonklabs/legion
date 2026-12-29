//go:build twobuild && testhooks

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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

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

func requireNoEarlierRankLockOrder(t *testing.T, ctx context.Context, database *store.Store, why string) {
	t.Helper()
	if earlier, err := processes.EarlierRankLockOrder(ctx, database.Pool); err != nil || earlier {
		t.Fatalf("a live process with no rank lock order %s: %t (%v); want none", why, earlier, err)
	}
}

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

func rankAcrossWaiter(t *testing.T, ctx context.Context, database *store.Store, what string, answer <-chan httpAnswer, waits func(pid uint32) bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case early := <-answer:
			t.Fatalf("%s: the write answered before it waited there: %s", what, early)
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
		return slices.ContainsFunc(pids, waits)
	})
}

func rankAcrossWaitsForOwner(t *testing.T, ctx context.Context, database *store.Store, pid uint32, owner store.Owner) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select from pg_locks where pid = $1 and not granted
		and locktype = 'advisory' and mode = 'ExclusiveLock' and objsubid = 2
		and classid::bigint = $2 and objid = (hashtext($3)::bigint & 4294967295)::oid
	)`, pid, store.OwnerLockNamespace, owner.LockKey()).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func rankAcrossWaitsForBackend(t *testing.T, ctx context.Context, database *store.Store, pid, holder uint32) bool {
	t.Helper()
	var waits bool
	if err := database.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, pid, holder).Scan(&waits); err != nil {
		t.Fatal(err)
	}
	return waits
}

func failOnDeadlockLogged(t *testing.T, builds *twoBuilds, beside ...*dispatchProcess) {
	t.Helper()
	t.Cleanup(func() {
		for _, p := range append([]*dispatchProcess{builds.previous(), builds.current()}, beside...) {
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

func TestTwoEqualMovesOfThisBuildWhoseRunsCrossTwoProjectsBothFinish(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	beside := builds.startNamed(t, false, currentApplication)
	failOnDeadlockLogged(t, builds, beside)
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
	var holding uint32
	rankAcrossWaiter(t, ctx, database, "the equal move of "+m1+" to wait for its owner lock", first, func(pid uint32) bool {
		holding = pid
		return rankAcrossWaitsForOwner(t, ctx, database, pid, store.IssueOwner(m1))
	})
	second := crossBuildWrite{beside, http.MethodPatch, "/api/v1/issues/" + m2, fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, q2, p2)}.send()
	moves := []struct {
		issue  string
		answer <-chan httpAnswer
	}{{m1, first}, {m2, second}}
	rankAcrossWaiter(t, ctx, database, "the equal move of "+m2+" to wait for the other's board ranks", second, func(pid uint32) bool {
		return rankAcrossWaitsForBackend(t, ctx, database, pid, holding)
	})
	releaseRankAcrossHolder(t, ctx, holder)

	for _, move := range moves {
		if answer := awaitAnswer(t, move.answer, "the equal move of "+move.issue); answer.status != http.StatusOK {
			t.Errorf("the equal move of %s answered %s; want exactly %d", move.issue, answer, http.StatusOK)
		}
	}
	if order, want := rankAcrossOrder(t, ctx, database, board...), []string{p1, m1, q1, q2, m2, p2}; !slices.Equal(order, want) {
		t.Errorf("the one order after both moves is %v; want %v, each moved issue directly between its neighbours and every other issue in its place", order, want)
	}
	requireRankAcrossEvents(t, ctx, database, since, board, map[string]string{m1: "", q1: m1, m2: "", p2: m2})
}
