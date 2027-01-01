package main

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The sources the wrong builds change, under packages/envoy.
const (
	migrationsDirectory = "internal/dispatch/store/migrations"
	migrationSource     = migrationsDirectory + "/20261224022140_embeddings_write_counts.up.sql"
	sweepSource         = "internal/dispatch/store/embeddings_write_counts.go"
	triggersSource      = "internal/dispatch/store/embeddings_write_counts_triggers.go"
)

// change replaces one text of a source, which must hold it exactly once. A change whose old is
// empty and whose between is set replaces the text from between[0] to the end of between[1].
type change struct {
	source, old, new string
	between          [2]string
}

// wrongBuild is one compiled wrong build of the write counts: what it changes, the case it runs,
// the predicates that case must fail, and the predicates it may also fail. The check requires
// every one of fails, no failure outside fails and mayFail, and no error.
type wrongBuild struct {
	name, kills    string
	fails, mayFail []string
	changes        []change
}

// keptByToastValue is the trigger function's test of a kept TOAST value, as the migration writes it.
const keptByToastValue = "pg_catalog.pg_column_toast_chunk_id(o.embedding) = pg_catalog.pg_column_toast_chunk_id(n.embedding)"

// elsewhere makes every row the trigger function appends go through dblink, a connection and a
// transaction of their own back to the server, through its own socket and port, which commit
// whatever the writing transaction does.
const elsewhere = `
create extension if not exists dblink;
create function public.embeddings_write_counts_elsewhere() returns trigger
language plpgsql as $$
begin
  if pg_catalog.current_setting('write_counts.elsewhere', true) = 'on' then
    return new;
  end if;
  perform public.dblink_exec(pg_catalog.format('host=%s port=%s dbname=%s user=%s',
      pg_catalog.split_part(pg_catalog.current_setting('unix_socket_directories'), ',', 1),
      pg_catalog.current_setting('port'), pg_catalog.current_database(), current_user),
    pg_catalog.format('set write_counts.elsewhere = on; insert into public.embeddings_write_counts (class, n, at) values (%L, %s, %L)',
      new.class, new.n, new.at));
  return null;
end;
$$;
create trigger embeddings_write_counts_elsewhere before insert on public.embeddings_write_counts
  for each row execute function public.embeddings_write_counts_elsewhere();
`

// hotFlag counts the statement's HOT updates, which this transaction's statistics hold, as the
// updates that keep the vector and every other update as one that changes it. An update of model is
// never HOT, because the index embeddings_vector_model reads that column.
const hotFlag = `  else
    declare
      v_hot bigint := pg_catalog.pg_stat_get_xact_tuples_hot_updated(tg_relid)
        - coalesce(nullif(pg_catalog.current_setting('write_counts.hot_seen', true), '')::bigint, 0);
      v_all bigint := (select pg_catalog.count(*) from n);
    begin
      perform pg_catalog.set_config('write_counts.hot_seen', pg_catalog.pg_stat_get_xact_tuples_hot_updated(tg_relid)::text, true);
      insert into public.embeddings_write_counts (class, n)
      select v.class, v.n from (values ('update_keep', v_hot), ('update_vector', v_all - v_hot)) v (class, n) where v.n > 0;
    end;
  end if;`

// The read-time wrong build keeps no time of the write: each row is written at 'infinity', which no
// retention delete and no fold reaches, and the server stamps it with the moment its sweep reads
// it, before the sweep's own statements.
const readTimeStamp = `if _, err := pool.Exec(ctx, "update embeddings_write_counts set at = now() where at = 'infinity'"); err != nil {
		return 0, 0, err
	}
	tag, err := pool.Exec(ctx, sweepExpiredWriteCounts,`

// inMigration is the three triggers created by the migration itself, as the counts first shipped.
const inMigration = `
end;
$$;
set local lock_timeout = '500ms';
create trigger embeddings_write_counts_insert after insert on public.embeddings
  referencing new table as n for each statement execute function public.embeddings_write_counts_append();
create trigger embeddings_write_counts_update after update on public.embeddings
  referencing old table as o new table as n for each statement execute function public.embeddings_write_counts_append();
create trigger embeddings_write_counts_delete after delete on public.embeddings
  referencing old table as o for each statement execute function public.embeddings_write_counts_append();`

// createLoop is the install's creation of the missing triggers, in its one transaction.
const createLoop = `		if _, err := tx.Exec(ctx, trigger.create); err != nil {
			return time.Time{}, false, fmt.Errorf("create the write counts' trigger %s: %w", trigger.name, err)
		}
`

// ownTransactions commits each trigger the install creates in a transaction of its own.
const ownTransactions = createLoop + `		if err := tx.Commit(ctx); err != nil {
			return time.Time{}, false, err
		}
		if tx, err = pool.Begin(ctx); err != nil {
			return time.Time{}, false, err
		}
		if _, err := tx.Exec(ctx, "lock table public.embeddings in share row exclusive mode"); err != nil {
			return time.Time{}, false, err
		}
`

