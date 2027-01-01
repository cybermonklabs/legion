package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate/sqlstatetest"
)

// removalScript is the migration's by-hand removal script, which case i runs to put the database
// one migration behind, as a database the build before served is.
const removalScript = "packages/envoy/internal/dispatch/store/migrations/20261224022140_embeddings_write_counts.down.sql"

// refuseTheUpdateTrigger makes the database refuse, at the end of its CREATE TRIGGER, the creation
// of the write counts' UPDATE trigger, by an event trigger, so an install attempt fails after it
// created the INSERT trigger.
const refuseTheUpdateTrigger = `
	create function write_counts_refuse_update() returns event_trigger language plpgsql as $$
	begin
	  if exists (select 1 from pg_event_trigger_ddl_commands() c
	             where c.object_identity like 'embeddings_write_counts_update on %') then
	    raise exception 'refused embeddings_write_counts_update';
	  end if;
	end $$;
	create event trigger write_counts_refuse_update on ddl_command_end when tag in ('CREATE TRIGGER')
	  execute function write_counts_refuse_update()`

// dropTheRefusal drops refuseTheUpdateTrigger's event trigger and function.
const dropTheRefusal = `drop event trigger write_counts_refuse_update; drop function write_counts_refuse_update()`

// servingBehindAHolder bounds the boot of a server while another session holds embeddings: a boot
// that waits for that lock, as a migration that creates the triggers does, takes the runner's
// three minutes and fails.
const servingBehindAHolder = 2 * time.Minute

// holdEmbeddings opens a connection of its own to the case's database and takes SHARE UPDATE
// EXCLUSIVE on embeddings in a transaction, the lock a vacuum to prevent wraparound, a manual VACUUM
// or a concurrent index build holds, none of which Postgres cancels for a lock request. It answers
// the release, which commits and closes, once.
func holdEmbeddings(ctx context.Context, c *caseRun) (func() error, error) {
	conn, err := pgx.Connect(ctx, c.dsn)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	if _, err := tx.Exec(ctx, `lock table public.embeddings in share update exclusive mode`); err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	var once sync.Once
	var released error
	return func() error {
		once.Do(func() {
			released = tx.Commit(context.Background())
			_ = conn.Close(context.Background())
		})
		return released
	}, nil
}

// removeTheCounts runs the removal script on the case's database, trying again on its lock
// timeout, at most ten times a second apart: nothing holds embeddings then.
func removeTheCounts(ctx context.Context, c *caseRun) error {
	script, err := os.ReadFile(filepath.Join(c.root, removalScript))
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		conn, err := pgx.Connect(ctx, c.dsn)
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, string(script))
		_ = conn.Close(context.Background())
		if err == nil {
			return nil
		}
		if try == 10 || !strings.Contains(err.Error(), "lock timeout") {
			return fmt.Errorf("run the removal script: %w", err)
		}
		time.Sleep(time.Second)
	}
}

// writerWrite is one write of the writer: its transaction's start, now() as it read it before its
// insert, and a time on the database's clock read after its commit.
type writerWrite struct {
	Started   time.Time `json:"started"`
	Committed time.Time `json:"committed_by"`
}

// writer is a session of the build before: it inserts a comment's row of embeddings in a
// transaction of its own every 100 ms, knowing nothing of the counts, until stopped, and keeps each
// write's start and a clock read after its commit.
type writer struct {
	mu       sync.Mutex
	writes   []writerWrite
	err      error
	stop     chan struct{}
	stopOnce sync.Once
	done     chan struct{}
}

