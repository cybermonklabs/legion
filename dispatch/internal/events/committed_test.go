package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func committedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(CommittedMetric)), "\n") {
		label, rest, found := strings.Cut(line, CommittedMetric+`{type="`)
		if !found || label != "" {
			continue
		}
		eventType, value, found := strings.Cut(rest, `"} `)
		if !found {
			t.Fatalf("the line %q", line)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the line %q: %v", line, err)
		}
		counts[eventType] = count
	}
	return counts
}

func everyType(counted map[string]int64) map[string]int64 {
	counts := map[string]int64{metrics.Other: 0}
	for _, eventType := range contracts.DispatchEventTypes {
		counts[eventType] = 0
	}
	maps.Copy(counts, counted)
	return counts
}

// Each type Dispatch writes, and other, reads 0 before the broker is handed an event, so the first
// event of a type is a rise of a series that a monitoring already holds.
// A type Dispatch writes is counted under its own label when the broker is handed an event of it,
// and a type Dispatch does not write under other, so no type can add a series of its own that no
// release names. Whether each writer hands its committed events to the broker is the writers' own
// tests' (api's TestCommittedEventCountsMatchTheEventsTable, delivery's
// TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate).
func TestACommittedEventCountsUnderItsTypeOrOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, eventType, label string
	}{
		{"a type Dispatch writes", "comment.created", "comment.created"},
		{"a type Dispatch does not write", "issue.renamed_by_a_later_release", metrics.Other},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			broker := NewBroker()
			t.Cleanup(broker.Count(registry, nil))
			if counts := committedCounts(t, registry); !maps.Equal(counts, everyType(nil)) {
				t.Fatalf("before any commit the counts are %v, want 0 under each type and %s", counts, metrics.Other)
			}
			broker.Committed(model.Event{ID: 1, Type: row.eventType})
			if counts := committedCounts(t, registry); !maps.Equal(counts, everyType(map[string]int64{row.label: 1})) {
				t.Fatalf("one committed %s counted %v, want 1 under %q alone", row.eventType, counts, row.label)
			}
		})
	}
}

// The events that the process looks up feeds of are the ones that the database's trigger runs for:
// every type Dispatch writes is held against the trigger's own condition, with each kind of change.
func TestTheEventsThatCanCauseAFeedAreTheTriggersOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `
		select pg_get_triggerdef(oid) from pg_trigger where tgname = 'events_controller_feed'`).Scan(&definition); err != nil {
		t.Fatalf("read the feed's trigger: %v", err)
	}
	_, condition, found := strings.Cut(definition, " WHEN ")
	condition, _, ended := strings.Cut(condition, " EXECUTE FUNCTION ")
	if !found || !ended {
		t.Fatalf("the feed's trigger has no condition to read: %s", definition)
	}
	causes := map[bool]int{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, changed := range [][]string{
			nil, {"title"}, {"priority"}, {"advances"}, {"resolved_priority"}, {"resolved_priority", "priority_from"},
			{"parent", "resolved_priority", "priority_from"}, {"title", "priority_from"},
		} {
			event := model.Event{ID: 1, Type: eventType}
			if eventType == model.IssueUpdated.Type() {
				event.Payload = model.IssueEventPayload{Changed: changed}
			}
			payload, err := json.Marshal(map[string]any{"changed": changed})
			if err != nil {
				t.Fatal(err)
			}
			var want bool
			if err := database.Pool.QueryRow(t.Context(), `
				select coalesce(`+condition+`, false) from (select $1::text as type, $2::jsonb as payload) new`, eventType, payload).Scan(&want); err != nil {
				t.Fatalf("ask the trigger's condition of %s with the changes %q: %v", eventType, changed, err)
			}
			if got := mayCauseFeed(event); got != want {
				t.Errorf("%s with the changes %q can cause a feed = %t, and the trigger's condition says %t", eventType, changed, got, want)
			}
			causes[want]++
		}
	}
	if causes[true] == 0 || causes[false] == 0 {
		t.Fatalf("the trigger's condition answered true %d times and false %d times, so the comparison shows nothing", causes[true], causes[false])
	}
}

