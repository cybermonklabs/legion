//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// CommittedCounts is the number of events of each type that registry's process counted, without the
// types it counted none of, as the rows of the events table grouped by type name no such type.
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
		if count != 0 {
			counts[eventType] = count
		}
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

// EventTally compares, over a test's writes, the events that a process stored with the ones that
// it announced to its subscribers and counted. Announced holds the types of the announced ones so
// far, in order.
type EventTally struct {
	Announced []string

	database *store.Store
	registry *metrics.Registry
	stream   <-chan model.Event
	last     int64
}

// TallyEvents starts a tally of what broker's process stores from now on. The caller ends it.
func TallyEvents(t *testing.T, broker *events.Broker, database *store.Store) (tally *EventTally, end func()) {
	t.Helper()
	registry := metrics.New()
	stop := broker.Count(registry, database.Pool)
	stream, unsubscribe := broker.Subscribe()
	return &EventTally{database: database, registry: registry, stream: stream, last: LastEventID(t, database)}, func() {
		unsubscribe()
		stop()
	}
}

// AwaitCounted waits until the process counted as many events of each type as it stored, and answers
// the ids of the stored ones in order and their number by type. The process counts a controller feed
// in the background, after the write that caused it is stored.
func (e *EventTally) AwaitCounted(t *testing.T, when string) (ids []int64, stored map[string]int64) {
	t.Helper()
	testwait.Until(t, when+": each type's count to equal the stored events", func() (string, bool) {
		ids, stored = e.stored(t, when)
		counted := CommittedCounts(t, e.registry)
		return fmt.Sprintf("stored %v, counted %v", stored, counted), maps.Equal(stored, counted)
	})
	return ids, stored
}

func (e *EventTally) stored(t *testing.T, when string) (ids []int64, byType map[string]int64) {
	t.Helper()
	rows, err := e.database.Pool.Query(t.Context(), `select id, type from events where id > $1 order by id`, e.last)
	if err != nil {
		t.Fatalf("%s: read the stored events: %v", when, err)
	}
	var id int64
	var eventType string
	byType = map[string]int64{}
	if _, err := pgx.ForEachRow(rows, []any{&id, &eventType}, func() error {
		ids = append(ids, id)
		byType[eventType]++
		return nil
	}); err != nil {
		t.Fatalf("%s: read the stored events: %v", when, err)
	}
	return ids, byType
}

// Require holds that the process stored, announced and counted want, the number of events of each
// type, and answers the ids of the stored ones in order.
func (e *EventTally) Require(t *testing.T, when string, want map[string]int64) []int64 {
	t.Helper()
	ids, stored := e.AwaitCounted(t, when)
	e.Announced = append(e.Announced, heldTypes(t, e.stream)...)
	announced := map[string]int64{}
	for _, eventType := range e.Announced {
		announced[eventType]++
	}
	if !maps.Equal(stored, want) || !maps.Equal(announced, want) {
		t.Fatalf("%s: stored and counted %v, announced %v; want %v each", when, stored, announced, want)
	}
	return ids
}

func heldTypes(t *testing.T, stream <-chan model.Event) []string {
	t.Helper()
	var types []string
	for {
		select {
		case event, open := <-stream:
			if !open {
				t.Fatal("the broker ended the test's subscription")
			}
			types = append(types, event.Type)
		default:
			return types
		}
	}
}

func NamedEventIDs(t *testing.T, answer *httptest.ResponseRecorder) []int64 {
	t.Helper()
	recipients := DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, answer).Recipients
	if recipients == nil {
		t.Fatalf("the answer holds no write_recipients: %s", answer.Body)
	}
	return recipients.EventIDs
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
