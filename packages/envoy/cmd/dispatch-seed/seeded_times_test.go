package main

import (
	"context"
	"fmt"
	"regexp"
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

func newestTimeQuery(table, column string, hold timeHold) (string, []any) {
	from := pgx.Identifier{table}.Sanitize()
	value := "seeded." + pgx.Identifier{column}.Sanitize()
	heldIn := func(document string) string {
		return fmt.Sprintf(`select max((held.item #>> '{}')::timestamptz)
			from %s as seeded, jsonb_path_query(%s, 'strict $.**') as held(item)
			where jsonb_typeof(held.item) = 'string' and held.item #>> '{}' ~ $1`, from, document)
	}
	switch hold {
	case heldAsColumn:
		return fmt.Sprintf(`select max(%s)::timestamptz from %s as seeded`, value, from), nil
	case heldInJSON:
		return heldIn(value + "::jsonb"), []any{wholeTimestamp}
	default:
		return heldIn(fmt.Sprintf(`case
				when %[1]s ~ $1 then to_jsonb(%[1]s)
				when %[1]s ~ $2 and pg_input_is_valid(%[1]s, 'jsonb') then %[1]s::jsonb
			end`, value)), []any{wholeTimestamp, documentStart}
	}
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

func timeColumnsOf(ctx context.Context, database *store.Store) ([]timeColumn, error) {
	rows, err := database.Pool.Query(ctx, `
		select c.table_name, c.column_name, c.data_type
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		order by c.table_name, c.ordinal_position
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

// assertNoSeededTimeAfterTheRead holds every time the seed wrote to be before the moment the test
// reads them, read off the database's clock first: the newest value of each timestamp or date
// column, the newest timestamp held at any depth of each JSON column's values, and the newest
// timestamp of each text column, read from a value that is wholly a timestamp (a value tuple's
// to_id among them) or held at any depth of a value that is a JSON document (graph_tuples.to_id
// of a value tuple that holds an ask's resolution), of every column of the public schema's
// tables except those checksums leaves out (sampledColumns). A row dated after its run is a row
// from the future, and a Dispatch server that reads its clock over a seeded time must find it in
// its past, as it finds every row of production: an age read off a time in its future is
// negative. It fails naming each
// column whose newest time is after the read. Of the tables checksums samples, whose times are
// each the seed's choice, since checksums leaves out every column the clock fills, it refuses a
// read that found no time at the span's end (the seed dates rows there at every scale, so such a
// read read none of the seed's rows) or none in a timestamp or date column, a JSON value or a
// text value (so each of the three readers is shown to read the seed's).
//
// Negative control: with baseTime at 2026-01-01T00:00:00Z the seed dates rows at the span's end,
// 2027-01-01, and past it, up to 2027-02-06, and this assertion fails naming each such column
// (issues.created_at and issues.closed_at among them) until those dates have passed.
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
	for index := range columns {
		c := &columns[index]
		reading.Go(func() error {
			query, arguments := newestTimeQuery(c.table, c.column, c.hold)
			var newest pgtype.Timestamptz
			if err := database.Pool.QueryRow(readCtx, query, arguments...).Scan(&newest); err != nil {
				return fmt.Errorf("read the newest time of %s.%s: %w", c.table, c.column, err)
			}
			switch {
			case newest.InfinityModifier == pgtype.Infinity:
				c.endless = true
			case newest.Valid && newest.InfinityModifier == pgtype.Finite:
				c.newest = &newest.Time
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
