package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// caseRun is one case's database, the servers it started, and the predicates it failed.
type caseRun struct {
	name              string
	pool              *pgxpool.Pool
	dir               string
	binary, root, dsn string
	mu                sync.Mutex
	failures          []finding
	servers           []serverProcess
}

func (c *caseRun) fail(predicate, format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = append(c.failures, finding{Predicate: predicate, Detail: fmt.Sprintf(format, args...)})
}

// record writes one piece of the case's evidence to <case>/<label>.json and prints it.
func (c *caseRun) record(label string, value any) error {
	compact, err := writeJSON(filepath.Join(c.dir, label+".json"), value)
	if err != nil {
		return err
	}
	say("record=%s/%s %s", c.name, label, compact)
	return nil
}

// startServer starts the binary under test on the case's database, its files under
// <case>/<label>, and waits at most bound for it to serve (start). The case stops it at its end
// (stopServers) where it has not stopped it before.
func (c *caseRun) startServer(ctx context.Context, label string, bound time.Duration) (serverProcess, error) {
	process, err := start(ctx, c.binary, c.root, c.dsn, c.dir, label, bound)
	if err != nil {
		return serverProcess{}, err
	}
	c.mu.Lock()
	c.servers = append(c.servers, process)
	c.mu.Unlock()
	return process, nil
}

// stopServers stops every server the case started, and answers the first stop that failed.
func (c *caseRun) stopServers() error {
	c.mu.Lock()
	servers := c.servers
	c.servers = nil
	c.mu.Unlock()
	var first error
	for _, process := range servers {
		if err := process.stop(); err != nil && first == nil {
			first = fmt.Errorf("stop the server: %w", err)
		}
	}
	return first
}

// caseFuncs runs each case on its database. Every case but i and g runs once one server of the
// build under test has migrated the database and logged the write counts' triggers in place. A
// case returns an error only where a step failed for a cause other than a predicate.
var caseFuncs = map[string]func(context.Context, *caseRun) error{
	"i":        caseI,
	"triggers": caseTriggers,
	"a":        caseA,
	"b":        caseB,
	"c":        caseC,
	"e":        caseE,
	"f":        caseF,
	"g":        caseG,
}

// vector is the SQL of a vector(1536) whose every element is x.
func vector(x string) string {
	return `('[' || array_to_string(array_fill(` + x + `::real, array[1536]), ',') || ']')::vector`
}

// settle is the SET clause of embedqueue's settledNothingToEmbed, its identity written out: the
// queue's settle of a text with nothing to embed, which sets embedded_at and leaves the vector
// null. The queue's own call of it is embedqueue's TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode;
// this server runs no queue, which needs an embedder.
const settle = `update embeddings e set embedding = null, embedded_hash = e.content_hash,
	model = 'wc-model'::text, embedded_at = now(), attempt_count = 0, confirmed_failures = 0, dead = false,
	dead_model = null, next_attempt_at = now()
	where e.kind = 'comment' and e.id = 'wc-settle'`

// upsert inserts wc-upsert-new and updates wc-upsert-old in one statement, with the conflict
// update embeddings_enqueue makes on a text change: the update keeps the vector.
const upsert = `insert into embeddings (kind, id, text_snapshot, content_hash)
	values ('comment', 'wc-upsert-new', 'a new text', 'upsert-new'), ('comment', 'wc-upsert-old', 'a changed text', 'upsert-changed')
	on conflict (kind, id) do update
	set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, attempt_count = 0,
	    confirmed_failures = 0, next_attempt_at = now(), dead = false
	where embeddings.content_hash is distinct from excluded.content_hash`