func startWriter(ctx context.Context, c *caseRun) *writer {
	w := &writer{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for n := 1; ; n++ {
			started, err := countedTx(ctx, c.pool, fmt.Sprintf(
				`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-previous-%d', 'a row', 'h')`, n))
			var committed time.Time
			if err == nil {
				committed, err = databaseNow(ctx, c.pool)
			}
			w.mu.Lock()
			if err != nil {
				w.err = err
				w.mu.Unlock()
				return
			}
			w.writes = append(w.writes, writerWrite{started.UTC(), committed.UTC()})
			w.mu.Unlock()
			select {
			case <-w.stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	return w
}

// awaitStartedFrom waits, at most bound, until the writer has committed a write whose transaction
// started at or after at.
func (w *writer) awaitStartedFrom(ctx context.Context, at time.Time, bound time.Duration) error {
	return await(ctx, "a write of the writer that started after the coverage start", bound, func() (bool, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.err != nil {
			return false, w.err
		}
		return slices.ContainsFunc(w.writes, func(write writerWrite) bool { return !write.Started.Before(at) }), nil
	})
}

// finish stops the writer, once however often it is called, and answers its writes, or the error
// of the one that failed.
func (w *writer) finish() ([]writerWrite, error) {
	w.stopOnce.Do(func() { close(w.stop) })
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes, w.err
}

// lockBarrier is a pgx tracer that stops each attempt's first statement locking embeddings until
// need attempts have reached it, then lets them all go at once: both racing attempts have then read
// the catalog before their transaction, and they request the lock together, with all of their
// 500 ms lock_timeout left. A later lock statement passes through. An attempt that waits for the
// others longer than ten seconds goes on, and the barrier records that it timed out. It also counts
// every statement on its pool that ended in duplicate_object, so an attempt that met one and
// retried or swallowed it is still seen.
type lockBarrier struct {
	mu         sync.Mutex
	need       int
	arrived    int
	open       chan struct{}
	timedOut   bool
	duplicates []string
}

func newLockBarrier(need int) *lockBarrier {
	return &lockBarrier{need: need, open: make(chan struct{})}
}

func (b *lockBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(strings.TrimSpace(data.SQL), "lock table public.embeddings") {
		return ctx
	}
	b.mu.Lock()
	select {
	case <-b.open:
		b.mu.Unlock()
		return ctx
	default:
	}
	b.arrived++
	if b.arrived == b.need {
		close(b.open)
	}
	b.mu.Unlock()
	select {
	case <-b.open:
	case <-time.After(10 * time.Second):
		b.mu.Lock()
		b.timedOut = true
		b.mu.Unlock()
	}
	return ctx
}

func (b *lockBarrier) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if duplicateObject(data.Err) {
		b.mu.Lock()
		b.duplicates = append(b.duplicates, data.Err.Error())
		b.mu.Unlock()
	}
}

// dropTheTriggers drops the three write-count triggers on the case's database, where nothing holds
// embeddings and no server runs.
const dropTheTriggers = `drop trigger if exists embeddings_write_counts_insert on public.embeddings;
	drop trigger if exists embeddings_write_counts_update on public.embeddings;
	drop trigger if exists embeddings_write_counts_delete on public.embeddings`

func duplicateObject(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.DuplicateObject) ||
		err != nil && sqlstatetest.InText(err.Error(), pgerrcode.DuplicateObject)
}

// caseI checks the install of the triggers after boot (Verification's case i).
//
// On a database one migration behind, a writer of the build before starts and a session of the
// case holds embeddings; two servers of the build boot behind the holder and serve within
// servingBehindAHolder (i/serves_behind_holder), log refused attempts (i/refused_logged) and
// install nothing while held (i/none_while_held). Once the holder leaves, a server installs them
// and logs so (i/installed_line), and pg_trigger reads the three with one coverage start
// (i/pg_trigger, i/coverage_start). The writer, which wrote throughout, is not counted for a write
// that committed before the coverage start, and is counted for one whose transaction started at or
// after it (i/previous_build), the case waiting for such a write.
//
// The servers are then stopped, so no maintenance pass runs beside the case's own attempts, and the
// triggers dropped. An attempt whose UPDATE trigger the database refuses leaves no trigger and no
// coverage start (i/atomic). Two attempts of the build, the server's own install function, are
// let go at once just before their lock (lockBarrier): each ends in success or already installed,
// with one creator and one coverage start, and three triggers carry it (i/race); none answers
// duplicate_object, none of their statements ended in it, answered or retried (lockBarrier), and
// no server logged one (i/race_duplicate_object).
func caseI(ctx context.Context, c *caseRun) error {
	first, err := c.startServer(ctx, "first", serverReadiness)
	if err != nil {
		return err
	}
	if err := waitForLine(ctx, first, triggersInPlaceLine, triggersInstallBound); err != nil {
		return err
	}
	if err := first.stop(); err != nil {
		return err
	}
	if err := removeTheCounts(ctx, c); err != nil {
		return err
	}
	w := startWriter(ctx, c)
	defer func() { _, _ = w.finish() }()
	release, err := holdEmbeddings(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()

	servers := make([]serverProcess, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, label := range []string{"second", "third"} {
		wg.Go(func() { servers[i], errs[i] = c.startServer(ctx, label, servingBehindAHolder) })
	}
	wg.Wait()
	for i, err := range errs {
		if errors.Is(err, errNotServing) {
			c.fail("i/serves_behind_holder", "server %d did not serve while embeddings was held: %v", i+2, err)
		} else if err != nil {
			return err
		}
	}
	if len(c.failures) > 0 {
		return nil
	}
	logsHold := func(line string) func() (bool, error) {
		return func() (bool, error) {
			for _, process := range servers {
				logged, err := os.ReadFile(process.logPath)
				if err != nil {
					return false, err
				}
				if strings.Contains(string(logged), line) {
					return true, nil
				}
			}
			return false, nil
		}
	}
	if held := await(ctx, "a refused install attempt", triggersInstallBound, logsHold(triggersHeldLine)); held != nil {
		c.fail("i/refused_logged", "no server logged a refused install attempt while embeddings was held: %v", held)
	}
	var triggers int
	if err := c.pool.QueryRow(ctx, `select count(*) from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`).Scan(&triggers); err != nil {
		return err
	}
	if triggers != 0 {
		c.fail("i/none_while_held", "embeddings carries %d write-count triggers while held, want none", triggers)
	}
	if err := release(); err != nil {
		return err
	}
	if installed := await(ctx, "a server's line that the triggers are in place", triggersInstallBound, logsHold(triggersInPlaceLine)); installed != nil {
		c.fail("i/installed_line", "no server logged the triggers in place: %v", installed)
		return nil
	}
	coverage, err := checkTriggers(ctx, c, "i")
	if err != nil {
		return err
	}
	if coverage.IsZero() {
		return nil
	}
	if err := w.awaitStartedFrom(ctx, coverage, time.Minute); err != nil {
		return err
	}
	writes, err := w.finish()
	if err != nil {
		return fmt.Errorf("the writer of the build before: %w", err)
	}
	rows, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	counted := map[time.Time]bool{}
	for _, row := range rows {
		if row.Class == "insert" && row.N == 1 {
			counted[row.At] = true
		}
	}
	before, after := 0, 0
	for _, write := range writes {
		switch {
		case write.Committed.Before(coverage):
			before++
			if counted[write.Started] {
				c.fail("i/previous_build", "the write that committed by %s, before the coverage start %s, is counted", write.Committed.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano))
			}
		case !write.Started.Before(coverage):
			after++
			if !counted[write.Started] {
				c.fail("i/previous_build", "the write whose transaction started at %s, not before the coverage start %s, is not counted", write.Started.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano))
			}
		}
	}
	if before == 0 || after == 0 {
		return fmt.Errorf("the writer of the build before committed %d writes before the coverage start and started %d after it; the case needs both", before, after)
	}

	for _, process := range servers {
		if err := process.stop(); err != nil {
			return err
		}
	}
	duplicates := 0
	for _, process := range servers {
		logged, err := os.ReadFile(process.logPath)
		if err != nil {
			return err
		}
		if sqlstatetest.InText(string(logged), pgerrcode.DuplicateObject) || strings.Contains(string(logged), "already exists") {
			duplicates++
		}
	}
	if duplicates > 0 {
		c.fail("i/race_duplicate_object", "%d servers logged a duplicate trigger", duplicates)
	}
	if _, err := c.pool.Exec(ctx, dropTheTriggers); err != nil {
		return err
	}
	if _, err := c.pool.Exec(ctx, refuseTheUpdateTrigger); err != nil {
		return err
	}
	pool := store.NewPool(c.pool)
	_, created, atomicErr := store.InstallEmbeddingsWriteCountsTriggers(ctx, pool)
	if _, err := c.pool.Exec(ctx, dropTheRefusal); err != nil {
		return err
	}
	var left int
	var start *string
	if err := c.pool.QueryRow(ctx, `select count(*), min(obj_description(oid, 'pg_trigger')) from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`).Scan(&left, &start); err != nil {
		return err
	}
	if atomicErr == nil || created || !strings.Contains(atomicErr.Error(), "refused embeddings_write_counts_update") || left != 0 || start != nil {
		c.fail("i/atomic", "the attempt whose UPDATE trigger was refused answered created %t, %v, and left %d triggers and coverage start %v; want the refusal, no trigger and no coverage start",
			created, atomicErr, left, start)
	}

	if _, err := c.pool.Exec(ctx, dropTheTriggers); err != nil {
		return err
	}
	config, err := pgxpool.ParseConfig(c.dsn)
	if err != nil {
		return err
	}
	barrier := newLockBarrier(2)
	config.ConnConfig.Tracer = barrier
	gated, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return err
	}
	defer gated.Close()
	type attempt struct {
		Start   time.Time `json:"coverage_start"`
		Created bool      `json:"created"`
		Error   string    `json:"error,omitempty"`
	}
	attempts := make([]attempt, 2)
	racePool := store.NewPool(gated)
	for i := range attempts {
		wg.Go(func() {
			at, created, err := store.InstallEmbeddingsWriteCountsTriggers(ctx, racePool)
			attempts[i] = attempt{Start: at, Created: created}
			if err != nil {
				attempts[i].Error = err.Error()
				if duplicateObject(err) {
					c.fail("i/race_duplicate_object", "racing attempt %d ended in duplicate_object: %v", i+1, err)
				}
			}
		})
	}
	wg.Wait()
	if barrier.timedOut {
		return fmt.Errorf("the racing attempts did not both reach the lock within 10 s (attempts %+v)", attempts)
	}
	if len(barrier.duplicates) > 0 {
		c.fail("i/race_duplicate_object", "the racing attempts' statements ended in duplicate_object %d times: %v", len(barrier.duplicates), barrier.duplicates)
	}
	creators := 0
	for i, a := range attempts {
		if a.Error != "" && !sqlstatetest.InText(a.Error, pgerrcode.DuplicateObject) {
			c.fail("i/race", "racing attempt %d ended in %s, want success or already installed", i+1, a.Error)
		}
		if a.Created {
			creators++
		}
	}
	raced, err := checkRaceEnd(ctx, c)
	if err != nil {
		return err
	}
	if creators != 1 || !attempts[0].Start.Equal(attempts[1].Start) || raced.IsZero() || !raced.Equal(attempts[0].Start) {
		c.fail("i/race", "the racing attempts answered %+v and the triggers record %s, want one creator, one coverage start and three triggers carrying it",
			attempts, raced.Format(time.RFC3339Nano))
	}
	return c.record("install", map[string]any{"attempts": attempts, "coverage_start": coverage, "writes_before": before, "writes_after": after,
		"atomic_error": fmt.Sprint(atomicErr), "race_coverage_start": raced})
}

