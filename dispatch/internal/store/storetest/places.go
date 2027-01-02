//go:build testhooks

package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// FullPlaces is how many writes of one process may stand in line in Postgres (store.TurnLimits.Places).
const FullPlaces = 8

// RequireWaitBesideFullPlaces takes the locks of FullPlaces new issues of repo, and those of hold, in
// another pool, as another process does. It starts one write of first for each of these issues, with
// a number from 1. Each stands in line for its issue with a connection, so together they fill the
// places a process has for such writes. Then it starts the writes of later. It fails t unless all of
// these wait in memory while the pool uses no more connections than first does. Once the locks are
// free, each write must end without an error.
func RequireWaitBesideFullPlaces(t testing.TB, database *store.Store, repo string, hold func(ctx context.Context, tx pgx.Tx) error, first func(ctx context.Context, pool *store.Pool, number int, issue string) error, later func(pool *store.Pool) []func(ctx context.Context) error) {
	t.Helper()
	issues := SeedIssues(t, database.Pool, "BUSY", repo, FullPlaces)
	owners := make([]store.Owner, len(issues))
	for index, issue := range issues {
		owners[index] = store.IssueOwner(issue)
	}
	const application = "writers-beside-full-places"
	pool := Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 24
		config.ConnConfig.RuntimeParams["application_name"] = application
	}).Pool
	limits := pool.TurnLimits()
	limits.GiveWay, limits.Round, limits.Partial, limits.Hold = -1, time.Hour, time.Hour, time.Hour
	pool.SetTurnLimitsForTest(limits)
	if limits.Places != FullPlaces {
		t.Fatalf("a process has %d places, want FullPlaces to say so", limits.Places)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other process's transaction: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := errors.Join(store.LockOwners(ctx, holder, owners...), hold(ctx, holder)); err != nil {
		t.Fatalf("take the locks in the other process: %v", err)
	}
	ended := make(chan error)
	start := func(writes []func(ctx context.Context) error) int {
		for _, write := range writes {
			go func() {
				select {
				case ended <- write(ctx):
				case <-ctx.Done():
				}
			}()
		}
		return len(writes)
	}
	require := func(what string, places, inMemory int) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			select {
			case err := <-ended:
				t.Fatalf("a write ended while another process had its lock: %v", err)
			default:
			}
			standing, err := LockWaitersFrom(testwait.ReadingContext(t), holder, application)
			if err != nil {
				t.Fatal(err)
			}
			waiting, connections := pool.WritersInMemoryForTest(), int(pool.Stat().AcquiredConns())
			return fmt.Sprintf("%d writes stand in line, %d wait in memory, and the pool uses %d connections", standing, waiting, connections),
				standing == places && connections == places && waiting == inMemory
		})
	}
	busy := make([]func(ctx context.Context) error, len(issues))
	for index, issue := range issues {
		busy[index] = func(ctx context.Context) error { return first(ctx, pool, index+1, issue) }
	}
	places := start(busy)
	require("the first writes to stand in line, and to use every place", places, 0)
	waiting := start(later(pool))
	require("the later writes to wait in memory with no connection", places, waiting)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("give the locks back in the other process: %v", err)
	}
	var failed error
	for range places + waiting {
		failed = errors.Join(failed, testwait.Receive(t, "each write to end once the locks are free", ended))
	}
	if failed != nil {
		t.Fatal(failed)
	}
}

// SeedIssues stores count issues of project, whose repository is repo, and answers their keys.
func SeedIssues(t testing.TB, pool *store.Pool, project, repo string, count int) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', lower($2))
		on conflict (key) do nothing`, project, repo); err != nil {
		t.Fatalf("seed the project %s: %v", project, err)
	}
	keys := make([]string, count)
	for index := range keys {
		keys[index] = fmt.Sprintf("%s-%d", project, index+1)
		if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)`, keys[index], project, index+1); err != nil {
			t.Fatalf("seed the issue %s: %v", keys[index], err)
		}
	}
	return keys
}

// AnswerAfterWait is what write answers after it waited in memory for the locks that hold took in
// database's own process, while change ran in another process. A change that needs one of these
// locks gets it before write does.
func AnswerAfterWait[T any](t testing.TB, database *store.Store, hold func(ctx context.Context, tx pgx.Tx) error, write func() T, change func(other *store.Store) error) T {
	t.Helper()
	const elsewhere = "the process of the change"
	other := Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = elsewhere
	})
	limits := other.Pool.TurnLimits()
	limits.GiveWay = 0
	other.Pool.SetTurnLimitsForTest(limits)

	holder, err := database.Pool.BeginInTurn(testwait.Context(t), hold)
	if err != nil {
		t.Fatalf("take the locks that the write waits for: %v", err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	answered := make(chan T, 1)
	go func() { answered <- write() }()
	if answer, early := AwaitWriterInMemory(t, database, "the write", answered); early {
		t.Fatalf("the write answered %+v while its lock was held", answer)
	}

	changed, ended := make(chan error, 1), false
	go func() { changed <- change(other) }()
	testwait.Until(t, "the change to end, or to stand in Postgres's line", func() (stands, done bool) {
		select {
		case err = <-changed:
			ended = true
			return false, true
		default:
		}
		if err := database.Pool.QueryRow(testwait.ReadingContext(t), `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1 and wait_event_type = 'Lock')`, elsewhere).Scan(&stands); err != nil {
			t.Fatalf("read whether the change waits at a lock: %v", err)
		}
		return stands, stands
	})
	release()
	answer := testwait.Receive(t, "the write to answer once its lock is free", answered)
	if !ended {
		err = testwait.Receive(t, "the change to end once its lock is free", changed)
	}
	if err != nil {
		t.Fatalf("the change during the wait: %v", err)
	}
	return answer
}
