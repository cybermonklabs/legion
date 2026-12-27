package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// cloneSeed makes each of clones a file copy of seed. The recorder's servers still hold sessions
// on seed, so it closes seed to new connections, ends those sessions, copies it and opens it again.
func cloneSeed(ctx context.Context, admin *pgx.Conn, seed string, clones ...string) error {
	quoted := pgx.Identifier{seed}.Sanitize()
	if _, err := admin.Exec(ctx, "alter database "+quoted+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the seed %s to connections: %w", seed, err)
	}
	defer func() {
		_, _ = admin.Exec(context.WithoutCancel(ctx), "alter database "+quoted+" with allow_connections true")
	}()
	for _, clone := range clones {
		for attempt := 0; ; attempt++ {
			if _, err := admin.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()`, seed); err != nil {
				return fmt.Errorf("end the sessions on the seed %s: %w", seed, err)
			}
			_, err := admin.Exec(ctx, "create database "+pgx.Identifier{clone}.Sanitize()+" template "+quoted+" strategy file_copy")
			var refusal *pgconn.PgError
			if err != nil && errors.As(err, &refusal) && refusal.Code == "55006" && attempt < 20 {
				time.Sleep(250 * time.Millisecond)
				continue
			}
			if err != nil {
				return fmt.Errorf("copy the seed %s to %s: %w", seed, clone, err)
			}
			break
		}
		if _, err := admin.Exec(ctx, "alter database "+pgx.Identifier{clone}.Sanitize()+" set jit = off"); err != nil {
			return fmt.Errorf("turn JIT off on %s: %w", clone, err)
		}
	}
	return nil
}

func dropDatabase(ctx context.Context, admin *pgx.Conn, name string) error {
	_, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
	return err
}

// prepareClone deletes the background duties' leases and passes the recorder's servers left, so
// that a served world runs its duties from its boot, as a fresh database's server does.
func prepareClone(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from duty_holds; delete from duty_passes`)
	return err
}

// changeLog is the schema the run adds to a clone: a table that each row trigger of every table of
// public writes the table, the operation and the row before and after to, in the writing
// transaction. A partitioned table's trigger reaches each partition, those made later included.
// The trigger is enabled always, so a session in replica mode writes the log too. An update that
// leaves a row as it was writes nothing.
const changeLog = `
create schema if not exists side_by_side;
create table if not exists side_by_side.changes (
	seq bigserial primary key,
	tbl text not null,
	op text not null,
	old jsonb,
	new jsonb
);
create or replace function side_by_side.log() returns trigger language plpgsql as $$
begin
	if tg_level = 'STATEMENT' then
		insert into side_by_side.changes (tbl, op) values (tg_table_name, tg_op);
	elsif tg_op = 'INSERT' then
		insert into side_by_side.changes (tbl, op, new) values (tg_table_name, tg_op, to_jsonb(new));
	elsif tg_op = 'UPDATE' then
		if to_jsonb(old) is distinct from to_jsonb(new) then
			insert into side_by_side.changes (tbl, op, old, new) values (tg_table_name, tg_op, to_jsonb(old), to_jsonb(new));
		end if;
	else
		insert into side_by_side.changes (tbl, op, old) values (tg_table_name, tg_op, to_jsonb(old));
	end if;
	return null;
end $$;
`

// publicTables answers the tables of public, a partitioned table once and none of its partitions.
func publicTables(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `
		select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and (c.relkind = 'p' or (c.relkind = 'r' and not c.relispartition))
		order by c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	return tables, nil
}

// installChangeLog adds the change log and its triggers to every table of public, and answers the
// tables it watches.
func installChangeLog(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	if _, err := pool.Exec(ctx, changeLog); err != nil {
		return nil, fmt.Errorf("add the change log: %w", err)
	}
	tables, err := publicTables(ctx, pool)
	if err != nil {
		return nil, err
	}
	for _, table := range tables {
		name := "public." + pgx.Identifier{table}.Sanitize()
		if _, err := pool.Exec(ctx, `
			create or replace trigger zz_side_by_side_rows after insert or update or delete on `+name+` for each row execute function side_by_side.log();
			alter table `+name+` enable always trigger zz_side_by_side_rows;
			create or replace trigger zz_side_by_side_truncate after truncate on `+name+` for each statement execute function side_by_side.log();
			alter table `+name+` enable always trigger zz_side_by_side_truncate;`); err != nil {
			return nil, fmt.Errorf("watch the table %s: %w", table, err)
		}
	}
	return tables, nil
}

// readChanges answers the changes logged after seq, in the order they were logged, and the last
// seq read.
func readChanges(ctx context.Context, pool *pgxpool.Pool, after int64) ([]change, int64, error) {
	rows, err := pool.Query(ctx, `select seq, tbl, op, old, new from side_by_side.changes where seq > $1 order by seq`, after)
	if err != nil {
		return nil, after, fmt.Errorf("read the change log: %w", err)
	}
	defer rows.Close()
	var changes []change
	last := after
	for rows.Next() {
		var seq int64
		var written change
		var old, new []byte
		if err := rows.Scan(&seq, &written.Table, &written.Op, &old, &new); err != nil {
			return nil, after, fmt.Errorf("read the change log: %w", err)
		}
		if written.Old, err = decodeRow(old); err != nil {
			return nil, after, err
		}
		if written.New, err = decodeRow(new); err != nil {
			return nil, after, err
		}
		changes, last = append(changes, written), seq
	}
	return changes, last, rows.Err()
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

// tableShapes reads each table's primary key, and the columns that hold a sequence's number: a
// column a sequence fills, and a column of one column's foreign key to such a column.
func tableShapes(ctx context.Context, pool *pgxpool.Pool) (map[string]tableShape, error) {
	shapes := map[string]tableShape{}
	shape := func(table string) tableShape {
		found, ok := shapes[table]
		if !ok {
			found = tableShape{Serial: map[string]string{}}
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
		  and a.atttypid in ('xid'::regtype, 'xid8'::regtype)`)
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
func snapshot(ctx context.Context, pool *pgxpool.Pool, tables []string) ([]change, error) {
	var rows []change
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
			rows = append(rows, change{Table: table, Op: "INSERT", New: values})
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
func stillOwed(ctx context.Context, pool *pgxpool.Pool, changed []change) ([]string, error) {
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
