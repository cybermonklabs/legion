package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// vectorLocks is what one transaction holds when it is read: every relation lock of the
// transaction, those on meaning_vectors' tree (the table, its partitions and their indexes), and
// those on a partition other than LABL's or an index of one.
type vectorLocks struct {
	Total, Vectors, OtherPartitions int
}

// readVectorLocks reads tx's own relation locks (vectorLocks). It lists the partitions from
// pg_inherits: pg_partition_tree takes a lock on every partition it lists, which the reading
// would then count whenever the plan ran it before reading pg_locks.
func readVectorLocks(t *testing.T, tx pgx.Tx) vectorLocks {
	t.Helper()
	var locks vectorLocks
	if err := tx.QueryRow(testwait.Context(t), `
		with tree as (
			select 'public.meaning_vectors'::regclass::oid as relid
			union all
			select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass),
		locked as (
			select coalesce(i.indrelid, l.relation) as owner
			  from pg_locks l left join pg_index i on i.indexrelid = l.relation
			 where l.pid = pg_backend_pid() and l.locktype = 'relation'
			   and l.database = (select oid from pg_database where datname = current_database()))
		select count(*),
		       count(*) filter (where owner in (select relid from tree)),
		       count(*) filter (where owner in (select relid from tree)
		         and owner not in ('public.meaning_vectors'::regclass, 'public.meaning_vectors_p_labl'::regclass))
		  from locked`).Scan(&locks.Total, &locks.Vectors, &locks.OtherPartitions); err != nil {
		t.Fatalf("read the transaction's relation locks: %v", err)
	}
	return locks
}

