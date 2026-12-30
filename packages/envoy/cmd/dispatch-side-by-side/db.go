package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// databaseURL is the URL of database name on the server server names.
func databaseURL(server, name string) (string, error) {
	parsed, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("the database URL does not parse: %w", err)
	}
	parsed.Path = "/" + name
	return parsed.String(), nil
}

// cloneSeed makes each of clones a copy of seed, the database of a recorder's world on the server
// server names. A database copy needs a source no session is on, and the recorder's servers stay on
// seed, so the run restores a dump of seed into a template of its own and copies that. The template
// starts from template1, which holds the extensions the server's administrator installed, since the
// run's login may not create them.
func cloneSeed(ctx context.Context, admin *pgx.Conn, server, seed string, clones ...string) error {
	template := clones[0] + "_seed"
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{template}.Sanitize()+" template template1"); err != nil {
		return fmt.Errorf("make the template of the seed %s: %w", seed, err)
	}
	defer func() { _ = dropDatabase(context.WithoutCancel(ctx), admin, template) }()
	from, err := databaseURL(server, seed)
	if err != nil {
		return err
	}
	to, err := databaseURL(server, template)
	if err != nil {
		return err
	}
	installed, err := extensionsOf(ctx, to)
	if err != nil {
		return fmt.Errorf("read the extensions of the template of %s: %w", seed, err)
	}
	if err := dumpInto(ctx, from, to, installed); err != nil {
		return fmt.Errorf("copy the seed %s: %w", seed, err)
	}
	for _, clone := range clones {
		if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{clone}.Sanitize()+" template "+pgx.Identifier{template}.Sanitize()+" strategy file_copy"); err != nil {
			return fmt.Errorf("copy the seed %s to %s: %w", seed, clone, err)
		}
		if _, err := admin.Exec(ctx, "alter database "+pgx.Identifier{clone}.Sanitize()+" set jit = off"); err != nil {
			return fmt.Errorf("turn JIT off on %s: %w", clone, err)
		}
	}
	return nil
}

