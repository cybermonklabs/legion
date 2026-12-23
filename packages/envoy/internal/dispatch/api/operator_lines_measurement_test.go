package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeasureSearchWordCountsOperatorLines(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	for _, statement := range []string{
		`update search_items_fill set done = true, completed_at = now()`,
		`insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		 values ('issue', 'MEASUREA-1', 'MEASUREA', now(), 'issue', 'MEASUREA-1', 'alpha beta', 'alpha beta'::tsvector),
		        ('issue', 'MEASUREA-2', 'MEASUREA', now(), 'issue', 'MEASUREA-2', 'beta', 'beta'::tsvector),
		        ('issue', 'MEASUREB-1', 'MEASUREB', now(), 'issue', 'MEASUREB-1', 'gamma', 'gamma'::tsvector),
		        ('issue', 'MEASUREC-1', 'MEASUREC', now(), 'issue', 'MEASUREC-1', 'delta', 'delta'::tsvector)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	walkCtx, stop := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchWordCountsFillOn(walkCtx, fake, database, leases)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the measurement loop to stop", returned)
	}()
	wait := fake.AwaitArmed(t, "the measurement loop's first wait", 1)
	lookAgain := func(phase string) {
		t.Helper()
		fake.Set(wait[0])
		wait = fake.AwaitArmed(t, "the measurement loop's wait after "+phase, 1)
	}
	last := 0
	emit := func(phase string) {
		t.Helper()
		var projects, words json.RawMessage
		if err := database.Pool.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(p) order by p.project_key), '[]'::jsonb)
			from search_word_projects p where project_key in ('MEASUREA', 'MEASUREB', 'MEASUREC')`).Scan(&projects); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(c) order by c.project_key, c.word), '[]'::jsonb)
			from search_word_counts c where project_key in ('MEASUREA', 'MEASUREB', 'MEASUREC')`).Scan(&words); err != nil {
			t.Fatal(err)
		}
		relists, err := database.SearchWordCountsRelists(ctx)
		if err != nil {
			t.Fatal(err)
		}
		all := records.Records()
		lines := make([]map[string]any, 0, len(all)-last)
		for _, record := range all[last:] {
			attrs := map[string]any{}
			record.Attrs(func(attr slog.Attr) bool {
				attrs[attr.Key] = attr.Value.Any()
				return true
			})
			lines = append(lines, map[string]any{"time": record.Time, "level": record.Level.String(), "message": record.Message, "attrs": attrs})
		}
		last = len(all)
		out, err := json.Marshal(map[string]any{"phase": phase, "projects": projects, "words": words, "relists": relists, "lines": lines})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("COUNTS_OPERATOR_MEASUREMENT %s", out)
	}
	emit("initial-empty-look")
	lookAgain("a second empty look")
	emit("stable-empty-look")
	for _, statement := range []string{
		`delete from search_word_counts where project_key = 'MEASUREA' and word = 'alpha'`,
		`delete from search_items where kind = 'issue' and id = 'MEASUREA-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.RecountSearchWordCounts(ctx, "MEASUREC"); err != nil {
		t.Fatal(err)
	}
	emit("one-trigger-relist-and-one-manual-recount-pending")
	lookAgain("the walk")
	emit("walk-finished")
	lookAgain("the first empty look after the walk")
	emit("empty-after-walk")
	lookAgain("a stable empty look after the walk")
	emit("stable-empty-after-walk")
}