// A feed is counted once by the process that committed its cause, however often the lookup fails
// first. A feed stored for a write that this process did not commit is not counted, and neither is
// one that names an event no lookup is due for.
func TestTheFeedsOfACommittedWriteAreCountedOnceThoughTheirLookupFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker, registry := NewBroker(), metrics.New()
	t.Cleanup(broker.Count(registry, database.Pool))
	edit, priority, closed := issueUpdated("PP-1"), issueUpdated("PP-1"), issueUpdated("PP-2")
	edit.Payload = model.IssueEventPayload{Changed: []string{"title"}}
	priority.Payload = model.IssueEventPayload{Changed: []string{"priority"}}
	closed.Type = model.IssueClosed.Type()
	edit, priority, closed = appendEvent(t, database, broker, edit), appendEvent(t, database, broker, priority), appendEvent(t, database, broker, closed)
	for seq, cause := range []int64{edit.ID, priority.ID, closed.ID, closed.ID, closed.ID + 1_000} {
		storeFeed(t, database, seq+1, cause)
	}

	rename(t, database, "events", "events_away")
	tried := database.Pool.Stat().AcquireCount()
	broker.Committed(edit, priority)
	testwait.Until(t, "the lookup to fail and be tried again", func() (int64, bool) {
		tries := database.Pool.Stat().AcquireCount() - tried
		return tries, tries >= 2
	})
	rename(t, database, "events_away", "events")
	awaitCounts(t, registry, map[string]int64{"issue.updated": 2, model.ControllerFeedEventType: 1})

	broker.Committed(closed)
	awaitCounts(t, registry, map[string]int64{"issue.updated": 2, "issue.closed": 1, model.ControllerFeedEventType: 3})
}

