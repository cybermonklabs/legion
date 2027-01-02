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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	proofMigration = 20270102032640
	proofStep      = `select coalesce(started_at::text, 'never') || ' ' || coalesce(done_at::text, 'open') from key_fills where table_name = 'comment_thread_follows'`
	proofHeld      = "session-of-the-held-row"
	proofStayed    = "session-before-the-move"
	proofNew       = "session-after-the-move"
)

func TestProofAnEarlierServerFillsWhileThreadFollowsLeaveTheKeyFill(t *testing.T) {
	for _, position := range []struct{ name, held, reached string }{
		{"before the table", `new.table_name = 'artifacts'`,
			`select exists (select from key_fills where table_name = 'artifacts' and started_at is not null and done_at is null)
				and exists (select from key_fills where table_name = 'comment_thread_follows' and started_at is null)`},
		{"at the table", `new.table_name = 'comment_thread_follows'`,
			`select exists (select from key_fills where table_name = 'comment_thread_follows' and started_at is not null and done_at is null)`},
		{"after the table", `new.table_name not in ('comment_thread_follows', 'session_titles')
			and exists (select from key_fills where table_name = 'comment_thread_follows' and done_at is not null)`,
			`select exists (select from key_fills where table_name = 'comment_thread_follows' and done_at > started_at)
				and exists (select from key_fills where table_name not in ('comment_thread_follows', 'session_titles') and started_at is not null and done_at is null)`},
	} {
		t.Run(position.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			b := newTwoBuildsOnThePreviousSchema(t)
			dispatchSlots.reserve(t, 1)
			migrateSQL(t, b.database, `update key_fill_control set paused = true, stopped_because = null`)
			migrateSQL(t, b.database, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0 where started_at is not null and done_at is distinct from started_at`)
			older := b.startPrevious(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"})
			world := newThreadFollowWorld(t, b, older)
			for _, session := range []string{proofHeld, proofStayed} {
				world.follow(t, older, http.MethodPut, world.threads[1], session)
			}
			elsewhere := uniqueProjectKey(t, "TFE")
			older.createProject(t, elsewhere, "Another project")
			if err := storetest.MigrateThrough(ctx, b.database, storetest.MigrationBefore(t, proofMigration)); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(ctx, b.database.Pool, func(tx pgx.Tx) error {
				for _, statement := range []string{`set local session_replication_role = replica`,
					`update comments set project_key = null, target_project_keys = null`,
					`update comment_thread_follows set project_key = null, target_project_keys = null`} {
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
					if coalesce(current_setting('dispatch.key_fill', true), '') <> '' and ` + position.held + ` then perform pg_advisory_xact_lock_shared(20270102); end if;
					return new; end $$`,
				`create trigger proof_hold before update on key_fills for each row
					when (old.started_at is not null) execute function proof_hold()`,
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
					", our step: " + migrateRead[string](t, b.database, `select coalesce((`+proofStep+`), 'no row')`) +
					", open: " + migrateRead[string](t, b.database, `select coalesce(string_agg(table_name || case when started_at is null then '' else '*' end, ', ' order by table_name), '') from key_fills where done_at is null`)
			}
			testwait.Until(t, "the key fill of the "+b.previousName()+" to stand "+position.name, func() (string, bool) {
				return where(), migrateRead[bool](t, b.database, position.reached)
			})
			t.Logf("before the migration: %s", where())
			earlierStep := migrateRead[string](t, b.database, proofStep)

			waits := startProofWaits(t, b.database)
			load := world.startLoad(t, older)
			saves := startProofSaves(t, world, older)
			load.runs(t, "the previous build, whose fill stands "+position.name)
			saves.report(t, "before the migration")
			began := testwait.Now()
			b.migrateLane(t, b.executable)
			t.Logf("the migrate step took %s", testwait.Now().Sub(began))
			waits.report(t, "up to the end of the migration")
			load.report(t, "the previous build through the migration")
			saves.report(t, "through the migration")
			step := migrateRead[string](t, b.database, proofStep)
			t.Logf("after the migration: %s", where())
			if strings.Contains(step, "never") || strings.Contains(step, "open") {
				t.Errorf("after the migration our step reads %s, want both times", step)
			}
			if position.name == "after the table" && step != earlierStep {
				t.Errorf("after the migration our step reads %s, want %s as the fill left it", step, earlierStep)
			}
			if !migrateRead[bool](t, b.database, `select exists (select from key_fills where started_at is not null and done_at is null)`) {
				t.Errorf("no step of the key fill is open after the migration, so it did not run beside a fill under way")
			}
			load.sessions.Store(int64(len(world.sessions)))
			load.runs(t, "the previous build after the migration")
			waits.report(t, "after the migration")
			if _, err := hold.Exec(ctx, `select pg_advisory_unlock(20270102)`); err != nil {
				t.Fatal(err)
			}
			load.runs(t, "the previous build while its fill goes on")
			load.finish(t)
			saves.finish(t)
			waits.report(t, "while the fill goes on")
			waits.stop()
			world.requireLinks(t, "after the load")
			testwait.Until(t, "the key fill of the "+b.previousName()+" to end every step but agreements, which only a newer server has", func() (string, bool) {
				return where(), migrateRead[string](t, b.database, `select coalesce(string_agg(table_name, ', '), '') from key_fills where done_at is null`) == "agreements"
			})
			t.Logf("at the end of the fill: %s", where())
			if now := migrateRead[string](t, b.database, proofStep); now != step {
				t.Errorf("at the end of the fill our step reads %s, want %s as the migration left it", now, step)
			}
			if stopped := migrateRead[string](t, b.database, `select coalesce(stopped_because, '') from key_fill_control`); stopped != "" {
				t.Errorf("the key fill stopped itself: %s", stopped)
			}
			if without := migrateRead[int64](t, b.database, `select count(*) from comments where project_key is null`); without != 0 {
				t.Errorf("the fill left %d comments without a project", without)
			}

			moved := world.threads[1]
			home := migrateRead[string](t, b.database, `select project_key from comments where id::text = $1 and artifact_id is not null`, moved)
			projects := func(session string) string {
				return migrateRead[string](t, b.database, `select (select coalesce(project_key, 'none') from comment_thread_follows where comment_id::text = $1 and session_id = $2)
					|| ', link ' || (select coalesce(link.project_key, 'none') || ' ' || link.asserted || case when (stored.follows, stored.since) = (link.asserted, link.at) then '' else ' unlike the row' end
						from graph_tuples link, comment_thread_follows stored where link.from_kind = 'comment' and link.from_id = $1 and link.kind = 'followed_by' and link.to_id = $2
						and stored.comment_id::text = $1 and stored.session_id = $2 order by link.seq desc limit 1)`,
					moved, session)
			}
			filled := home
			if position.name != "after the table" && projects(proofStayed) == "none, link none true" {
				filled = "none"
			}
			if got, want := projects(proofStayed), filled+", link none true"; got != want {
				t.Errorf("before the move the row and the newest link read %q, want %q", got, want)
			}
			t.Logf("before the move the row that the fill found without a project reads %q", projects(proofStayed))
			migrateSQL(t, b.database, `update artifacts set project_key = $2 where id = (select artifact_id from comments where id::text = $1)`, moved, elsewhere)
			if now := migrateRead[string](t, b.database, `select project_key from comments where id::text = $1`, moved); now != elsewhere {
				t.Fatalf("after the move the comment holds the project %s, want %s", now, elsewhere)
			}
			for _, turn := range []struct {
				method  string
				follows bool
			}{{http.MethodDelete, false}, {http.MethodPut, true}, {http.MethodDelete, false}} {
				for session, row := range map[string]string{proofStayed: filled, proofNew: elsewhere} {
					world.follow(t, older, turn.method, moved, session)
					if held := world.follows(t, older, moved, session); held != turn.follows {
						t.Errorf("after %s the %s lists %s: %t, want %t", turn.method, b.previousName(), session, held, turn.follows)
					}
					got, want := projects(session), fmt.Sprintf("%s, link none %t", row, turn.follows)
					if filled == "none" && session == proofStayed && got == fmt.Sprintf("%s, link none %t", elsewhere, turn.follows) {
						want = got
					}
					if got != want {
						t.Errorf("after %s of %s in the moved thread the row and the newest link read %q, want %q", turn.method, session, got, want)
					} else {
						t.Logf("after %s of %s in the thread that moved from %s: the row and the newest link read %q", turn.method, session, home, got)
					}
				}
			}
			world.requireLinks(t, "at the end")
		})
	}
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
		for turn := 0; ctx.Err() == nil; turn++ {
			began := testwait.Now()
			answer, err := p.trySend(http.MethodPost, "/api/v1/issues/"+world.issue+"/comments", `{"body":"Saved beside the fill."}`, asUser(dispatchTestLogin))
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

type proofWaits struct {
	mu      sync.Mutex
	seen    map[string]time.Duration
	samples int
	longest time.Duration
	stop    func()
}

func startProofWaits(t *testing.T, database *store.Store) *proofWaits {
	t.Helper()
	waits := &proofWaits{seen: map[string]time.Duration{}}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var running sync.WaitGroup
	waits.stop = func() { cancel(); running.Wait() }
	running.Go(func() {
		last := testwait.Now()
		for ctx.Err() == nil {
			rows, err := database.Pool.Query(ctx, `select s.pid, extract(epoch from clock_timestamp() - s.query_start)::float8,
				format('%s/%s blocked by [%s] %s', coalesce(s.wait_event_type, 'no wait'), coalesce(s.wait_event, '-'),
					(select coalesce(string_agg(b.pid || ' ' || b.state || ': ' || left(regexp_replace(b.query, '\s+', ' ', 'g'), 160), '; '), '')
						from pg_stat_activity b where b.pid = any(pg_blocking_pids(s.pid))), left(regexp_replace(s.query, '\s+', ' ', 'g'), 200))
				from pg_stat_activity s where s.datname = current_database() and s.state = 'active' and s.pid <> pg_backend_pid()
					and s.query_start < clock_timestamp() - interval '500 milliseconds'`)
			if err != nil {
				return
			}
			type wait struct {
				PID     int32
				Seconds float64
				What    string
			}
			found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wait])
			if err != nil {
				return
			}
			now := testwait.Now()
			waits.mu.Lock()
			waits.samples++
			waits.longest = max(waits.longest, now.Sub(last))
			for _, w := range found {
				key := fmt.Sprintf("pid %d %s", w.PID, w.What)
				waits.seen[key] = max(waits.seen[key], time.Duration(w.Seconds*float64(time.Second)))
			}
			waits.mu.Unlock()
			last = now
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
	t.Cleanup(waits.stop)
	return waits
}

func (w *proofWaits) report(t *testing.T, on string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Logf("%s: %d samples of pg_stat_activity, at most %s apart; statements over 500 ms: %d", on, w.samples, w.longest, len(w.seen))
	for key, longest := range w.seen {
		t.Logf("  %s for %s", longest.Round(time.Millisecond), key)
	}
	w.seen, w.samples, w.longest = map[string]time.Duration{}, 0, 0
}
