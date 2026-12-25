package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const wholeTimestamp = `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`

const documentStart = `^\s*[{\[]`

type timeHold int

const (
	heldAsColumn timeHold = iota
	heldInJSON
	heldAsText
)

func timeHoldOf(dataType string) (timeHold, bool) {
	switch dataType {
	case "timestamp with time zone", "timestamp without time zone", "date":
		return heldAsColumn, true
	case "jsonb", "json":
		return heldInJSON, true
	case "text", "character varying":
		return heldAsText, true
	}
	return 0, false
}

func (hold timeHold) String() string {
	switch hold {
	case heldAsColumn:
		return "its own time"
	case heldInJSON:
		return "a time held in its JSON value"
	default:
		return "a time held in its text value"
	}
}

// newestTimeExpression is the newest time column holds over the rows of `seeded`, an aggregate of
// the one pass newestTimesQuery makes over its table. pattern names the two patterns a held time
// is read by.
func newestTimeExpression(column string, hold timeHold) string {
	value := "seeded." + pgx.Identifier{column}.Sanitize()
	heldIn := func(document string) string {
		return fmt.Sprintf(`max((select max((held.item #>> '{}')::timestamptz)
			from jsonb_path_query(%s, 'strict $.**') as held(item)
			where jsonb_typeof(held.item) = 'string' and held.item #>> '{}' ~ pattern.whole))`, document)
	}
	switch hold {
	case heldAsColumn:
		return fmt.Sprintf(`max(%s)::timestamptz`, value)
	case heldInJSON:
		return heldIn(value + "::jsonb")
	default:
		return heldIn(fmt.Sprintf(`case
				when %[1]s ~ pattern.whole then to_jsonb(%[1]s)
				when %[1]s ~ pattern.document and pg_input_is_valid(%[1]s, 'jsonb') then %[1]s::jsonb
			end`, value))
	}
}

// newestTimesQuery reads the newest time of each of columns, all of table, in one pass over the
// table, with wholeTimestamp and documentStart as $1 and $2.
func newestTimesQuery(table string, columns []*timeColumn) string {
	newest := make([]string, len(columns))
	for index, c := range columns {
		newest[index] = newestTimeExpression(c.column, c.hold)
	}
	return `select ` + strings.Join(newest, ", ") + `
		from (select $1::text as whole, $2::text as document) as pattern, ` + pgx.Identifier{table}.Sanitize() + ` as seeded`
}

type timeColumn struct {
	table, column string
	hold          timeHold
	sampled       bool
	newest        *time.Time
	endless       bool
}

var sampleIdentifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

func sampledColumns() map[string]map[string]bool {
	sampled := make(map[string]map[string]bool, len(checksums))
	for _, item := range checksums {
		names := map[string]bool{}
		for _, name := range sampleIdentifier.FindAllString(item.columns, -1) {
			names[name] = true
		}
		sampled[item.table] = names
	}
	return sampled
}