// seed inserts, in one committed statement, the rows the cases' writes change: comments' rows,
// a kind no meaning-vector trigger copies, and the project the enqueue's issue goes in.
func seed(ctx context.Context, c *caseRun) error {
	_, err := countedTx(ctx, c.pool, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		values
		  ('comment', 'wc-vector', 'a vector', 'h1', 'h1', 'wc-model', `+vector("0.01")+`, now()),
		  ('comment', 'wc-keep', 'a vector kept', 'h2', 'h2', 'wc-model', `+vector("0.01")+`, now()),
		  ('comment', 'wc-delete', 'a vector deleted', 'h3', 'h3', 'wc-model', `+vector("0.01")+`, now()),
		  ('comment', 'wc-settle', '   ', 'h4', null, null, null, null),
		  ('comment', 'wc-upsert-old', 'an old text', 'upsert-old', null, null, null, null),
		  ('comment', 'wc-other', 'another vector', 'h5', 'h5', 'wc-model', `+vector("0.02")+`, now()),
		  ('comment', 'wc-hour', 'a vector across an hour', 'h6', 'h6', 'wc-model', `+vector("0.01")+`, now()),
		  ('comment', 'wc-embed', 'a first vector', 'h7', null, null, null, null),
		  ('comment', 'wc-null', 'a vector removed', 'h8', 'h8', 'wc-model', `+vector("0.01")+`, now())`,
		`insert into projects (key, name, default_assignee) values ('WCNT', 'Write counts', 'alice')`)
	return err
}

// countedTx runs statements in one transaction of its own and commits it, and answers the
// transaction's start, now() as it reads it before its first statement. It sleeps 20 ms after
// that read, so a count stamped at any later moment of the transaction is not that start.
func countedTx(ctx context.Context, pool *pgxpool.Pool, statements ...string) (time.Time, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started, err := transactionStart(ctx, tx)
	if err != nil {
		return time.Time{}, err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return time.Time{}, fmt.Errorf("write %q: %w", firstLine(statement), err)
		}
	}
	return started, tx.Commit(ctx)
}

// transactionStart reads now() in tx, then sleeps 20 ms (countedTx says why).
func transactionStart(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var started time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		return time.Time{}, err
	}
	_, err := tx.Exec(ctx, `select pg_sleep(0.02)`)
	return started, err
}

func firstLine(statement string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
	return line
}

// countRow is one row of embeddings_write_counts. A time that is not finite, which no build of the
// head writes, is read as the zero time, which no case stamps a row with, so a wrong build that
// writes one fails its predicates rather than the read.
type countRow struct {
	At    time.Time `json:"at"`
	Class string    `json:"class"`
	N     int64     `json:"n"`
}

func countRows(ctx context.Context, pool *pgxpool.Pool) ([]countRow, error) {
	rows, err := pool.Query(ctx, `select case when isfinite(at) then at end, class, n from embeddings_write_counts order by at, class, n`)
	if err != nil {
		return nil, err
	}
	var counts []countRow
	for rows.Next() {
		var row countRow
		var at *time.Time
		if err := rows.Scan(&at, &row.Class, &row.N); err != nil {
			return nil, err
		}
		if at != nil {
			row.At = at.UTC()
		}
		counts = append(counts, row)
	}
	return counts, rows.Err()
}

// addedRows is after less before, one row for each row of before, whatever their order.
func addedRows(before, after []countRow) []countRow {
	added := slices.Clone(after)
	for _, row := range before {
		if i := slices.IndexFunc(added, func(r countRow) bool { return sameRow(r, row) }); i >= 0 {
			added = slices.Delete(added, i, i+1)
		}
	}
	return added
}

// countedStatement commits statement in a transaction of its own (countedTx) and answers the
// transaction's start and every row of embeddings_write_counts the commit added, whatever its
// time, once every row holds a finite time (settled). No other writer writes the case's database.
func countedStatement(ctx context.Context, pool *pgxpool.Pool, statement string) (time.Time, []countRow, error) {
	before, err := countRows(ctx, pool)
	if err != nil {
		return time.Time{}, nil, err
	}
	started, err := countedTx(ctx, pool, statement)
	if err != nil {
		return time.Time{}, nil, err
	}
	if err := settled(ctx, pool); err != nil {
		return time.Time{}, nil, err
	}
	after, err := countRows(ctx, pool)
	if err != nil {
		return time.Time{}, nil, err
	}
	return started, addedRows(before, after), nil
}

// settled waits, at most three minutes, until no row of embeddings_write_counts holds a time that
// is not finite. The head stamps each row as its trigger writes it, so it never waits; a build that
// stamps a row later, as a sweep reads it, is judged on the time it stamps. A row that keeps no
// finite time for three minutes is an error of the run, never a predicate a wrong build fails.
func settled(ctx context.Context, pool *pgxpool.Pool) error {
	return await(ctx, "every write count holding a finite time", 3*time.Minute, func() (bool, error) {
		var pending int64
		if err := pool.QueryRow(ctx, `select count(*) from embeddings_write_counts where not isfinite(at)`).Scan(&pending); err != nil {
			return false, err
		}
		return pending == 0, nil
	})
}

// statementRows is the rows one statement of a transaction that started at started must add: one
// for each class of want, with its count, at that start.
func statementRows(started time.Time, want map[string]int64) []countRow {
	rows := make([]countRow, 0, len(want))
	for _, class := range slices.Sorted(maps.Keys(want)) {
		rows = append(rows, countRow{started.UTC(), class, want[class]})
	}
	return rows
}

func sameRows(a, b []countRow) bool {
	return slices.EqualFunc(a, b, sameRow)
}

func sameRow(x, y countRow) bool {
	return x.At.Equal(y.At) && x.Class == y.Class && x.N == y.N
}

// hourly is the hourly read of the counts: the rows summed by the UTC hour of their time and by
// class, keyed "<hour in RFC 3339>/<class>", and the rows whose time is not finite under
// "non-finite/<class>".
func hourly(ctx context.Context, pool *pgxpool.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select case when isfinite(at) then date_trunc('hour', at, 'UTC') end, class, sum(n)::bigint
		from embeddings_write_counts group by 1, 2`)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	for rows.Next() {
		var hour *time.Time
		var class string
		var n int64
		if err := rows.Scan(&hour, &class, &n); err != nil {
			return nil, err
		}
		if hour == nil {
			counts["non-finite/"+class] = n
			continue
		}
		counts[hourKey(*hour, class)] = n
	}
	return counts, rows.Err()
}