// A text edit takes no lock on meaning_vectors, and a vector write, a source delete or a vector
// clear locks only the partition of the source's own project, and also the one its project_key
// names where that differs, with 31 named partitions and the default in the table. Each write runs
// eight times on one connection, past the fifth run after which PostgreSQL prices a generic plan
// for a statement. The controls show the reading sees the locks it is meant to: the trigger
// without its WHEN clause, whose text edit locks the table again; the delete the sync ran before,
// which reads every partition; and the sync and the statement-level triggers under the default
// plan cache mode, whose generic plans lock every partition once.
func TestMeaningVectorWritesLockOnlyTheirOwnPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee)
		select 'LOCK' || g, 'Lock ' || g, 'alice@d.example' from generate_series(1, 30) g`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var partitions int
	if err := db.Pool.QueryRow(ctx, `select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass`).Scan(&partitions); err != nil || partitions != 32 {
		t.Fatalf("meaning_vectors has %d partitions (%v), want 31 named and the default", partitions, err)
	}
	exec(`select embeddings_enqueue('issue', 'LABL-1', 'The first text')`)
	exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = 'LABL-1'`)
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`).Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("LABL-1 has %d copies in its partition (%v), want 1", copies, err)
	}

	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	measure := func(what string, write func(tx pgx.Tx, run int)) []vectorLocks {
		t.Helper()
		var readings []vectorLocks
		for run := range 8 {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			write(tx, run)
			readings = append(readings, readVectorLocks(t, tx))
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s: relation locks of each run (total, on meaning_vectors, on another partition): %v", what, readings)
		return readings
	}
	txExec := func(tx pgx.Tx, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	for _, reading := range measure("a text edit", func(tx pgx.Tx, run int) {
		txExec(tx, `select embeddings_enqueue('issue', 'LABL-1', 'An edited text ' || $1::int)`, run)
	}) {
		if reading.Vectors != 0 {
			t.Errorf("a text edit held %d locks on meaning_vectors, want none: the sync ran", reading.Vectors)
		}
	}
	vectorWrite := func(tx pgx.Tx, run int) {
		txExec(tx, `update embeddings set embedding = ('[' || array_to_string(array_fill((0.02 + $1::int * 0.001)::real, array[1536]), ',') || ']')::vector,
			model = 'test', embedded_hash = content_hash where kind = 'issue' and id = 'LABL-1'`, run)
		var value float64
		if err := tx.QueryRow(ctx, `select (embedding::real[])[1] from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`).Scan(&value); err != nil {
			t.Fatalf("read the copy the vector write left: %v", err)
		}
		if want := 0.02 + float64(run)*0.001; value < want-1e-3 || value > want+1e-3 {
			t.Fatalf("the copy holds %v after the vector write, want about %v", value, want)
		}
	}
	for _, reading := range measure("a vector write", vectorWrite) {
		if reading.Vectors == 0 || reading.OtherPartitions != 0 {
			t.Errorf("a vector write held %d locks on meaning_vectors, %d of them on other partitions; want some, none on another partition", reading.Vectors, reading.OtherPartitions)
		}
	}
	sourceDelete := func(tx pgx.Tx, _ int) {
		txExec(tx, `delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
		// The read names the project, so it takes no lock on another partition itself.
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'issue' and id = 'LABL-1'`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the source delete left %d copies (%v), want none", left, err)
		}
	}
	vectorClear := func(tx pgx.Tx, _ int) {
		txExec(tx, `update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`)
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'issue' and id = 'LABL-1'`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the vector clear left %d copies (%v), want none", left, err)
		}
	}
	for what, write := range map[string]func(pgx.Tx, int){"a source delete": sourceDelete, "a vector clear": vectorClear} {
		for _, reading := range measure(what, write) {
			if reading.Vectors == 0 || reading.OtherPartitions != 0 {
				t.Errorf("%s held %d locks on meaning_vectors, %d of them on other partitions; want some, none on another partition", what, reading.Vectors, reading.OtherPartitions)
			}
		}
	}
	// A source whose project_key names another project than its owner's (LOCK1, with a stale copy
	// there): a delete or a clear also deletes from LOCK1's partition, and locks that partition
	// and LABL's, no other. The partitions are read before the copies are, since that read locks
	// the partitions it names.
	exec(`alter table embeddings disable trigger meaning_vectors_relabel`)
	exec(`update embeddings set project_key = 'LOCK1' where kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings enable trigger meaning_vectors_relabel`)
	exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LOCK1', kind, id, owner_id, author_kind, model, embedding from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`)
	labelRemoval := func(write string) func(tx pgx.Tx, _ int) {
		return func(tx pgx.Tx, _ int) {
			txExec(tx, write)
			var others []string
			if err := tx.QueryRow(ctx, `
				with tree as (select inhrelid as relid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass)
				select coalesce(array_agg(distinct coalesce(i.indrelid, l.relation)::regclass::text), '{}')
				  from pg_locks l left join pg_index i on i.indexrelid = l.relation
				 where l.pid = pg_backend_pid() and l.locktype = 'relation'
				   and l.database = (select oid from pg_database where datname = current_database())
				   and coalesce(i.indrelid, l.relation) in (select relid from tree)
				   and coalesce(i.indrelid, l.relation) not in ('public.meaning_vectors'::regclass, 'public.meaning_vectors_p_labl'::regclass)`).Scan(&others); err != nil {
				t.Fatal(err)
			}
			if len(others) != 1 || others[0] != "meaning_vectors_p_lock1" {
				t.Fatalf("%q locked the partitions %v beside LABL's, want meaning_vectors_p_lock1 alone", write, others)
			}
			var left int
			if err := tx.QueryRow(ctx, `select (select count(*) from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1')
				+ (select count(*) from meaning_vectors_p_lock1 where kind = 'issue' and id = 'LABL-1')`).Scan(&left); err != nil || left != 0 {
				t.Fatalf("%q left %d copies in LABL's and LOCK1's partitions (%v), want none", write, left, err)
			}
		}
	}
	for what, write := range map[string]string{
		"a source delete under another project_key": `delete from embeddings where kind = 'issue' and id = 'LABL-1'`,
		"a vector clear under another project_key":  `update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`,
	} {
		for _, reading := range measure(what, labelRemoval(write)) {
			if reading.Vectors == 0 || reading.OtherPartitions >= 31 {
				t.Errorf("%s held %d locks on meaning_vectors, %d of them on other partitions; want some, on LOCK1's alone", what, reading.Vectors, reading.OtherPartitions)
			}
		}
	}
	exec(`delete from meaning_vectors where project_key = 'LOCK1' and kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings disable trigger meaning_vectors_relabel`)
	exec(`update embeddings set project_key = 'LABL' where kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings enable trigger meaning_vectors_relabel`)

	// Control: the delete the sync ran before reads every partition but the project's own.
	for _, reading := range measure("control: the former cross-partition delete", func(tx pgx.Tx, _ int) {
		txExec(tx, `delete from meaning_vectors where kind = 'issue' and id = 'LABL-1' and project_key is distinct from 'LABL'`)
	}) {
		if reading.OtherPartitions < 31 {
			t.Errorf("control: the former delete held %d locks on other partitions, want one at least on each of the 31 others", reading.OtherPartitions)
		}
	}
	// Control: without the WHEN clause, the enqueue's project_key target fires the sync on a text edit.
	exec(`drop trigger meaning_vectors_relabel on embeddings`)
	exec(`create trigger meaning_vectors_relabel after update of kind, id, project_key on embeddings
		for each row execute function meaning_vectors_embedding_update()`)
	for _, reading := range measure("control: a text edit under the trigger without WHEN", func(tx pgx.Tx, run int) {
		txExec(tx, `select embeddings_enqueue('issue', 'LABL-1', 'A control text ' || $1::int)`, run)
	}) {
		if reading.Vectors == 0 {
			t.Errorf("control: a text edit under the trigger without WHEN held no lock on meaning_vectors")
		}
	}
	// Control: under the default plan cache mode, the sync's sixth run builds a generic plan to
	// price it, and that plan locks every partition (ALTER FUNCTION drops the cached plans).
	exec(`alter function meaning_vectors_sync(text, text, text) reset plan_cache_mode`)
	if !slices.ContainsFunc(measure("control: a vector write under the default plan cache mode", vectorWrite), func(reading vectorLocks) bool {
		return reading.OtherPartitions >= 31
	}) {
		t.Errorf("control: no vector write under the default plan cache mode locked the other partitions")
	}
	// Control: the statement-level triggers' per-project deletes under the default plan cache mode.
	exec(`alter function meaning_vectors_embedding_delete_stmt() reset plan_cache_mode`)
	exec(`alter function meaning_vectors_embedding_clear_stmt() reset plan_cache_mode`)
	for what, write := range map[string]func(pgx.Tx, int){"a source delete": sourceDelete, "a vector clear": vectorClear} {
		if !slices.ContainsFunc(measure("control: "+what+" under the default plan cache mode", write), func(reading vectorLocks) bool {
			return reading.OtherPartitions >= 31
		}) {
			t.Errorf("control: no run of %s under the default plan cache mode locked the other partitions", what)
		}
	}
}