// timeColumnsOf lists the time-holding columns of the public schema's base tables, each with the
// data_type information_schema.columns gives it (the same CASE), read from the catalogue itself:
// the information_schema views take over a second to list a seeded database's columns, and the
// catalogue some milliseconds.
func timeColumnsOf(ctx context.Context, database *store.Store) ([]timeColumn, error) {
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text, a.attname::text,
		       case when t.typtype = 'd' then
		              case when bt.typelem <> 0 and bt.typlen = -1 then 'ARRAY'
		                   when nbt.nspname = 'pg_catalog' then format_type(t.typbasetype, null)
		                   else 'USER-DEFINED' end
		            else
		              case when t.typelem <> 0 and t.typlen = -1 then 'ARRAY'
		                   when nt.nspname = 'pg_catalog' then format_type(a.atttypid, null)
		                   else 'USER-DEFINED' end
		       end
		from pg_class c
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		join pg_type t on t.oid = a.atttypid
		join pg_namespace nt on nt.oid = t.typnamespace
		left join pg_type bt on t.typtype = 'd' and bt.oid = t.typbasetype
		left join pg_namespace nbt on nbt.oid = bt.typnamespace
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		  and (pg_has_role(c.relowner, 'USAGE')
		       or has_column_privilege(c.oid, a.attnum, 'SELECT, INSERT, UPDATE, REFERENCES'))
		order by c.relname, a.attnum
	`)
	if err != nil {
		return nil, fmt.Errorf("list the columns: %w", err)
	}
	type catalogColumn struct{ table, column, dataType string }
	listed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogColumn, error) {
		var c catalogColumn
		err := row.Scan(&c.table, &c.column, &c.dataType)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the columns: %w", err)
	}
	sampled := sampledColumns()
	var columns []timeColumn
	for _, c := range listed {
		hold, holds := timeHoldOf(c.dataType)
		if !holds {
			continue
		}
		names, sampledTable := sampled[c.table]
		if sampledTable && !names[c.column] {
			continue
		}
		columns = append(columns, timeColumn{table: c.table, column: c.column, hold: hold, sampled: sampledTable})
	}
	return columns, nil
}

func assertNoSeededTimeAfterTheRead(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var readAt time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&readAt); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	columns, err := timeColumnsOf(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	reading, readCtx := errgroup.WithContext(ctx)
	reading.SetLimit(readsAtOnce)
	for first := 0; first < len(columns); {
		table := columns[first].table
		var held []*timeColumn
		for ; first < len(columns) && columns[first].table == table; first++ {
			held = append(held, &columns[first])
		}
		reading.Go(func() error {
			newest := make([]pgtype.Timestamptz, len(held))
			scanned := make([]any, len(held))
			for index := range newest {
				scanned[index] = &newest[index]
			}
			if err := database.Pool.QueryRow(readCtx, newestTimesQuery(table, held), wholeTimestamp, documentStart).Scan(scanned...); err != nil {
				return fmt.Errorf("read the newest times of %s: %w", table, err)
			}
			for index, c := range held {
				switch {
				case newest[index].InfinityModifier == pgtype.Infinity:
					c.endless = true
				case newest[index].Valid && newest[index].InfinityModifier == pgtype.Finite:
					c.newest = &newest[index].Time
				}
			}
			return nil
		})
	}
	if err := reading.Wait(); err != nil {
		t.Fatal(err)
	}

	var newest, newestSeeded *timeColumn
	read := map[timeHold]int{}
	foundSeeded := map[timeHold]int{}
	for index := range columns {
		c := &columns[index]
		read[c.hold]++
		if c.endless {
			t.Errorf("%s.%s holds %s at infinity, after the read at %s", c.table, c.column, c.hold,
				readAt.UTC().Format(time.RFC3339Nano))
			continue
		}
		if c.newest == nil {
			continue
		}
		if c.newest.After(readAt) {
			t.Errorf("%s.%s holds %s %s, after the read at %s", c.table, c.column, c.hold,
				c.newest.UTC().Format(time.RFC3339Nano), readAt.UTC().Format(time.RFC3339Nano))
		}
		if newest == nil || c.newest.After(*newest.newest) {
			newest = c
		}
		if !c.sampled {
			continue
		}
		foundSeeded[c.hold]++
		if newestSeeded == nil || c.newest.After(*newestSeeded.newest) {
			newestSeeded = c
		}
	}
	t.Logf("read at %s: %d timestamp or date columns, %d JSON columns and %d text columns; of the tables checksums samples, %d, %d and %d of them hold a time",
		readAt.UTC().Format(time.RFC3339Nano), read[heldAsColumn], read[heldInJSON], read[heldAsText],
		foundSeeded[heldAsColumn], foundSeeded[heldInJSON], foundSeeded[heldAsText])
	if newest != nil {
		t.Logf("the newest finite time is %s, %s of %s.%s", newest.newest.UTC().Format(time.RFC3339Nano), newest.hold,
			newest.table, newest.column)
	}
	if newestSeeded == nil {
		t.Fatal("no column of the tables checksums samples holds a time, so the read read none of the seed's rows")
	}
	t.Logf("the newest finite time the seed chose is %s, %s of %s.%s", newestSeeded.newest.UTC().Format(time.RFC3339Nano),
		newestSeeded.hold, newestSeeded.table, newestSeeded.column)
	if end := baseTime.Add(seedSpan); newestSeeded.newest.Before(end) {
		t.Fatalf("the newest finite time the seed chose is %s, before the span's end %s, where the seed dates rows at every scale, so the read missed them",
			newestSeeded.newest.UTC().Format(time.RFC3339), end.Format(time.RFC3339))
	}
	if foundSeeded[heldAsColumn] == 0 {
		t.Fatal("no timestamp or date column of the tables checksums samples holds a time, so the reader of a column is shown to read nothing")
	}
	if foundSeeded[heldInJSON] == 0 {
		t.Fatal("no JSON value of the tables checksums samples holds a time, so the reader of a JSON value is shown to read nothing")
	}
	if foundSeeded[heldAsText] == 0 {
		t.Fatal("no text value of the tables checksums samples is a time, so the reader of a text value is shown to read nothing")
	}
}
