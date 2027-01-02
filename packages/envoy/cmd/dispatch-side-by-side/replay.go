package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

func (s *sideServers) replay(ctx context.Context, rows []sidebyside.Change, shapes map[string]comparison.Table) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the replay: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var unheld []string
	columns := map[string]tableColumns{}
	for _, row := range rows {
		if row.Depth != 1 {
			continue
		}
		if _, read := columns[row.Table]; !read {
			if columns[row.Table], err = writableColumns(ctx, tx, row.Table); err != nil {
				return nil, err
			}
		}
		held, err := s.replayRow(ctx, tx, row, columns[row.Table], shapes[row.Table])
		if err != nil {
			return nil, fmt.Errorf("replay a row %s of %s: %w", strings.ToLower(row.Op), row.Table, err)
		}
		if !held {
			unheld = append(unheld, row.Table+" "+string(row.Old))
		}
	}
	return unheld, tx.Commit(ctx)
}

func qualified(table string) string { return pgx.Identifier{"public", table}.Sanitize() }

type tableColumns struct {
	names     []string
	sequences map[string]string
	moments   []string
}

func writableColumns(ctx context.Context, tx pgx.Tx, table string) (tableColumns, error) {
	rows, err := tx.Query(ctx, `
		select attname, coalesce(pg_get_serial_sequence($1, attname), ''), atttypid = 'timestamptz'::regtype
		from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and attgenerated = ''
		order by attnum`, qualified(table))
	if err != nil {
		return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	found := tableColumns{sequences: map[string]string{}}
	for rows.Next() {
		var name, sequence string
		var moment bool
		if err := rows.Scan(&name, &sequence, &moment); err != nil {
			rows.Close()
			return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
		}
		found.names = append(found.names, name)
		if sequence != "" {
			found.sequences[name] = sequence
		}
		if moment {
			found.moments = append(found.moments, name)
		}
	}
	if err := rows.Err(); err != nil {
		return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	return found, nil
}

func (s *sideServers) replayRow(ctx context.Context, tx pgx.Tx, row sidebyside.Change, columns tableColumns, shape comparison.Table) (bool, error) {
	name := qualified(row.Table)
	if row.Op == "TRUNCATE" {
		_, err := tx.Exec(ctx, "truncate "+name)
		return true, err
	}
	written, err := s.sideImage(ctx, tx, row.New, row.Op == "INSERT", columns, shape)
	if err != nil {
		return false, err
	}
	before, err := s.sideImage(ctx, tx, row.Old, false, columns, shape)
	if err != nil {
		return false, err
	}
	var where []string
	for _, key := range shape.Key {
		column := pgx.Identifier{key}.Sanitize()
		where = append(where, name+"."+column+" = prior."+column)
	}
	if len(where) == 0 {
		where = append(where, rowWithoutKey(name, sideMade(columns, shape)))
	}
	changed := membersIn(written, columns.names, before)
	overwrite := func(prior map[string]json.RawMessage) (bool, error) {
		if len(changed) == 0 {
			return true, nil
		}
		var set []string
		for _, column := range changed {
			set = append(set, column+" = replayed."+column)
		}
		updated, err := tx.Exec(ctx, "update "+name+" set "+strings.Join(set, ", ")+
			" from jsonb_populate_record(null::"+name+", $1::jsonb) replayed, jsonb_populate_record(null::"+name+", $2::jsonb) prior where "+
			strings.Join(where, " and "), written, prior)
		return updated.RowsAffected() > 0, err
	}
	switch row.Op {
	case "INSERT":
		made, err := aTriggerInserted(ctx, tx, row.Table, shape.Key, written)
		if err != nil {
			return false, err
		}
		if made {
			return overwrite(written)
		}
		list := strings.Join(changed, ", ")
		_, err = tx.Exec(ctx, "insert into "+name+" ("+list+") overriding system value select "+list+
			" from jsonb_populate_record(null::"+name+", $1::jsonb)", written)
		return true, err
	case "UPDATE":
		return overwrite(before)
	case "DELETE":
		deleted, err := tx.Exec(ctx, "delete from "+name+" using jsonb_populate_record(null::"+name+", $1::jsonb) prior where "+
			strings.Join(where, " and "), before)
		return deleted.RowsAffected() > 0, err
	}
	return false, fmt.Errorf("the operation %q is not one the change log writes", row.Op)
}

// aTriggerInserted reports whether a trigger of a row replayed earlier in this transaction inserted a row
// with the key of row: where one recorded statement wrote a row and the row its trigger writes, the
// trigger comes first here. It reads the change log and not the table, so the row may be gone since.
func aTriggerInserted(ctx context.Context, tx pgx.Tx, table string, key []string, row map[string]json.RawMessage) (bool, error) {
	if len(key) == 0 {
		return false, nil
	}
	same := make([]string, len(key))
	for index, name := range key {
		column := pgx.Identifier{name}.Sanitize()
		same[index] = "made." + column + " = replayed." + column
	}
	record := "jsonb_populate_record(null::" + qualified(table) + ", "
	var made bool
	if err := tx.QueryRow(ctx, "select exists (select from side_by_side.changes logged, "+record+"logged.new) made, "+record+"$2::jsonb) replayed"+
		" where logged.xact = pg_current_xact_id() and logged.tbl = $1 and logged.op = 'INSERT' and logged.depth > 1 and "+
		strings.Join(same, " and ")+")", table, row).Scan(&made); err != nil {
		return false, fmt.Errorf("read whether a trigger inserted the row: %w", err)
	}
	return made, nil
}

func sideMade(columns tableColumns, shape comparison.Table) []string {
	made := slices.Clone(columns.moments)
	for column, domain := range shape.Serial {
		if domain == comparison.TransactionIDs {
			made = append(made, column)
		}
	}
	slices.Sort(made)
	return made
}

func rowWithoutKey(name string, sideMade []string) string {
	quoted := make([]string, len(sideMade))
	for index, column := range sideMade {
		quoted[index] = "'" + strings.ReplaceAll(column, "'", "''") + "'"
	}
	without := " - array[" + strings.Join(quoted, ", ") + "]::text[]"
	return "(" + name + ".tableoid, " + name + ".ctid) = (select held.tableoid, held.ctid from " + name + " held where to_jsonb(held)" + without +
		" = to_jsonb(prior)" + without + " order by to_jsonb(held) <> to_jsonb(prior), held.ctid limit 1)"
}

func (s *sideServers) sideImage(ctx context.Context, tx pgx.Tx, recorded json.RawMessage, inserted bool, columns tableColumns, shape comparison.Table) (map[string]json.RawMessage, error) {
	if recorded == nil {
		return nil, nil
	}
	var image map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s.rewriteText(string(recorded))), &image); err != nil {
		return nil, fmt.Errorf("read a replayed row: %w", err)
	}
	for column, domain := range shape.Serial {
		value, ok := image[column]
		if !ok || string(value) == "null" {
			continue
		}
		if s.serials[domain] == nil {
			s.serials[domain] = map[string]string{}
		}
		if sequence, own := columns.sequences[column]; own && inserted {
			var next int64
			if err := tx.QueryRow(ctx, `select nextval($1::regclass)`, sequence).Scan(&next); err != nil {
				return nil, fmt.Errorf("number a replayed row of %s: %w", domain, err)
			}
			s.serials[domain][string(value)] = fmt.Sprint(next)
		}
		if mapped, known := s.serials[domain][string(value)]; known {
			image[column] = json.RawMessage(mapped)
		}
	}
	return image, nil
}

func membersIn(image map[string]json.RawMessage, columns []string, before map[string]json.RawMessage) []string {
	var named []string
	for _, column := range columns {
		value, ok := image[column]
		if !ok || before != nil && bytes.Equal(value, before[column]) {
			continue
		}
		named = append(named, pgx.Identifier{column}.Sanitize())
	}
	return named
}
