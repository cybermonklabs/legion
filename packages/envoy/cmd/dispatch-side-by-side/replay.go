package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// replay writes the rows a drive's Setup wrote through the recorder's store to this side's clone, in
// the order the recorder logged them, each id an earlier answer taught this side
// rewritten to its own. It writes only the rows a statement wrote itself (depth 1), with the
// tables' triggers on, so that each trigger writes its rows and wakes its work as on the recorder;
// the rows the recorder's triggers wrote are left to this side's. A row inserted into a table that
// numbers its rows from a sequence takes this side's next number, since the side's sequence has not
// run in step with the recorder's; each later replayed row that names that number, as a foreign key
// or as the key of an update, names this side's number instead.
func (s *sideServers) replay(ctx context.Context, rows []sidebyside.Change, shapes map[string]sidebyside.ComparisonTable) ([]string, error) {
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

// tableColumns are the columns of a table a row can be written to (not dropped, and not computed),
// in their order, and the sequence each one that takes its numbers from one does.
type tableColumns struct {
	names     []string
	sequences map[string]string
}

func writableColumns(ctx context.Context, tx pgx.Tx, table string) (tableColumns, error) {
	rows, err := tx.Query(ctx, `
		select attname, coalesce(pg_get_serial_sequence($1, attname), '') from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and attgenerated = ''
		order by attnum`, qualified(table))
	if err != nil {
		return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	found := tableColumns{sequences: map[string]string{}}
	for rows.Next() {
		var name, sequence string
		if err := rows.Scan(&name, &sequence); err != nil {
			rows.Close()
			return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
		}
		found.names = append(found.names, name)
		if sequence != "" {
			found.sequences[name] = sequence
		}
	}
	if err := rows.Err(); err != nil {
		return tableColumns{}, fmt.Errorf("list the columns of %s: %w", table, err)
	}
	return found, nil
}

// replayRow writes one row, and answers whether the side held the row an update or a delete names.
func (s *sideServers) replayRow(ctx context.Context, tx pgx.Tx, row sidebyside.Change, columns tableColumns, shape sidebyside.ComparisonTable) (bool, error) {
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
	if row.Op != "INSERT" && len(where) == 0 {
		return false, fmt.Errorf("the table has no primary key to name the row by")
	}
	switch row.Op {
	case "INSERT":
		list := strings.Join(membersIn(written, columns.names, nil), ", ")
		_, err := tx.Exec(ctx, "insert into "+name+" ("+list+") overriding system value select "+list+
			" from jsonb_populate_record(null::"+name+", $1::jsonb)", written)
		return true, err
	case "UPDATE":
		changed := membersIn(written, columns.names, before)
		if len(changed) == 0 {
			return true, nil
		}
		var set []string
		for _, column := range changed {
			set = append(set, column+" = replayed."+column)
		}
		updated, err := tx.Exec(ctx, "update "+name+" set "+strings.Join(set, ", ")+
			" from jsonb_populate_record(null::"+name+", $1::jsonb) replayed, jsonb_populate_record(null::"+name+", $2::jsonb) prior where "+
			strings.Join(where, " and "), written, before)
		return updated.RowsAffected() > 0, err
	case "DELETE":
		deleted, err := tx.Exec(ctx, "delete from "+name+" using jsonb_populate_record(null::"+name+", $1::jsonb) prior where "+
			strings.Join(where, " and "), before)
		return deleted.RowsAffected() > 0, err
	}
	return false, fmt.Errorf("the operation %q is not one the change log writes", row.Op)
}

// sideImage answers a row image as this side writes it: each generated id rewritten to this side's
// own, and each sequence's number too. Where inserted, a column numbered from a sequence takes this
// side's next number, which each later image that names the recorder's number names instead.
func (s *sideServers) sideImage(ctx context.Context, tx pgx.Tx, recorded json.RawMessage, inserted bool, columns tableColumns, shape sidebyside.ComparisonTable) (map[string]json.RawMessage, error) {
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

// membersIn answers, quoted, each writable column the row image holds, or where before is given,
// each that the image holds otherwise than before does.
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
