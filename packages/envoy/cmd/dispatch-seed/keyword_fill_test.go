package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
)

func assertKeywordFillCaughtUp(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	database := run.database
	var newest int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	if cursor := textversionstest.Cursor(t, database); newest == 0 || cursor != newest {
		t.Fatalf("the seed left the keyword fill's cursor at event %d, want the newest event %d", cursor, newest)
	}

	seeded := keywordRows(t, database)
	if len(seeded) == 0 {
		t.Fatal("the seed's keyword fill wrote no row, so this check compared nothing")
	}
	if _, err := database.Pool.Exec(ctx, `delete from search_text_versions; delete from search_text_versions_fill`); err != nil {
		t.Fatalf("empty the keyword table and its cursor: %v", err)
	}
	if err := filltest.ToHorizonUnpaced(ctx, database, events.NewHorizon(database.Pool), run.form); err != nil {
		t.Fatalf("the keyword fill refused the seeded log: %v", err)
	}
	if cursor := textversionstest.Cursor(t, database); cursor != newest {
		t.Fatalf("the keyword fill run again from no cursor stands at event %d, want the newest event %d", cursor, newest)
	}
	if refilled := keywordRows(t, database); !slices.Equal(seeded, refilled) {
		at := 0
		for at < min(len(seeded), len(refilled)) && seeded[at] == refilled[at] {
			at++
		}
		first := func(rows []string) string {
			if at < len(rows) {
				return rows[at]
			}
			return "no row"
		}
		t.Fatalf("the seed left %d keyword rows and the fill run again from no cursor wrote %d; at row %d in key order the seed's is %s and the fill's %s",
			len(seeded), len(refilled), at, first(seeded), first(refilled))
	}

	var cursor int64
	if err := database.Pool.QueryRow(ctx, `
		update search_text_versions_fill set event_id = event_id - 1 where id = 1
		returning event_id + 1
	`).Scan(&cursor); err != nil {
		t.Fatalf("move the keyword fill's cursor back one event: %v", err)
	}
	err := run.settleOwedWork(ctx)
	if _, restored := database.Pool.Exec(ctx, `update search_text_versions_fill set event_id = $1 where id = 1`, cursor); restored != nil {
		t.Fatalf("put the keyword fill's cursor back at event %d: %v", cursor, restored)
	}
	if err == nil {
		t.Fatalf("the settle step passed a data set whose keyword fill cursor stands at event %d, before the newest event %d", cursor-1, newest)
	}
	if !strings.Contains(err.Error(), "search_text_versions_fill") {
		t.Errorf("the settle step refused a keyword fill cursor behind the newest event without naming search_text_versions_fill: %v", err)
	}
}

func keywordRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select v::text from search_text_versions v order by v.kind, v.id, v.event_seq`)
	if err != nil {
		t.Fatalf("read the keyword rows: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keyword rows: %v", err)
	}
	return read
}