func hourKey(at time.Time, class string) string {
	return at.UTC().Truncate(time.Hour).Format(time.RFC3339) + "/" + class
}

// caseTriggers reads pg_trigger, once a server logged the triggers in place (checkTriggers).
func caseTriggers(ctx context.Context, c *caseRun) error {
	_, err := checkTriggers(ctx, c, "triggers")
	return err
}

// checkTriggers reads pg_trigger: embeddings carries three enabled statement-level AFTER triggers
// of the write counts, one for INSERT with a NEW TABLE, one for UPDATE with both and one for
// DELETE with an OLD TABLE, each calling the one function (predicate <case>/pg_trigger); and each
// carries the one coverage start the install recorded as its comment (<case>/coverage_start),
// which it answers.
func checkTriggers(ctx context.Context, c *caseRun, prefix string) (time.Time, error) {
	rows, err := c.pool.Query(ctx, `
		select t.tgname, t.tgtype::int, t.tgenabled::text, coalesce(t.tgoldtable::text, ''), coalesce(t.tgnewtable::text, ''),
		       t.tgfoid::regproc::text, coalesce(obj_description(t.oid, 'pg_trigger'), '')
		from pg_trigger t
		where t.tgrelid = 'public.embeddings'::regclass and t.tgname like 'embeddings_write_counts_%'
		order by t.tgname`)
	if err != nil {
		return time.Time{}, err
	}
	got := map[string]string{}
	comments := map[string]bool{}
	for rows.Next() {
		var name, enabled, old, new, function, comment string
		var tgtype int
		if err := rows.Scan(&name, &tgtype, &enabled, &old, &new, &function, &comment); err != nil {
			return time.Time{}, err
		}
		got[name] = fmt.Sprintf("type=%d enabled=%s old=%s new=%s function=%s", tgtype, enabled, old, new, function)
		comments[comment] = true
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, err
	}
	if err := c.record(prefix+"-pg-trigger", map[string]any{"triggers": got, "comments": slices.Sorted(maps.Keys(comments))}); err != nil {
		return time.Time{}, err
	}
	// tgtype: 4 INSERT, 8 DELETE, 16 UPDATE; no row (1), BEFORE (2) or INSTEAD OF (64) bit.
	want := map[string]string{
		"embeddings_write_counts_insert": "type=4 enabled=O old= new=n function=embeddings_write_counts_append",
		"embeddings_write_counts_update": "type=16 enabled=O old=o new=n function=embeddings_write_counts_append",
		"embeddings_write_counts_delete": "type=8 enabled=O old=o new= function=embeddings_write_counts_append",
	}
	if !maps.Equal(got, want) {
		c.fail(prefix+"/pg_trigger", "embeddings carries %v, want %v", got, want)
	}
	var start time.Time
	if len(comments) == 1 {
		for comment := range comments {
			start, err = time.Parse(time.RFC3339Nano, comment)
		}
	}
	if len(comments) != 1 || err != nil {
		c.fail(prefix+"/coverage_start", "the triggers' comments are %v, want one coverage start, an RFC 3339 time, on each", slices.Sorted(maps.Keys(comments)))
		return time.Time{}, nil
	}
	return start, nil
}