// checkRaceEnd reads the triggers after the race: the coverage start the three carry where all
// three are there with one, and the zero time otherwise.
func checkRaceEnd(ctx context.Context, c *caseRun) (time.Time, error) {
	var names, comments []string
	if err := c.pool.QueryRow(ctx, `select coalesce(array_agg(tgname::text order by tgname), '{}'),
		coalesce(array_agg(coalesce(obj_description(oid, 'pg_trigger'), '') order by tgname), '{}')
		from pg_trigger where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`).Scan(&names, &comments); err != nil {
		return time.Time{}, err
	}
	if len(names) != 3 || slices.ContainsFunc(comments, func(comment string) bool { return comment != comments[0] }) {
		return time.Time{}, nil
	}
	start, err := time.Parse(time.RFC3339Nano, comments[0])
	if err != nil {
		return time.Time{}, nil
	}
	return start.UTC(), nil
}

// caseG checks the rollback under a held lock (Verification's case g): with the triggers in place
// and embeddings held, stopping the server of the build, as a rollback to the build before does,
// ends within the server's stop (g/rollback_ends) and leaves the triggers, the function and the
// table in place (g/left_in_place); the build rolled back to writes embeddings, an insert, an update
// that replaces a vector and a delete, within two seconds (g/previous_build_writes), and each is
// counted (g/counted).
func caseG(ctx context.Context, c *caseRun) error {
	server, err := c.startServer(ctx, "server", serverReadiness)
	if err != nil {
		return err
	}
	if err := waitForLine(ctx, server, triggersInPlaceLine, triggersInstallBound); err != nil {
		return err
	}
	if err := seed(ctx, c); err != nil {
		return err
	}
	release, err := holdEmbeddings(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	stopped := make(chan error, 1)
	go func() { stopped <- server.stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			c.fail("g/rollback_ends", "stopping the server under the held lock failed: %v", err)
		}
	case <-time.After(90 * time.Second):
		c.fail("g/rollback_ends", "stopping the server under the held lock did not end within 90 s")
	}
	var triggers int
	var function, table *string
	if err := c.pool.QueryRow(ctx, `select
		(select count(*) from pg_trigger where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'),
		to_regprocedure('public.embeddings_write_counts_append()')::text, to_regclass('public.embeddings_write_counts')::text`).Scan(&triggers, &function, &table); err != nil {
		return err
	}
	if triggers != 3 || function == nil || table == nil {
		c.fail("g/left_in_place", "after the rollback embeddings carries %d write-count triggers, the function is %v and the table %v; want all in place", triggers, function, table)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	started, err := countedTx(writeCtx, c.pool,
		`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-rolled-back', 'a row', 'h')`,
		`update embeddings set embedding = `+vector("0.03")+` where kind = 'comment' and id = 'wc-vector'`,
		`delete from embeddings where kind = 'comment' and id = 'wc-delete'`)
	if err != nil {
		c.fail("g/previous_build_writes", "the build rolled back to could not write embeddings under the held lock within 2 s: %v", err)
		return nil
	}
	rows, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	got := map[string]int64{}
	for _, row := range rows {
		if row.At.Equal(started.UTC()) {
			got[row.Class] += row.N
		}
	}
	if want := map[string]int64{"insert": 1, "update_vector": 1, "delete": 1}; !mapsEqual(got, want) {
		c.fail("g/counted", "the rolled-back build's writes counted %v, want %v", got, want)
	}
	return c.record("rollback", map[string]any{"triggers": triggers, "counted": got})
}

// mapsEqual reports whether two class counts hold the same classes and counts.
func mapsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
