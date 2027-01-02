//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	proofTable = `select coalesce(to_regclass('public.comment_thread_follows')::text, 'no table') || ', ' ||
		(select count(*) from key_fills where table_name = 'comment_thread_follows') || ' rows in key_fills'`
	proofGone  = "no table, 0 rows in key_fills"
	proofAgain = `update key_fills set next_block = 0, stale = 0, done_at = null`
	// The previous build stops at a table of the older search upkeep that is gone, with and without this change.
	proofUpkeep = ` where table_name not in ('embedding_issue_sources', 'search_coverage_issues')`
)

func TestProofThreadFollowsGoWhileTheFillStandsBeforeTheComments(t *testing.T) {
	proveTheDrop(t, "artifacts")
}

func TestProofThreadFollowsGoWhileTheFillStandsAtTheComments(t *testing.T) {
	proveTheDrop(t, "comments")
}

func TestProofThreadFollowsGoWhileTheFillStandsBelowTheComments(t *testing.T) {
	proveTheDrop(t, "comment_mentions")
}

func TestProofThreadFollowsGoWhileTheFillStandsAfterTheComments(t *testing.T) {
	proveTheDrop(t, "delivery_intents")
}

// The previous build is the one just before this change: the program writes the links, and the table has left the key fill.
func proveTheDrop(t *testing.T, held string) {
	ctx := testwait.Context(t)
	b := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	migrateSQL(t, b.database, `update key_fill_control set paused = true, stopped_because = null`)
	migrateSQL(t, b.database, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0 where started_at is not null and done_at is distinct from started_at`)
	if before := migrateRead[string](t, b.database, proofTable); before != "comment_thread_follows, 1 rows in key_fills" {
		t.Fatalf("before the migration the database has %s, want the table and its ended step", before)
	}
	older := b.startPrevious(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"})
	world := newThreadFollowWorld(t, b, older)
	elsewhere := uniqueProjectKey(t, "TFE")
	older.createProject(t, elsewhere, "Another project")
	if err := pgx.BeginFunc(ctx, b.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{`set local session_replication_role = replica`,
			`update comments set project_key = null, target_project_keys = null`} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`create function proof_hold() returns trigger language plpgsql as $$ begin
					if coalesce(current_setting('dispatch.key_fill', true), '') <> '' then perform pg_advisory_xact_lock_shared(20270102); end if;
					return new; end $$`,
		`create trigger proof_hold before update on key_fills for each row
					when (new.table_name = '` + held + `' and old.started_at is not null) execute function proof_hold()`,
	} {
		migrateSQL(t, b.database, statement)
	}
	hold, err := b.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if _, err := hold.Exec(ctx, `select pg_advisory_lock(20270102)`); err != nil {
		t.Fatal(err)
	}
	migrateSQL(t, b.database, `update key_fill_control set duty = 1, wal_bytes_per_second = $1, paused = false`, int64(1)<<40)
	where := func() string {
		return migrateRead[string](t, b.database, `select 'paused ' || paused || ', stopped because "' || coalesce(stopped_because, '') || '"' from key_fill_control`) +
			", open: " + migrateRead[string](t, b.database, `select coalesce(string_agg(table_name || case when started_at is null then '' else '*' end, ', ' order by table_name), '') from key_fills where done_at is null`)
	}
	testwait.Until(t, "a batch of the key fill of the "+b.previousName()+" to wait at "+held, func() (string, bool) {
		return where(), migrateRead[bool](t, b.database, `select exists (select from pg_locks where locktype = 'advisory' and not granted and objid = 20270102)`)
	})
	t.Logf("before the migration: %s", where())
	t.Logf("the waiting batch holds on comments: %s", migrateRead[string](t, b.database, `select coalesce(string_agg(distinct held.mode, ', '), 'nothing')
				from pg_locks held where held.relation = 'comments'::regclass and held.pid in (select pid from pg_locks where locktype = 'advisory' and not granted and objid = 20270102)`))

	load, saves := world.startLoad(t, older), startProofSaves(t, world, older)
	load.runs(t, "the previous build, whose fill stands at "+held)
	saves.report(t, "before the migration")
	began := testwait.Now()
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil)
	beside := false
	for testwait.Now().Sub(began) < 4*time.Second && !beside {
		beside = migrateRead[string](t, b.database, proofTable) == proofGone
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("the table went while the batch waited: %t, %s after the start of the migrate step", beside, testwait.Now().Sub(began))
	load.report(t, "the previous build while the batch waits and the migration runs")
	saves.report(t, "while the batch waits and the migration runs")
	if !migrateRead[bool](t, b.database, `select exists (select from key_fills where started_at is not null and done_at is null)`) {
		t.Errorf("no step of the key fill is open, so the migration did not run beside a fill under way")
	}
	if _, err := hold.Exec(ctx, `select pg_advisory_unlock(20270102)`); err != nil {
		t.Fatal(err)
	}
	finishLaneMigrate(t, step, 0)
	t.Logf("the migrate step took %s", testwait.Now().Sub(began))
	load.report(t, "the previous build through the rest of the migration")
	saves.report(t, "through the rest of the migration")
	if now := migrateRead[string](t, b.database, proofTable); now != proofGone {
		t.Errorf("after the migration the database has %s, want %s", now, proofGone)
	}
	load.runs(t, "the previous build after the migration")
	requireFillEnds := func(when string) {
		t.Helper()
		testwait.Until(t, "the key fill to end every step "+when, func() (string, bool) {
			return where(), migrateRead[bool](t, b.database, `select bool_and(done_at is not null) from key_fills where table_name <> 'moved_post_writers'`)
		})
		if stopped := migrateRead[string](t, b.database, `select coalesce(stopped_because, '') from key_fill_control`); stopped != "" {
			t.Errorf("%s the key fill stopped itself: %s", when, stopped)
		}
		if without := migrateRead[int64](t, b.database, `select count(*) from comments where project_key is null`); without != 0 {
			t.Errorf("%s the fill left %d comments without a project", when, without)
		}
		if now := migrateRead[string](t, b.database, proofTable); now != proofGone {
			t.Errorf("%s the database has %s, want %s", when, now, proofGone)
		}
	}
	requireFillEnds("after the migration")
	current := b.startCurrent(t, nil)
	load.sessions.Store(int64(len(world.sessions)))
	load.servers.Store(&[]*dispatchProcess{older, current})
	load.runs(t, "both builds")
	saves.finish(t)
	load.finish(t)
	world.requireLinks(t, "after the load")
	world.requireSameAnswers(t, older, current)

	moved := world.threads[1]
	migrateSQL(t, b.database, `update artifacts set project_key = $2 where id = (select artifact_id from comments where id::text = $1)`, moved, elsewhere)
	if now := migrateRead[string](t, b.database, `select project_key from comments where id::text = $1`, moved); now != elsewhere {
		t.Errorf("after the move the comment holds the project %s, want %s", now, elsewhere)
	}
	for at, writer := range []*dispatchProcess{older, current} {
		session := fmt.Sprintf("session-after-the-move-%d", at)
		for _, turn := range []struct {
			method  string
			follows bool
		}{{http.MethodPut, true}, {http.MethodDelete, false}, {http.MethodPut, true}} {
			world.follow(t, writer, turn.method, moved, session)
			for _, reader := range []*dispatchProcess{older, current} {
				if held := world.follows(t, reader, moved, session); held != turn.follows {
					t.Errorf("after %s on the %s, the %s lists %s: %t, want %t", turn.method, b.buildName(writer), b.buildName(reader), session, held, turn.follows)
				}
			}
		}
	}
	world.requireLinks(t, "at the end")

	stop(t, older, current)
	migrateSQL(t, b.database, proofAgain+proofUpkeep)
	older = b.startPrevious(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"})
	requireFillEnds("once the " + b.previousName() + " starts again behind the statement of the restore")
	stop(t, older)
	migrateSQL(t, b.database, proofAgain)
	b.startCurrent(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"})
	requireFillEnds("once the " + b.currentName() + " starts behind the statement of the restore")
}

type proofSaves struct {
	mu       sync.Mutex
	count    int
	longest  time.Duration
	failures []string
	stop     context.CancelFunc
	running  sync.WaitGroup
}

func startProofSaves(t *testing.T, world *threadFollowWorld, p *dispatchProcess) *proofSaves {
	t.Helper()
	saves := &proofSaves{}
	ctx, stop := context.WithCancel(testwait.Context(t))
	saves.stop = stop
	saves.running.Go(func() {
		for ctx.Err() == nil {
			began := testwait.Now()
			answer, err := p.trySend(http.MethodPost, "/api/v1/issues/"+world.issue+"/comments", `{"body":"Saved beside the migration."}`, asUser(dispatchTestLogin))
			saves.mu.Lock()
			saves.count++
			saves.longest = max(saves.longest, testwait.Now().Sub(began))
			if err != nil || answer.status != http.StatusCreated {
				saves.failures = append(saves.failures, fmt.Sprintf("%v %s", err, answer))
			}
			saves.mu.Unlock()
		}
	})
	t.Cleanup(func() { stop(); saves.running.Wait() })
	return saves
}

func (s *proofSaves) report(t *testing.T, on string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Logf("%s: %d saves of a comment, the longest %s", on, s.count, s.longest)
	if s.longest > longestThreadCommand {
		t.Errorf("%s: the longest save took %s, want at most %s", on, s.longest, longestThreadCommand)
	}
	s.count, s.longest = 0, 0
}

func (s *proofSaves) finish(t *testing.T) {
	t.Helper()
	s.stop()
	s.running.Wait()
	s.report(t, "the last saves")
	if len(s.failures) > 0 {
		t.Errorf("%d saves failed:\n%s", len(s.failures), strings.Join(s.failures[:min(len(s.failures), 5)], "\n"))
	}
}