// write is one write of case (a) or (b) and what its statement must count.
type write struct {
	predicate, statement string
	want                 map[string]int64
}

var classWrites = []write{
	{"a/insert", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-new', 'a new row', 'new')`,
		map[string]int64{"insert": 1}},
	{"a/update_vector", `update embeddings set embedding = ` + vector("0.03") + `, embedded_at = now() where kind = 'comment' and id = 'wc-vector'`,
		map[string]int64{"update_vector": 1}},
	{"a/update_embed", `update embeddings set embedding = ` + vector("0.03") + `, embedded_at = now() where kind = 'comment' and id = 'wc-embed'`,
		map[string]int64{"update_embed": 1}},
	{"a/update_vector_null", `update embeddings set embedding = null where kind = 'comment' and id = 'wc-null'`,
		map[string]int64{"update_vector": 1}},
	{"a/update_keep", `update embeddings set next_attempt_at = now() + interval '10 minutes' where kind = 'comment' and id = 'wc-keep'`,
		map[string]int64{"update_keep": 1}},
	{"a/settle", settle, map[string]int64{"update_keep": 1}},
	{"a/delete", `delete from embeddings where kind = 'comment' and id = 'wc-delete'`, map[string]int64{"delete": 1}},
	{"a/upsert", upsert, map[string]int64{"insert": 1, "update_keep": 1}},
}

