//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func CommittedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	prefix := events.CommittedMetric + `{type="`
	for line := range strings.SplitSeq(Scrape(t, registry), "\n") {
		rest, found := strings.CutPrefix(line, prefix)
		if !found {
			continue
		}
		eventType, value, found := strings.Cut(rest, `"} `)
		if !found {
			t.Fatalf("the sample %q", line)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		counts[eventType] = count
	}
	return counts
}

func EventTypeRows(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select type, count(*) from events group by type`)
	if err != nil {
		t.Fatalf("count the events by type: %v", err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var eventType string
		var count int64
		if err := rows.Scan(&eventType, &count); err != nil {
			t.Fatalf("read an event type's count: %v", err)
		}
		counts[eventType] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the events by type: %v", err)
	}
	return counts
}

func GainedSince(before, after map[string]int64) map[string]int64 {
	gained := map[string]int64{}
	for eventType, count := range after {
		if rise := count - before[eventType]; rise != 0 {
			gained[eventType] = rise
		}
	}
	return gained
}

func RefuseEventsAtCommit(t *testing.T, database *store.Store, holding string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), fmt.Sprintf(`
		create function refuse_marked_event() returns trigger language plpgsql as $$
		begin
			if new.payload::text ilike '%%%s%%' then
				raise exception 'the test refuses this event at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_marked_event after insert on events
			deferrable initially deferred for each row execute function refuse_marked_event();
	`, holding)); err != nil {
		t.Fatalf("install the commit's refusal: %v", err)
	}
}