// recheck is the install's read of pg_trigger inside its transaction, under its lock.
const recheck = `	present, start, err := writeCountsTriggers(ctx, tx)
	if err != nil || complete(present, start) {
		return start, false, err
	}
`

// installSignature is the install attempt's declaration line.
const installSignature = "func InstallEmbeddingsWriteCountsTriggers(ctx context.Context, pool *Pool) (coverageStart time.Time, created bool, err error) {\n"

// retriedInstall wraps the install attempt in a retry of a duplicate_object, which hides the
// duplicate from the attempt's caller.
const retriedInstall = `func InstallEmbeddingsWriteCountsTriggers(ctx context.Context, pool *Pool) (time.Time, bool, error) {
	at, created, err := installOnce(ctx, pool)
	if ReadSQLState(err).Is(pgerrcode.DuplicateObject) {
		return installOnce(ctx, pool)
	}
	return at, created, err
}

func installOnce(ctx context.Context, pool *Pool) (coverageStart time.Time, created bool, err error) {
`

// insertTrigger is the INSERT trigger's entry in the install's set of triggers.
const insertTrigger = "\t{\"embeddings_write_counts_insert\", `create trigger embeddings_write_counts_insert after insert on public.embeddings\n" +
	"  referencing new table as n\n  for each statement execute function public.embeddings_write_counts_append()`},\n"

// wrongBuilds are the wrong builds of the check.
var wrongBuilds = []wrongBuild{
	{"in-migration", "i", []string{"i/serves_behind_holder"}, nil, []change{{
		source: migrationSource, old: "\nend;\n$$;", new: inMigration,
	}}},
	{"own-transactions", "i", []string{"i/atomic"}, []string{"i/race", "i/race_duplicate_object", "i/coverage_start", "i/previous_build", "i/pg_trigger"}, []change{{
		source: triggersSource, old: createLoop, new: ownTransactions,
	}}},
	{"no-recheck", "i", []string{"i/race_duplicate_object"}, []string{"i/race"}, []change{{
		source: triggersSource, old: recheck, new: "\tvar present []string\n",
	}}},
	{"no-recheck-retried", "i", []string{"i/race_duplicate_object"}, []string{"i/race"}, []change{
		{source: triggersSource, old: recheck, new: "\tvar present []string\n"},
		{source: triggersSource, old: installSignature, new: retriedInstall},
	}},
	{"separate-transaction", "b", []string{"b/rollback"}, nil, []change{{
		source: migrationSource,
		old:    "create index embeddings_write_counts_at on public.embeddings_write_counts (at);\n",
		new:    "create index embeddings_write_counts_at on public.embeddings_write_counts (at);\n" + elsewhere,
	}}},
	{"embedded-at", "a", []string{"a/upsert_update"}, []string{"a/update_vector_null"}, []change{
		{source: migrationSource, old: "                   when " + keptByToastValue + " then 'update_keep'\n", new: ""},
		{source: migrationSource, old: "when o.embedding is distinct from n.embedding then 'update_vector'", new: "when o.embedded_at is distinct from n.embedded_at then 'update_vector'"},
	}},
	{"first-vector-as-vector", "a", []string{"a/update_embed"}, nil, []change{{
		source: migrationSource, old: "                   when o.embedding is null and n.embedding is not null then 'update_embed'\n", new: "",
	}}},
	{"hot-flag", "a", []string{"a/update_keep", "a/upsert_update"}, []string{"a/update_embed"}, []change{{
		source:  migrationSource,
		new:     hotFlag,
		between: [2]string{"  else\n    insert into public.embeddings_write_counts (class, n)\n", "    group by w.class;\n  end if;"},
	}}},
	{"no-insert-trigger", "a", []string{"a/insert", "a/upsert_insert"}, nil, []change{{
		source: triggersSource, old: insertTrigger, new: "",
	}}},
	{"write-time", "c", []string{"c/first_transaction", "c/second_transaction", "c/hourly", "d/delete"}, nil, []change{{
		source: migrationSource,
		old:    "at timestamptz not null default now()",
		new:    "at timestamptz not null default pg_catalog.clock_timestamp()",
	}}},
	{"read-time", "c", []string{"c/first_transaction", "c/second_transaction", "c/hourly", "d/delete"}, nil, []change{
		{source: migrationSource, old: "at timestamptz not null default now()", new: "at timestamptz not null default 'infinity'"},
		{source: sweepSource, old: "tag, err := pool.Exec(ctx, sweepExpiredWriteCounts,", new: readTimeStamp},
	}},
	{"rollup-drops-class", "f", []string{"f/totals"}, nil, []change{{
		source: sweepSource,
		old:    "select class, sum(n), hour from rolled group by class, hour",
		new:    "select class, sum(n), hour from rolled where class <> 'update_keep' group by class, hour",
	}}},
	{"null-chunk-kept", "a", []string{"a/update_vector"}, []string{"a/update_embed", "a/update_vector_null"}, []change{{
		source: migrationSource,
		old:    keptByToastValue,
		new:    "coalesce(" + keptByToastValue + ", true)",
	}}},
}