// enqueueWrites are writes of an issue, whose content trigger calls embeddings_enqueue, as the
// server's own writes of an issue do: its insert inserts the issue's row, a write of its title as
// it was writes nothing, and a change of its title updates the row and keeps its vector.
var enqueueWrites = []write{
	{"a/enqueue_insert", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('WCNT-1', 'WCNT', 1, 'A title to embed', '{"kind":"user","id":"alice"}', 'A')`, map[string]int64{"insert": 1}},
	{"a/enqueue_unchanged", `update issues set title = title where key = 'WCNT-1'`, map[string]int64{}},
	{"a/enqueue_update", `update issues set title = 'A changed title' where key = 'WCNT-1'`, map[string]int64{"update_keep": 1}},
}

// caseA commits each class of write in a transaction of its own: each adds one row for each class
// its statement wrote, with its count, at its transaction's start, and no other row. The upsert's
// two halves are two predicates.
func caseA(ctx context.Context, c *caseRun) error {
	if err := seed(ctx, c); err != nil {
		return err
	}
	type read struct {
		Predicate string     `json:"predicate"`
		Started   time.Time  `json:"started"`
		Added     []countRow `json:"added"`
	}
	var reads []read
	for _, w := range slices.Concat(classWrites, enqueueWrites) {
		started, added, err := countedStatement(ctx, c.pool, w.statement)
		if err != nil {
			return err
		}
		reads = append(reads, read{w.predicate, started, added})
		if w.predicate != "a/upsert" {
			if want := statementRows(started, w.want); !sameRows(added, want) {
				c.fail(w.predicate, "added %v, want %v", added, want)
			}
			continue
		}
		inserts := slices.DeleteFunc(slices.Clone(added), func(r countRow) bool { return r.Class != "insert" })
		if want := statementRows(started, map[string]int64{"insert": 1}); !sameRows(inserts, want) {
			c.fail("a/upsert_insert", "the upsert added %v, want %v for its inserted row", added, want)
		}
		others := slices.DeleteFunc(slices.Clone(added), func(r countRow) bool { return r.Class == "insert" })
		if want := statementRows(started, map[string]int64{"update_keep": 1}); !sameRows(others, want) {
			c.fail("a/upsert_update", "the upsert added %v, want %v for its updated row", added, want)
		}
	}
	return c.record("writes", reads)
}

// caseB makes every class of write in one transaction and rolls it back: the table holds the rows
// it held. The same writes committed are counted, so the read sees them when they commit.
func caseB(ctx context.Context, c *caseRun) error {
	if err := seed(ctx, c); err != nil {
		return err
	}
	before, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, w := range classWrites {
		if _, err := tx.Exec(ctx, w.statement); err != nil {
			return fmt.Errorf("write %q: %w", firstLine(w.statement), err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		return err
	}
	after, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	if added := addedRows(before, after); len(added) != 0 || len(after) != len(before) {
		c.fail("b/rollback", "after the rollback the table added %v, want no row", added)
	}
	statements := make([]string, 0, len(classWrites))
	for _, w := range classWrites {
		statements = append(statements, w.statement)
	}
	started, err := countedTx(ctx, c.pool, statements...)
	if err != nil {
		return err
	}
	committed, err := hourly(ctx, c.pool)
	if err != nil {
		return err
	}
	want := map[string]int64{"insert": 2, "update_embed": 1, "update_vector": 2, "update_keep": 3, "delete": 1}
	got := map[string]int64{}
	for class := range want {
		got[class] = committed[hourKey(started, class)] - sumOf(after, started, class)
	}
	if !maps.Equal(got, want) {
		c.fail("b/committed", "the same writes committed counted %v in their hour, want %v", got, want)
	}
	return c.record("rollback", map[string]any{"before": before, "after_rollback": after, "committed_hourly": committed})
}

// sumOf is the sum of the rows' counts of class in the UTC hour of at.
func sumOf(rows []countRow, at time.Time, class string) int64 {
	var sum int64
	for _, row := range rows {
		if row.Class == class && hourKey(row.At, class) == hourKey(at, class) {
			sum += row.N
		}
	}
	return sum
}

// databaseNow is the database's clock_timestamp().
func databaseNow(ctx context.Context, pool *pgxpool.Pool) (time.Time, error) {
	var now time.Time
	err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

// waitForClock waits until the database's clock reads at least at.
func waitForClock(ctx context.Context, pool *pgxpool.Pool, at time.Time) error {
	for {
		now, err := databaseNow(ctx, pool)
		if err != nil {
			return err
		}
		if !now.Before(at) {
			return nil
		}
		wait := min(at.Sub(now), 30*time.Second)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// openAcrossBoundary opens the transaction of case c that starts before an hour boundary of the
// database's clock: it waits until five seconds before the next boundary that is at least 30
// seconds away, begins, and reads its start. A transaction that did not start before that
// boundary, because the driver or the database was slow, is rolled back, and the next boundary is
// tried, at most three times. It answers the transaction, its start and the boundary.
func openAcrossBoundary(ctx context.Context, c *caseRun) (pgx.Tx, time.Time, time.Time, error) {
	for try := 1; try <= 3; try++ {
		now, err := databaseNow(ctx, c.pool)
		if err != nil {
			return nil, time.Time{}, time.Time{}, err
		}
		boundary := now.UTC().Truncate(time.Hour).Add(time.Hour)
		if boundary.Sub(now) < 30*time.Second {
			boundary = boundary.Add(time.Hour)
		}
		if err := c.record(fmt.Sprintf("boundary-%d", try), map[string]any{"read_at": now, "boundary": boundary}); err != nil {
			return nil, time.Time{}, time.Time{}, err
		}
		say("wait=%s until=%s description=%q", c.name, boundary.Add(-5*time.Second).Format(time.RFC3339), "five seconds before the hour boundary")
		if err := waitForClock(ctx, c.pool, boundary.Add(-5*time.Second)); err != nil {
			return nil, time.Time{}, time.Time{}, err
		}
		tx, err := c.pool.Begin(ctx)
		if err != nil {
			return nil, time.Time{}, time.Time{}, err
		}
		started, err := transactionStart(ctx, tx)
		if err != nil {
			_ = tx.Rollback(ctx)
			return nil, time.Time{}, time.Time{}, err
		}
		if started.Before(boundary) {
			return tx, started, boundary, nil
		}
		say("record=%s/missed-boundary started=%s boundary=%s", c.name, started.Format(time.RFC3339Nano), boundary.Format(time.RFC3339))
		_ = tx.Rollback(ctx)
	}
	return nil, time.Time{}, time.Time{}, fmt.Errorf("the first transaction of case c started after its hour boundary in each of three tries")
}

// caseC replaces wc-hour's vector in a transaction that starts before an hour boundary of the
// database's clock (openAcrossBoundary) and writes a second after it, then in a second transaction
// after the boundary: each statement adds one vector change at its own transaction's start, and
// the hourly read puts one in each hour. Then (d) deletes the row: one delete at its own start,
// and the two vector changes stay where they were.
func caseC(ctx context.Context, c *caseRun) error {
	if err := seed(ctx, c); err != nil {
		return err
	}
	if err := settled(ctx, c.pool); err != nil {
		return err
	}
	before, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	tx, first, boundary, err := openAcrossBoundary(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := waitForClock(ctx, c.pool, boundary.Add(time.Second)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update embeddings set embedding = `+vector("0.03")+` where kind = 'comment' and id = 'wc-hour'`); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if err := settled(ctx, c.pool); err != nil {
		return err
	}
	afterFirst, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	firstAdded := addedRows(before, afterFirst)
	second, secondAdded, err := countedStatement(ctx, c.pool, `update embeddings set embedding = `+vector("0.04")+` where kind = 'comment' and id = 'wc-hour'`)
	if err != nil {
		return err
	}
	read, err := hourly(ctx, c.pool)
	if err != nil {
		return err
	}
	if want := statementRows(first, map[string]int64{"update_vector": 1}); !sameRows(firstAdded, want) {
		c.fail("c/first_transaction", "the transaction that started at %s added %v, want %v", first.Format(time.RFC3339Nano), firstAdded, want)
	}
	if want := statementRows(second, map[string]int64{"update_vector": 1}); !sameRows(secondAdded, want) {
		c.fail("c/second_transaction", "the transaction that started at %s added %v, want %v", second.Format(time.RFC3339Nano), secondAdded, want)
	}
	vectorChanges := map[string]int64{}
	for key, n := range read {
		if strings.HasSuffix(key, "/update_vector") {
			vectorChanges[key] = n
		}
	}
	wantChanges := map[string]int64{hourKey(first, "update_vector"): 1, hourKey(second, "update_vector"): 1}
	if !maps.Equal(vectorChanges, wantChanges) {
		c.fail("c/hourly", "the hourly read puts the vector changes at %v, want one in each hour, %v", vectorChanges, wantChanges)
	}

	deleted, deleteAdded, err := countedStatement(ctx, c.pool, `delete from embeddings where kind = 'comment' and id = 'wc-hour'`)
	if err != nil {
		return err
	}
	if want := statementRows(deleted, map[string]int64{"delete": 1}); !sameRows(deleteAdded, want) {
		c.fail("d/delete", "the delete that started at %s added %v, want %v", deleted.Format(time.RFC3339Nano), deleteAdded, want)
	}
	after, err := hourly(ctx, c.pool)
	if err != nil {
		return err
	}
	for key, n := range read {
		if after[key] != n {
			c.fail("d/earlier_counts_stay", "after the delete the hour and class %s holds %d, want %d as before it", key, after[key], n)
		}
	}
	return c.record("hour", map[string]any{
		"boundary": boundary, "first_started": first, "second_started": second, "deleted_started": deleted,
		"first_added": firstAdded, "second_added": secondAdded, "delete_added": deleteAdded,
		"hourly_before_delete": read, "hourly_after_delete": after,
	})
}