// extensionsOf lists the extensions of the database at address.
func extensionsOf(ctx context.Context, address string) ([]string, error) {
	conn, err := pgx.Connect(ctx, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `select extname from pg_extension order by extname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// dumpInto restores a dump of the database at from into the empty database at to, leaving out the
// extensions to already holds: only an extension's owner may comment on it, as a dump does.
func dumpInto(ctx context.Context, from, to string, installed []string) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	var dumpOut, restoreOut bytes.Buffer
	arguments := []string{"--format=custom", "--no-owner", "--no-acl", "--dbname=" + from}
	for _, extension := range installed {
		arguments = append(arguments, "--exclude-extension="+extension)
	}
	dump := exec.CommandContext(ctx, "pg_dump", arguments...)
	dump.Stdout, dump.Stderr = writer, &dumpOut
	restore := exec.CommandContext(ctx, "pg_restore", "--no-owner", "--no-acl", "--exit-on-error", "--dbname="+to)
	restore.Stdin, restore.Stderr = reader, &restoreOut
	if err := restore.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return fmt.Errorf("start pg_restore: %w", err)
	}
	_ = reader.Close()
	dumpErr := dump.Run()
	_ = writer.Close()
	restoreErr := restore.Wait()
	if dumpErr != nil {
		return fmt.Errorf("pg_dump: %w: %s", dumpErr, bytes.TrimSpace(dumpOut.Bytes()))
	}
	if restoreErr != nil {
		return fmt.Errorf("pg_restore: %w: %s", restoreErr, bytes.TrimSpace(restoreOut.Bytes()))
	}
	return nil
}

// checkDumpClient refuses a pg_dump older than the database server, which cannot read its catalog,
// or older than 17, which has no --exclude-extension.
func checkDumpClient(ctx context.Context, admin *pgx.Conn) error {
	out, err := exec.CommandContext(ctx, "pg_dump", "--version").Output()
	if err != nil {
		return fmt.Errorf("run pg_dump --version: %w", err)
	}
	found := regexp.MustCompile(`(\d+)\.\d+`).FindSubmatch(out)
	if found == nil {
		return fmt.Errorf("pg_dump --version answered %q, which names no version", bytes.TrimSpace(out))
	}
	client, _ := strconv.Atoi(string(found[1]))
	var serverNum int
	if err := admin.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&serverNum); err != nil {
		return fmt.Errorf("read the database server's version: %w", err)
	}
	if client < max(serverNum/10000, 17) {
		return fmt.Errorf("pg_dump %d is older than the database server, %d, or than 17", client, serverNum/10000)
	}
	return nil
}

func dropDatabase(ctx context.Context, admin *pgx.Conn, name string) error {
	_, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
	return err
}

// prepareClone deletes the background duties' leases and passes the recorder's servers left, so
// that a served world runs its duties from its boot, as a fresh database's server does, and has the
// clone make ids that sort as the other side's do.
func prepareClone(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `delete from duty_holds; delete from duty_passes`); err != nil {
		return err
	}
	return sidebyside.AlignIDs(ctx, pool)
}

// readChanges answers the changes the cursor has not read, in the order they were logged.
func readChanges(ctx context.Context, pool *pgxpool.Pool, cursor *sidebyside.ChangeCursor) ([]sidebyside.ComparisonChange, error) {
	logged, err := cursor.Next(ctx, pool)
	if err != nil {
		return nil, err
	}
	changes := make([]sidebyside.ComparisonChange, 0, len(logged))
	for _, row := range logged {
		written := sidebyside.ComparisonChange{Table: row.Table, Op: row.Op, Xact: row.Xact}
		if written.Old, err = decodeRow(row.Old); err != nil {
			return nil, err
		}
		if written.New, err = decodeRow(row.New); err != nil {
			return nil, err
		}
		changes = append(changes, written)
	}
	return changes, nil
}

func decodeRow(encoded []byte) (map[string]any, error) {
	if encoded == nil {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		return nil, fmt.Errorf("decode a logged row: %w", err)
	}
	return values, nil
}

// eventNumbers are the columns, by table.column, that name an event by its id and declare no foreign key.
var eventNumbers = []string{
	"answer_agreements.answer_event_id", "block_index_event_cursors.event_id", "comment_fallback_copies.event_id", "delivery_intents.event_id",
	"delivery_intents.receipt_event_id", "graph_backfill_horizon.event_id", "graph_nodes.source_event", "graph_tuples.source_event",
	"issue_last_event.last_event_id", "merge_bot_person_order_journal.answer_event_id", "outbox_role_copy_expiries.event_id",
	"outbox_role_undelivered_notes.event_id", "person_answers.event_id", "priority_nodes.source_event", "priority_tuples.source_event", "project_access_changes.event_id",
	"pull_request_closes.entry_event", "search_text_versions.event_id", "search_text_versions_fill.event_id", "suggestion_outcome_cursor.event_id",
	"word_questions.event_id", "word_records_cursor.event_id", "workflow_nodes.source_event", "workflow_tuples.source_event",
}

// tableShapes reads each table's primary key, and the columns that hold a sequence's number: a
// column a sequence fills, a column of one column's foreign key to such a column, and one of eventNumbers.
func tableShapes(ctx context.Context, pool *pgxpool.Pool) (map[string]sidebyside.ComparisonTable, error) {
	shapes := map[string]sidebyside.ComparisonTable{}
	shape := func(table string) sidebyside.ComparisonTable {
		found, ok := shapes[table]
		if !ok {
			found = sidebyside.ComparisonTable{Name: table, Serial: map[string]string{}}
		}
		return found
	}
	keys, err := pool.Query(ctx, `
		select c.relname, array_agg(a.attname::text order by k.ord)
		from pg_index i
		join pg_class c on c.oid = i.indrelid
		join pg_namespace n on n.oid = c.relnamespace
		cross join lateral unnest(i.indkey) with ordinality as k(attnum, ord)
		join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where i.indisprimary and n.nspname = 'public'
		group by c.relname`)
	if err != nil {
		return nil, fmt.Errorf("read the primary keys: %w", err)
	}
	for keys.Next() {
		var table string
		var columns []string
		if err := keys.Scan(&table, &columns); err != nil {
			keys.Close()
			return nil, fmt.Errorf("read the primary keys: %w", err)
		}
		found := shape(table)
		found.Key = columns
		shapes[table] = found
	}
	keys.Close()
	if err := keys.Err(); err != nil {
		return nil, fmt.Errorf("read the primary keys: %w", err)
	}
	serials, err := pool.Query(ctx, `
		with serial as (
			select c.oid as rel, c.relname, a.attnum, a.attname::text as col
			from pg_attribute a
			join pg_class c on c.oid = a.attrelid
			join pg_namespace n on n.oid = c.relnamespace
			left join pg_attrdef d on d.adrelid = c.oid and d.adnum = a.attnum
			where n.nspname = 'public' and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
			  and (a.attidentity <> '' or pg_get_expr(d.adbin, d.adrelid) like 'nextval(%')
		)
		select relname, col, relname || '.' || col from serial
		union
		select c.relname, a.attname::text, s.relname || '.' || s.col
		from pg_constraint k
		join serial s on s.rel = k.confrelid and s.attnum = k.confkey[1]
		join pg_class c on c.oid = k.conrelid
		join pg_attribute a on a.attrelid = k.conrelid and a.attnum = k.conkey[1]
		where k.contype = 'f' and cardinality(k.conkey) = 1
		union
		select c.relname, a.attname::text, 'a transaction id'
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
		  and a.atttypid in ('xid'::regtype, 'xid8'::regtype)
		union
		select c.relname, a.attname::text, '`+sidebyside.ComparisonEventsTable+`.id'
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
		  and c.relname || '.' || a.attname = any($1)`, eventNumbers)
	if err != nil {
		return nil, fmt.Errorf("read the sequences' columns: %w", err)
	}
	defer serials.Close()
	for serials.Next() {
		var table, column, domain string
		if err := serials.Scan(&table, &column, &domain); err != nil {
			return nil, fmt.Errorf("read the sequences' columns: %w", err)
		}
		found := shape(table)
		found.Serial[column] = domain
		shapes[table] = found
	}
	return shapes, serials.Err()
}

// snapshot answers every row of each of tables, each as an insert, for a comparison of two whole
// databases.
func snapshot(ctx context.Context, pool *pgxpool.Pool, tables []string) ([]sidebyside.ComparisonChange, error) {
	var rows []sidebyside.ComparisonChange
	for _, table := range tables {
		read, err := pool.Query(ctx, `select to_jsonb(t) from public.`+pgx.Identifier{table}.Sanitize()+` t`)
		if err != nil {
			return nil, fmt.Errorf("read the table %s: %w", table, err)
		}
		for read.Next() {
			var encoded []byte
			if err := read.Scan(&encoded); err != nil {
				read.Close()
				return nil, fmt.Errorf("read the table %s: %w", table, err)
			}
			values, err := decodeRow(encoded)
			if err != nil {
				read.Close()
				return nil, err
			}
			rows = append(rows, sidebyside.ComparisonChange{Table: table, Op: "INSERT", New: values})
		}
		read.Close()
		if err := read.Err(); err != nil {
			return nil, fmt.Errorf("read the table %s: %w", table, err)
		}
	}
	return rows, nil
}

// owedTables holds work a background pass owes: a queue, an owed or a pending table.
var owedTables = regexp.MustCompile(`(_queue|_owed|_pending)$|_owed_|_pending_`)

// stillOwed answers the tables among changed that still hold a row: work the settle did not see
// done.
func stillOwed(ctx context.Context, pool *pgxpool.Pool, changed []sidebyside.ComparisonChange) ([]string, error) {
	tables := map[string]bool{}
	for _, written := range changed {
		if owedTables.MatchString(written.Table) {
			tables[written.Table] = true
		}
	}
	var owed []string
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		var held bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from public.`+pgx.Identifier{table}.Sanitize()+`)`).Scan(&held); err != nil {
			return nil, fmt.Errorf("read whether %s holds owed work: %w", table, err)
		}
		if held {
			owed = append(owed, table)
		}
	}
	return owed, nil
}
