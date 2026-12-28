package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// replay writes the rows a drive's Setup wrote through the recorder's store to this side's clone of
// world, in the order the recorder logged them, each id an earlier answer taught this side
// rewritten to its own. The log holds the rows the tables' own triggers wrote too, so those
// triggers are off while the rows are written, the foreign keys still checked, and the change log's
// own triggers on, so that the rows are compared as the step's changes. A sequence a replayed row
// names a number of is raised past it, as the recorder's was.
func (s *sideServers) replay(ctx context.Context, world string, rows []sidebyside.Change, shapes map[string]tableShape) error {
	tx, err := s.pools[world].Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the replay: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tables []string
	for _, row := range rows {
		if !slices.Contains(tables, row.Table) {
			tables = append(tables, row.Table)
		}
	}
	held := map[string][]trigger{}
	columns := map[string][]string{}
	for _, table := range tables {
		if held[table], err = userTriggers(ctx, tx, table); err != nil {
			return err
		}
		for _, held := range held[table] {
			if _, err := tx.Exec(ctx, "alter table "+qualified(table)+" disable trigger "+pgx.Identifier{held.name}.Sanitize()); err != nil {
				return fmt.Errorf("hold the trigger %s of %s: %w", held.name, table, err)
			}
		}
		if columns[table], err = writableColumns(ctx, tx, table); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if err := s.replayRow(ctx, tx, row, columns[row.Table], shapes[row.Table]); err != nil {
			return fmt.Errorf("replay a row %s of %s: %w", strings.ToLower(row.Op), row.Table, err)
		}
	}
	for _, table := range tables {
		for _, held := range held[table] {
			if held.enabled == "D" {
				continue
			}
			mode := map[string]string{"A": "always ", "R": "replica "}[held.enabled]
			if _, err := tx.Exec(ctx, "alter table "+qualified(table)+" enable "+mode+"trigger "+pgx.Identifier{held.name}.Sanitize()); err != nil {
				return fmt.Errorf("let the trigger %s of %s run again: %w", held.name, table, err)
			}
		}
		if err := raiseSequences(ctx, tx, table); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

type trigger struct{ name, enabled string }

func qualified(table string) string { return pgx.Identifier{"public", table}.Sanitize() }

func userTriggers(ctx context.Context, tx pgx.Tx, table string) ([]trigger, error) {
	rows, err := tx.Query(ctx, `
		select tgname, tgenabled::text from pg_trigger
		where tgrelid = $1::regclass and not tgisinternal and tgname not like 'zz\_side\_by\_side\_%'
		order by tgname`, qualified(table))
	if err != nil {
		return nil, fmt.Errorf("list the triggers of %s: %w", table, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (trigger, error) {
		var held trigger
		return held, row.Scan(&held.name, &held.enabled)
	})
	if err != nil {
		return nil, fmt.Errorf("list the triggers of %s: %w", table, err)
	}
	return found, nil
}

// writableColumns are the columns of table a row can be written to: not dropped, and not computed.
func writableColumns(ctx context.Context, tx pgx.Tx, table string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		select attname from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and attgenerated = ''
		order by attnum`, qualified(table))
	if err != nil {
		return nil, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	return found, nil
}

func (s *sideServers) replayRow(ctx context.Context, tx pgx.Tx, row sidebyside.Change, columns []string, shape tableShape) error {
	name := qualified(row.Table)
	if row.Op == "TRUNCATE" {
		_, err := tx.Exec(ctx, "truncate "+name)
		return err
	}
	written, before := []byte(s.rewriteText(string(row.New))), []byte(s.rewriteText(string(row.Old)))
	var where []string
	for _, key := range shape.Key {
		column := pgx.Identifier{key}.Sanitize()
		where = append(where, name+"."+column+" = prior."+column)
	}
	if row.Op != "INSERT" && len(where) == 0 {
		return fmt.Errorf("the table has no primary key to name the row by")
	}
	switch row.Op {
	case "INSERT":
		named, err := membersIn(written, columns, nil)
		if err != nil {
			return err
		}
		list := strings.Join(named, ", ")
		_, err = tx.Exec(ctx, "insert into "+name+" ("+list+") overriding system value select "+list+
			" from jsonb_populate_record(null::"+name+", $1::jsonb)", string(written))
		return err
	case "UPDATE":
		changed, err := membersIn(written, columns, before)
		if err != nil || len(changed) == 0 {
			return err
		}
		var set []string
		for _, column := range changed {
			set = append(set, column+" = replayed."+column)
		}
		_, err = tx.Exec(ctx, "update "+name+" set "+strings.Join(set, ", ")+
			" from jsonb_populate_record(null::"+name+", $1::jsonb) replayed, jsonb_populate_record(null::"+name+", $2::jsonb) prior where "+
			strings.Join(where, " and "), string(written), string(before))
		return err
	case "DELETE":
		_, err := tx.Exec(ctx, "delete from "+name+" using jsonb_populate_record(null::"+name+", $1::jsonb) prior where "+
			strings.Join(where, " and "), string(before))
		return err
	}
	return fmt.Errorf("the operation %q is not one the change log writes", row.Op)
}

// membersIn answers, quoted, each writable column the row image holds, or where before is given,
// each that the image holds otherwise than before does.
func membersIn(image []byte, columns []string, before []byte) ([]string, error) {
	var now, then map[string]json.RawMessage
	if err := json.Unmarshal(image, &now); err != nil {
		return nil, fmt.Errorf("read a replayed row: %w", err)
	}
	if before != nil {
		if err := json.Unmarshal(before, &then); err != nil {
			return nil, fmt.Errorf("read a replayed row: %w", err)
		}
	}
	var named []string
	for _, column := range columns {
		value, ok := now[column]
		if !ok || before != nil && bytes.Equal(value, then[column]) {
			continue
		}
		named = append(named, pgx.Identifier{column}.Sanitize())
	}
	return named, nil
}

// raiseSequences raises each sequence a column of table takes its numbers from past the highest
// number the table holds, so that the side's next row gets a number the replay did not take.
func raiseSequences(ctx context.Context, tx pgx.Tx, table string) error {
	rows, err := tx.Query(ctx, `
		select attname, pg_get_serial_sequence($1, attname) from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and pg_get_serial_sequence($1, attname) is not null`, qualified(table))
	if err != nil {
		return fmt.Errorf("list the sequences of %s: %w", table, err)
	}
	sequences := map[string]string{}
	for rows.Next() {
		var column, sequence string
		if err := rows.Scan(&column, &sequence); err != nil {
			rows.Close()
			return fmt.Errorf("list the sequences of %s: %w", table, err)
		}
		sequences[column] = sequence
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list the sequences of %s: %w", table, err)
	}
	for _, column := range slices.Sorted(maps.Keys(sequences)) {
		if _, err := tx.Exec(ctx, `
			select setval($1::regclass, top) from (select max(`+pgx.Identifier{column}.Sanitize()+`)::bigint top from `+qualified(table)+`) highest
			where top > coalesce(pg_sequence_last_value($1::regclass), 0)`, sequences[column]); err != nil {
			return fmt.Errorf("raise the sequence of %s.%s: %w", table, column, err)
		}
	}
	return nil
}