// caseE opens two transactions that each replace the vector of a row of their own, and commits
// them at once: each is counted at its own start.
func caseE(ctx context.Context, c *caseRun) error {
	if err := seed(ctx, c); err != nil {
		return err
	}
	writers := make([]pgx.Tx, 0, 2)
	defer func() {
		for _, tx := range writers {
			_ = tx.Rollback(ctx)
		}
	}()
	starts := make([]time.Time, 0, 2)
	for _, id := range []string{"wc-vector", "wc-other"} {
		tx, err := c.pool.Begin(ctx)
		if err != nil {
			return err
		}
		writers = append(writers, tx)
		started, err := transactionStart(ctx, tx)
		if err != nil {
			return err
		}
		starts = append(starts, started)
		if _, err := tx.Exec(ctx, `update embeddings set embedding = `+vector("0.05")+` where kind = 'comment' and id = $1`, id); err != nil {
			return err
		}
	}
	var wg sync.WaitGroup
	release := make(chan struct{})
	errs := make([]error, len(writers))
	for i, tx := range writers {
		wg.Go(func() {
			<-release
			errs[i] = tx.Commit(ctx)
		})
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("commit writer %d: %w", i, err)
		}
	}
	rows, err := countRows(ctx, c.pool)
	if err != nil {
		return err
	}
	counted := map[string][]countRow{}
	for _, started := range starts {
		var at []countRow
		for _, row := range rows {
			if row.At.Equal(started) {
				at = append(at, row)
			}
		}
		counted[started.Format(time.RFC3339Nano)] = at
		want := []countRow{{started.UTC(), "update_vector", 1}}
		if starts[0].Equal(starts[1]) {
			want = append(want, countRow{started.UTC(), "update_vector", 1})
		}
		if !sameRows(at, want) {
			c.fail("e/both_counted", "the writer that started at %s added %v, want %v", started.Format(time.RFC3339Nano), at, want)
		}
	}
	return c.record("writers", counted)
}