func storeFeed(t *testing.T, database *store.Store, seq int, cause int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into events (project_key, seq, type, actor, payload, notify)
		values ('PP', $1, 'controller.feed', '{"kind":"system","id":"controller-feed"}', jsonb_build_object('write', jsonb_build_object('event_id', $2::bigint)), false)`,
		seq, cause); err != nil {
		t.Fatalf("store a feed of event %d: %v", cause, err)
	}
}

func storeCloseWithFeed(t *testing.T, database *store.Store, broker *Broker, key string, seq int) model.Event {
	t.Helper()
	closed := issueUpdated(key)
	closed.Type = model.IssueClosed.Type()
	closed = appendEvent(t, database, broker, closed)
	storeFeed(t, database, seq, closed.ID)
	return closed
}

func holdEvents(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	for _, statement := range []string{`set local idle_in_transaction_session_timeout = 0`, `lock table events in access exclusive mode`} {
		if _, err := holder.Exec(t.Context(), statement); err != nil {
			t.Fatalf("hold the events table: %s: %v", statement, err)
		}
	}
	return holder
}

// A lookup held in its read holds up no writer, and the feed of a write committed meanwhile is
// counted too. The fake clock stands still, so the read's own limit does not end it.
func TestTheFeedOfAWriteCommittedDuringALookupIsCounted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker, registry := NewBroker(), metrics.New()
	t.Cleanup(broker.Count(registry, database.Pool))
	broker.committed.Load().clock = clocktest.New(time.Now())
	earlier := storeCloseWithFeed(t, database, broker, "PP-1", 1)
	later := storeCloseWithFeed(t, database, broker, "PP-2", 2)
	holder := holdEvents(t, database)

	testwait.Returns(t, "the earlier write's caller, with its lookup held", func() { broker.Committed(earlier) })
	storetest.WaitForStatementBehind(t, database, holder, feedsOfCauses)
	broker.Committed(later)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let the lookup go: %v", err)
	}
	awaitCounts(t, registry, map[string]int64{"issue.closed": 2, model.ControllerFeedEventType: 2})
}

// The lookup leaves the last free connection of its pool to the requests. It warns once of a long
// wait for a second one, and counts the feed when it gets it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestTheLookupOfFeedsLeavesItsPoolsLastFreeConnection(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	database := storetest.Open(t)
	seedEventOwners(t, database)
	small := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
	})
	broker, registry, fake := NewBroker(), metrics.New(), clocktest.New(time.Now())
	t.Cleanup(broker.Count(registry, small.Pool))
	broker.committed.Load().clock = fake
	closed := storeCloseWithFeed(t, database, broker, "PP-1", 1)
	conn, err := small.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take one of the pool's two connections: %v", err)
	}
	defer conn.Release()
	const warning = "waits for a spare database connection"

	before, began := small.Pool.Stat().AcquireCount(), fake.Now()
	nextLook := func() time.Time {
		return testwait.Until(t, "the lookup to wait for a second free connection", func() ([]time.Time, bool) {
			if took := small.Pool.Stat().AcquireCount() - before; took != 0 {
				t.Fatalf("the lookup took the pool's last free connection %d times, want none", took)
			}
			looks := fake.Armed()
			return looks, len(looks) == 1
		})[0]
	}
	broker.Committed(closed)
	for fake.Now().Sub(began) < 4*feedLookupStarvedAfter {
		look := nextLook()
		if waited := fake.Now().Sub(began); waited < feedLookupStarvedAfter && logs.Lines(warning) != "" {
			t.Fatalf("the lookup warned after %v, want no line before %v:\n%s", waited, feedLookupStarvedAfter, logs.Lines(warning))
		}
		fake.Set(look)
	}
	look := nextLook()
	conn.Release()
	testwait.Until(t, "the pool to hold a spare connection", func() (string, bool) {
		stat := small.Pool.Stat()
		return fmt.Sprintf("%d of %d connections taken", stat.AcquiredConns(), stat.MaxConns()), leavesAConnection(small.Pool)
	})
	fake.Set(look)
	awaitCounts(t, registry, map[string]int64{"issue.closed": 1, model.ControllerFeedEventType: 1})
	if lines := logs.Lines(warning); strings.Count(lines, warning) != 1 {
		t.Errorf("one wait of %v for a spare connection logged:\n%s\nwant one warning", 4*feedLookupStarvedAfter, lines)
	}
}

func TestTheLookupOfFeedsWaitsFiftyMillisecondsDoubledUpToFiveSeconds(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	var wait time.Duration
	for i, want := range []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms, 800 * ms, 1600 * ms, 3200 * ms, 5000 * ms, 5000 * ms} {
		if wait = feedLookupRetry.Next(wait); wait != want {
			t.Fatalf("wait %d of the lookup is %v, want %v", i+1, wait, want)
		}
	}
}

// Stopping the count ends its lookup at once wherever the lookup waits. The fake clock stands still,
// so nothing but the stop ends the wait.
func TestStoppingTheCountEndsItsLookup(t *testing.T) {
	t.Parallel()
	retry := func(t *testing.T, _ *store.Store, fake *clocktest.Fake) {
		fake.AwaitArmedAt(t, "the lookup's next try", fake.Now().Add(feedLookupRetry.Base))
	}
	for _, row := range []struct {
		name    string
		arrange func(t *testing.T, database *store.Store) (pool *store.Pool, reached func(*testing.T, *store.Store, *clocktest.Fake))
	}{
		{"in its read", func(t *testing.T, database *store.Store) (*store.Pool, func(*testing.T, *store.Store, *clocktest.Fake)) {
			holder := holdEvents(t, database)
			return database.Pool, func(t *testing.T, database *store.Store, _ *clocktest.Fake) {
				storetest.WaitForStatementBehind(t, database, holder, feedsOfCauses)
			}
		}},
		{"after a failed read", func(t *testing.T, database *store.Store) (*store.Pool, func(*testing.T, *store.Store, *clocktest.Fake)) {
			rename(t, database, "events", "events_away")
			return database.Pool, retry
		}},
		{"with one connection in its pool", func(t *testing.T, database *store.Store) (*store.Pool, func(*testing.T, *store.Store, *clocktest.Fake)) {
			return storetest.SingleConnection(t, database).Pool, retry
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker, fake := NewBroker(), clocktest.New(time.Now())
			pool, reached := row.arrange(t, database)
			stop := broker.Count(metrics.New(), pool)
			count := broker.committed.Load()
			count.clock = fake
			broker.Committed(model.Event{ID: 1, Type: model.IssueClosed.Type()})
			reached(t, database, fake)
			testwait.Returns(t, "the stop of the count", stop)
			broker.Committed(model.Event{ID: 2, Type: model.IssueClosed.Type()})
			if running := count.running.Running(); running != 0 {
				t.Errorf("%d lookups run after the count stopped, want none", running)
			}
		})
	}
}

func rename(t *testing.T, database *store.Store, from, to string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

func awaitCounts(t *testing.T, registry *metrics.Registry, want map[string]int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the committed events to count %v", want), func() (map[string]int64, bool) {
		counts := committedCounts(t, registry)
		return counts, maps.Equal(counts, everyType(want))
	})
}

// The process that commits an event counts it and stamps its commit time, and a writer cannot hand
// over an event that a function of the database stored. A new function here needs both for its events:
// a count, as append_controller_feed's have one (committedCount), with a comparison of the stored and
// the counted ones, as TestCommittedEventCountsMatchTheEventsTable makes; and a delivery timed by the
// id of the event that caused it, as the outbox times a controller feed (LiveDelivery.Delivered).
func TestEveryDatabaseFunctionThatStoresEventsHasACountAndACommitTime(t *testing.T) {
	t.Parallel()
	accounted := []string{"append_controller_feed(text,bigint,text,jsonb,jsonb,text)"}
	storing := func(t *testing.T, db store.Queryer) []string {
		t.Helper()
		rows, err := db.Query(t.Context(), `
			select p.oid::regprocedure::text from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
				and pg_get_functiondef(p.oid) ~* '\m(insert|merge)\s+into\s+(only\s+)?("?public"?\s*\.\s*)?"?events"?(\s|\()'
			order by 1`)
		if err != nil {
			t.Fatalf("read the functions that store events: %v", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the functions that store events: %v", err)
		}
		return names
	}
	database := storetest.Open(t)
	if got := storing(t, database.Pool); !slices.Equal(got, accounted) {
		t.Fatalf("the functions %q store events, and the process counts and times the events of %q", got, accounted)
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `create function public.a_new_writer() returns void language sql
		begin atomic insert into events (seq, type, actor, payload, notify) values (0, 'test', '{}', '{}', false); end`); err != nil {
		t.Fatalf("plant a function that stores an event: %v", err)
	}
	if got := storing(t, tx); !slices.Contains(got, "a_new_writer()") {
		t.Errorf("control: the functions that store events are %q, without the planted one", got)
	}
}