// writeMutants writes each wrong build's changed sources and its go build -overlay file under
// output/<name>/, and output/wrong-builds.tsv, one line for each: its name, its case, the
// predicates it must fail and those it may also fail (each comma-separated, - for none), its
// overlay and the SHA-256 of its changed sources. It checks every change before it writes
// anything, and refuses a directory that is already there rather than overwrite it.
func writeMutants(root, output string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	sources := map[string]string{}
	read := func(source string) (string, error) {
		path := filepath.Join(root, "packages/envoy", source)
		if text, ok := sources[path]; ok {
			return text, nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		sources[path] = string(data)
		return string(data), nil
	}
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	type written struct {
		build   wrongBuild
		changed map[string]string // absolute source path to its changed text
	}
	var builds []written
	for _, build := range wrongBuilds {
		changed := map[string]string{}
		for _, c := range build.changes {
			path := filepath.Join(root, "packages/envoy", c.source)
			text, ok := changed[path]
			if !ok {
				if text, err = read(c.source); err != nil {
					return err
				}
			}
			if c.between != [2]string{} {
				if text, err = replaceBetween(text, c.between[0], c.between[1], c.new); err != nil {
					return fmt.Errorf("%s: %w", build.name, err)
				}
			} else {
				if strings.Count(text, c.old) != 1 {
					return fmt.Errorf("%s: %s holds %q %d times, want once", build.name, c.source, c.old, strings.Count(text, c.old))
				}
				text = strings.Replace(text, c.old, c.new, 1)
			}
			changed[path] = text
		}
		for path, text := range changed {
			if text == sources[path] {
				return fmt.Errorf("%s changes nothing of %s", build.name, path)
			}
		}
		builds = append(builds, written{build, changed})
	}
	if err := os.MkdirAll(output, 0o700); err != nil {
		return err
	}
	var table strings.Builder
	for _, w := range builds {
		directory := filepath.Join(output, w.build.name)
		if err := os.Mkdir(directory, 0o700); err != nil {
			return fmt.Errorf("make the directory of %s: %w", w.build.name, err)
		}
		replace := map[string]string{}
		digest := sha256.New()
		for _, path := range slices.Sorted(maps.Keys(w.changed)) {
			copied := filepath.Join(directory, filepath.Base(path))
			if err := os.WriteFile(copied, []byte(w.changed[path]), 0o600); err != nil {
				return err
			}
			replace[path] = copied
			digest.Write([]byte(w.changed[path]))
		}
		var changed []int
		for _, migration := range migrations {
			if _, ok := w.changed[filepath.Join(root, "packages/envoy", migrationsDirectory, migration.Name)]; ok {
				changed = append(changed, migration.Version)
			}
		}
		for _, baseline := range pgmigrate.BaselinesCovering(migrations, changed...) {
			replace[filepath.Join(root, "packages/envoy", migrationsDirectory, baseline)] = ""
		}
		overlay := filepath.Join(directory, "overlay.json")
		if _, err := writeJSON(overlay, map[string]map[string]string{"Replace": replace}); err != nil {
			return err
		}
		fmt.Fprintf(&table, "%s\t%s\t%s\t%s\t%s\t%x\n", w.build.name, w.build.kills, list(w.build.fails), list(w.build.mayFail), overlay, digest.Sum(nil))
	}
	return os.WriteFile(filepath.Join(output, "wrong-builds.tsv"), []byte(table.String()), 0o600)
}

// list is predicates comma-separated, or - for none, so that no field of the table is empty.
func list(predicates []string) string {
	if len(predicates) == 0 {
		return "-"
	}
	return strings.Join(predicates, ",")
}

// replaceBetween replaces the text from the start of first to the end of last, each of which the
// text must hold exactly once, first before last, with replacement.
func replaceBetween(text, first, last, replacement string) (string, error) {
	if strings.Count(text, first) != 1 || strings.Count(text, last) != 1 {
		return "", fmt.Errorf("the source holds %q %d times and %q %d times, want each once", first, strings.Count(text, first), last, strings.Count(text, last))
	}
	begin := strings.Index(text, first)
	end := strings.Index(text, last) + len(last)
	if end <= begin {
		return "", fmt.Errorf("%q does not come before %q", first, last)
	}
	return text[:begin] + replacement + text[end:], nil
}