// sweepGroup is one UTC hour and class of the rows case f stages.
type sweepGroup struct {
	hour  time.Time
	class string
}

// caseF stages rows of embeddings_write_counts around both of the sweep's bounds, by the
// database's clock, and waits for the server's own maintenance sweep, which runs once a minute
// under its lease, to fold and delete them. Every expectation comes from the staged rows, never
// from the database, which the sweep may already have changed by the time a read could run: each
// UTC hour and class keeps its total, each hour and class older than two hours holds at most one
// row, the rows of the hours past retention are gone, and the rows of the last two hours are as
// they were. A sweep that never ran within four minutes is an error, not a predicate.
func caseF(ctx context.Context, c *caseRun) error {
	now, err := databaseNow(ctx, c.pool)
	if err != nil {
		return err
	}
	now = now.UTC()
	fiveHours, threeHours := now.Add(-5*time.Hour).Truncate(time.Hour), now.Add(-3*time.Hour).Truncate(time.Hour)
	expiredBefore := now.Add(-35 * 24 * time.Hour).Truncate(time.Hour)
	recent := []countRow{{now.Add(-90 * time.Minute), "update_vector", 3}, {now.Add(-30 * time.Minute), "update_vector", 2}}
	staged := []countRow{
		{fiveHours.Add(time.Minute), "insert", 2},
		{fiveHours.Add(10 * time.Minute), "insert", 3},
		{fiveHours.Add(20 * time.Minute), "update_keep", 4},
		{fiveHours.Add(30 * time.Minute), "update_keep", 1},
		{fiveHours.Add(40 * time.Minute), "update_vector", 6},
		{fiveHours.Add(45 * time.Minute), "update_embed", 3},
		{fiveHours.Add(50 * time.Minute), "update_embed", 2},
		{fiveHours.Add(59 * time.Minute), "delete", 1},
		{threeHours, "insert", 10},
		{threeHours.Add(5 * time.Minute), "insert", 5},
		{threeHours.Add(7 * time.Minute), "update_keep", 7},
		{threeHours.Add(9 * time.Minute), "update_keep", 1},
		{now.Add(-34 * 24 * time.Hour), "insert", 6},
		{expiredBefore.Add(-time.Minute), "insert", 9},
		{expiredBefore.Add(-40 * time.Hour), "delete", 8},
	}
	staged = append(staged, recent...)
	batch := &pgx.Batch{}
	for _, row := range staged {
		batch.Queue(`insert into embeddings_write_counts (class, n, at) values ($1, $2, $3)`, row.Class, row.N, row.At)
	}
	if err := c.pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	wantTotals := map[string]int64{}
	foldedGroups := map[sweepGroup]bool{}
	for _, row := range staged {
		if row.At.Before(expiredBefore) {
			continue
		}
		wantTotals[hourKey(row.At, row.Class)] += row.N
		if row.At.Before(now.Add(-2 * time.Hour)) {
			foldedGroups[sweepGroup{row.At.Truncate(time.Hour), row.Class}] = true
		}
	}
	say("wait=%s description=%q", c.name, "the server's maintenance sweep folds and deletes the staged rows")
	var rows []countRow
	deadline := time.Now().Add(4 * time.Minute)
	for {
		if rows, err = countRows(ctx, c.pool); err != nil {
			return err
		}
		if swept(rows, expiredBefore, foldedGroups) {
			break
		}
		if time.Now().After(deadline) {
			_ = c.record("sweep", map[string]any{"staged": staged, "rows": rows})
			return fmt.Errorf("no pass of the server's maintenance sweep folded and deleted the staged rows within 4 minutes")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	gotTotals := map[string]int64{}
	perGroup := map[sweepGroup]int{}
	for _, row := range rows {
		gotTotals[hourKey(row.At, row.Class)] += row.N
		perGroup[sweepGroup{row.At.Truncate(time.Hour), row.Class}]++
	}
	if !maps.Equal(gotTotals, wantTotals) {
		c.fail("f/totals", "after the sweep the hourly totals are %v, want those of the staged rows within retention, %v", gotTotals, wantTotals)
	}
	for _, group := range slices.SortedFunc(maps.Keys(foldedGroups), func(a, b sweepGroup) int {
		return strings.Compare(hourKey(a.hour, a.class), hourKey(b.hour, b.class))
	}) {
		if perGroup[group] > 1 {
			c.fail("f/one_row", "the hour and class %s holds %d rows after the sweep, want one", hourKey(group.hour, group.class), perGroup[group])
		}
	}
	for _, row := range rows {
		if row.At.Before(expiredBefore) {
			c.fail("f/expired", "a row of %s, of an hour past retention, is left: %+v", row.At.Format(time.RFC3339), row)
		}
	}
	for _, want := range recent {
		if !slices.ContainsFunc(rows, func(r countRow) bool { return sameRow(r, want) }) {
			c.fail("f/recent", "the row %+v of the last two hours is not left as it was", want)
		}
	}
	return c.record("sweep", map[string]any{"staged": staged, "want_totals": wantTotals, "rows_after": rows, "totals_after": gotTotals})
}

// swept reports whether a pass of the sweep has run over rows: no row is of an hour past retention,
// and no hour and class the staged rows hold older than two hours holds more than one row. It
// reads nothing of whether the pass kept the totals, so a sweep that lost rows is judged by
// caseF's predicates, not taken for one that never ran.
func swept(rows []countRow, expiredBefore time.Time, foldedGroups map[sweepGroup]bool) bool {
	perGroup := map[sweepGroup]int{}
	for _, row := range rows {
		if row.At.Before(expiredBefore) {
			return false
		}
		perGroup[sweepGroup{row.At.Truncate(time.Hour), row.Class}]++
	}
	for group := range foldedGroups {
		if perGroup[group] > 1 {
			return false
		}
	}
	return true
}
