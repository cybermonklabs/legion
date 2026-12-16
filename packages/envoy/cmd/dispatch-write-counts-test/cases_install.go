package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removalScript is the migration's by-hand removal script, which case i runs to put the database
// one migration behind, as a database the build before served is.
const removalScript = "packages/envoy/internal/dispatch/store/migrations/20261216191120_embeddings_write_counts.down.sql"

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
		conn.Close(context.Background())
		return nil, err
	}
	if _, err := tx.Exec(ctx, `lock table public.embeddings in share update exclusive mode`); err != nil {
		conn.Close(context.Background())
		return nil, err
	}
	var once sync.Once
	var released error
	return func() error {
		once.Do(func() {
			released = tx.Commit(context.Background())
			conn.Close(context.Background())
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
		conn.Close(context.Background())
		if err == nil {
			return nil
		}
		if try == 10 || !strings.Contains(err.Error(), "lock timeout") {
			return fmt.Errorf("run the removal script: %w", err)
		}
		time.Sleep(time.Second)
	}
}

// writer is a session of the build before: it inserts a comment's row of embeddings in a
// transaction of its own every 300 ms, reading each transaction's start, knowing nothing of the
// counts, until stopped.
type writer struct {
	mu       sync.Mutex
	starts   []time.Time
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
			w.mu.Lock()
			if err != nil {
				w.err = err
				w.mu.Unlock()
				return
			}
			w.starts = append(w.starts, started)
			w.mu.Unlock()
			select {
			case <-w.stop:
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	}()
	return w
}

// finish stops the writer, once however often it is called, and answers the starts of its writes,
// or the error of the one that failed.
func (w *writer) finish() ([]time.Time, error) {
	w.stopOnce.Do(func() { close(w.stop) })
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.starts, w.err
}

// caseI checks the install of the triggers after boot (Verification's case i): a server boots on a
// database one migration behind while another session holds embeddings, serves within
// servingBehindAHolder (i/serves_behind_holder), logs its refused attempts (i/refused_logged), and
// installs nothing while held (i/none_while_held); an attempt that fails after it created one
// trigger leaves none and no coverage start (i/atomic); two attempts of the build under test that
// race, the server's own install attempt run twice at once through a barrier, since the maintenance
// lease runs one server's attempt at a time, each end in success or already installed, with one
// creator, three triggers and one coverage start (i/race); a server logs the triggers in place
// (i/installed_line), pg_trigger reads the three with that coverage start (i/pg_trigger,
// i/coverage_start); and a writer of the build before, writing throughout, is counted from the
// coverage start on and not before (i/previous_build).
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
	release, err := holdEmbeddings(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()

	// Two servers of the build under test boot behind the holder.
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
	w := startWriter(ctx, c)
	defer func() { _, _ = w.finish() }()
	held := await(ctx, "a refused install attempt", triggersInstallBound, func() (bool, error) {
		for _, process := range servers {
			logged, err := os.ReadFile(process.logPath)
			if err != nil {
				return false, err
			}
			if strings.Contains(string(logged), triggersHeldLine) {
				return true, nil
			}
		}
		return false, nil
	})
	if held != nil {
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

	// Right after a pass a holder refused, the next is a minute away. The refusal is in place before
	// the holder leaves, so a server's pass in between fails as the driver's attempt does.
	if _, err := c.pool.Exec(ctx, refuseTheUpdateTrigger); err != nil {
		return err
	}
	if err := release(); err != nil {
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

	type attempt struct {
		Start   time.Time `json:"coverage_start"`
		Created bool      `json:"created"`
		Error   string    `json:"error,omitempty"`
	}
	attempts := make([]attempt, 2)
	barrier := make(chan struct{})
	// The two attempts meet inside the install's lock wait: a holder of embeddings keeps both waiting
	// on their LOCK TABLE, past their read of the catalog before the transaction, until the driver
	// sees both waiting and lets the holder go; the first then installs, and the second waits for
	// its commit, well within its 500 ms.
	raceRelease, err := holdEmbeddings(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = raceRelease() }()
	for i := range attempts {
		wg.Go(func() {
			<-barrier
			at, created, err := store.InstallEmbeddingsWriteCountsTriggers(ctx, pool)
			attempts[i] = attempt{Start: at, Created: created}
			if err != nil {
				attempts[i].Error = err.Error()
			}
		})
	}
	close(barrier)
	waiting, deadline := 0, time.Now().Add(400*time.Millisecond)
	for waiting < 2 && time.Now().Before(deadline) {
		if err := c.pool.QueryRow(ctx, `select count(*) from pg_locks
			where relation = 'public.embeddings'::regclass and mode = 'ShareRowExclusiveLock' and not granted`).Scan(&waiting); err != nil {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := raceRelease(); err != nil {
		return err
	}
	wg.Wait()
	if waiting < 2 {
		return fmt.Errorf("the racing attempts did not both wait on the install's lock within 400 ms (%d did; attempts %+v)", waiting, attempts)
	}
	creators := 0
	for i, a := range attempts {
		if a.Error != "" {
			c.fail("i/race", "racing attempt %d ended in %s, want success or already installed", i+1, a.Error)
		}
		if a.Created {
			creators++
		}
	}
	if creators != 1 || !attempts[0].Start.Equal(attempts[1].Start) {
		c.fail("i/race", "the racing attempts answered %+v, want one creator and one coverage start", attempts)
	}

	installed := await(ctx, "a server's line that the triggers are in place", triggersInstallBound, func() (bool, error) {
		for _, process := range servers {
			logged, err := os.ReadFile(process.logPath)
			if err != nil {
				return false, err
			}
			if strings.Contains(string(logged), triggersInPlaceLine) {
				return true, nil
			}
		}
		return false, nil
	})
	if installed != nil {
		c.fail("i/installed_line", "no server logged the triggers in place: %v", installed)
	}
	coverage, err := checkTriggers(ctx, c, "i")
	if err != nil {
		return err
	}
	if !coverage.IsZero() && creators == 1 {
		for _, a := range attempts {
			if a.Created && !a.Start.Equal(coverage) {
				c.fail("i/coverage_start", "the creating attempt answered coverage start %s, the triggers record %s", a.Start.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano))
			}
		}
	}

	time.Sleep(time.Second)
	starts, err := w.finish()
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
		if !coverage.IsZero() && row.At.Before(coverage.Add(-time.Second)) {
			c.fail("i/previous_build", "a count stamped %s, before the coverage start %s: %+v", row.At.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano), row)
		}
	}
	before, after := 0, 0
	for _, started := range starts {
		switch {
		case coverage.IsZero():
		case started.Before(coverage.Add(-time.Second)):
			before++
			if counted[started.UTC()] {
				c.fail("i/previous_build", "the write of %s, before the coverage start %s, is counted", started.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano))
			}
		case started.After(coverage.Add(time.Second)):
			after++
			if !counted[started.UTC()] {
				c.fail("i/previous_build", "the write of %s, after the coverage start %s, is not counted", started.Format(time.RFC3339Nano), coverage.Format(time.RFC3339Nano))
			}
		}
	}
	if before == 0 || after == 0 {
		return fmt.Errorf("the writer of the build before wrote %d times before the coverage start and %d after it; the case needs both", before, after)
	}
	failed := 0
	for _, process := range servers {
		logged, err := os.ReadFile(process.logPath)
		if err != nil {
			return err
		}
		if strings.Contains(string(logged), "duplicate_object") || strings.Contains(string(logged), "already exists") {
			failed++
		}
	}
	if failed > 0 {
		c.fail("i/race", "%d servers logged a duplicate trigger", failed)
	}
	return c.record("install", map[string]any{"attempts": attempts, "coverage_start": coverage, "writes_before": before, "writes_after": after, "atomic_error": fmt.Sprint(atomicErr)})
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
