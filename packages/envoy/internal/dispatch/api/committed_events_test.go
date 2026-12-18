package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// committedCounts is every type registry's events.CommittedMetric counted, with its count.
func committedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	prefix := events.CommittedMetric + `{type="`
	for line := range strings.SplitSeq(scrape(t, registry), "\n") {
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

// eventTypeRows is the number of rows of each type in database's events table.
func eventTypeRows(t *testing.T, database *store.Store) map[string]int64 {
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

// gainedSince is each type whose rows rose from before to after, with the rise.
func gainedSince(before, after map[string]int64) map[string]int64 {
	gained := map[string]int64{}
	for eventType, count := range after {
		if rise := count - before[eventType]; rise != 0 {
			gained[eventType] = rise
		}
	}
	return gained
}

// requireWrite makes one write as alice and fails the test unless it answers want.
func requireWrite(t *testing.T, handler http.Handler, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, target, body, "alice")
	if response.Code != want {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), want)
	}
	return response
}

// Every event an API write commits is counted once under its type: after writes that commit events
// of at least ten types, each type's count equals the rows it gained in the events table. A write
// whose commit fails after it appended its event (a deferred trigger refuses the comment at commit)
// adds neither a row nor a count, and a second server on the same database, whose relay carries
// every one of those events to its subscribers, counts none of them.
func TestCommittedEventCountsMatchTheEventsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	registry := metrics.New()
	deps.Events.Count(registry)
	_, _, relayDeps := newTestServer(t, testServerOptions{store: database})
	relayRegistry := metrics.New()
	relayDeps.Events.Count(relayRegistry)
	relay := newEventStreamRelay(directServer(relayDeps), t.Context())
	subscription, err := relay.subscribe(t.Context(), liveEventsBuffer)
	if err != nil {
		t.Fatalf("subscribe to the second server's relay: %v", err)
	}
	defer subscription.cancel()
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_marked_comment() returns trigger language plpgsql as $$
		begin
			if new.payload::text ilike '%refused at its commit%' then
				raise exception 'the test refuses this event at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_marked_comment after insert on events
			deferrable initially deferred for each row execute function refuse_marked_comment();
	`); err != nil {
		t.Fatalf("install the commit's refusal: %v", err)
	}
	before := eventTypeRows(t, database)

	key := createPlainIssue(t, handler, "COUNT")
	comment := createdID(t, requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "First."}, http.StatusCreated))
	requireWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "First, edited."}, http.StatusOK)
	requireWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": "Renamed"}, http.StatusOK)
	requireWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": "count-the-events", "title": "Count the events", "description": "Counted."}, http.StatusCreated)
	ask := createdID(t, requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Count them?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated))
	requireWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	requireWrite(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, http.StatusOK)
	requireWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, http.StatusOK)
	requireWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
	if refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Refused at its commit."}, "alice"); refused.Code < 500 {
		t.Fatalf("the comment refused at its commit answered %d %s, want a server error", refused.Code, refused.Body.String())
	}

	var gained map[string]int64
	testwait.Until(t, "each type's count to equal the rows it gained", func() (string, bool) {
		gained = gainedSince(before, eventTypeRows(t, database))
		counted := committedCounts(t, registry)
		return fmt.Sprintf("rows gained %v, counted %v", gained, counted), maps.Equal(gained, counted)
	})
	if len(gained) < 10 {
		t.Fatalf("the writes committed events of %d types (%v), want at least 10", len(gained), slices.Sorted(maps.Keys(gained)))
	}
	if gained["comment.created"] != 1 {
		t.Fatalf("the events table gained %d comment.created rows, want the one committed comment's: the refused one rolled back", gained["comment.created"])
	}

	var last int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&last); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	testwait.Until(t, "the second server's relay to carry the last event", func() (int64, bool) {
		subscription.wake()
		for {
			select {
			case relayed, open := <-subscription.events:
				if !open {
					t.Fatal("the second server's relay ended its subscription")
				}
				if relayed.Event.ID >= last {
					return relayed.Event.ID, true
				}
			default:
				return 0, false
			}
		}
	})
	if counted := committedCounts(t, relayRegistry); len(counted) != 0 {
		t.Fatalf("the second server counted %v for the events it relayed, want nothing: each event is counted by the process that committed it", counted)
	}
}

// A subscription's removal request is counted once its commit returned, whether the listener then
// removes the subscription, which commits subscription.removed too, or fails, which leaves the
// request counted and the removal not.
func TestARemoveRequestCountsItsEvent(t *testing.T) {
	t.Parallel()
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("the listener failing %v", failing), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
			envoyURL, listener := newFakeListener(t, map[string][]string{
				"planner": {"notifications.dispatch.issue." + key + ".>"},
			}, nil)
			listener.failUnsubscribe = failing
			broker := events.NewBroker()
			registry := metrics.New()
			broker.Count(registry)
			handler := subscribersHandlerOn(t, database, envoyURL, broker)

			want, removed := http.StatusNoContent, int64(1)
			if failing {
				want, removed = http.StatusBadGateway, 0
			}
			requireWrite(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, want)
			counts := committedCounts(t, registry)
			if counts["subscription.remove_requested"] != 1 || counts["subscription.removed"] != removed {
				t.Fatalf("counted %v, want subscription.remove_requested 1 and subscription.removed %d", counts, removed)
			}
		})
	}
}

// A create on each issue route counts its issue.created once, though the route publishes it after
// the ledger that committed it, and a create refused before its commit counts nothing.
func TestIssueCreateCountsOnceOnCommit(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{})
	requireWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ONCE", "name": "Once"}, http.StatusCreated)
	registry := metrics.New()
	deps.Events.Count(registry)
	requireWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "ONCE", "title": "Created on v1"}, http.StatusCreated)
	requireWrite(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{"project": "ONCE", "title": "Created on v2", "force": true}, http.StatusCreated)
	if refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "NOWHERE", "title": "No project"}, "alice"); refused.Code == http.StatusCreated {
		t.Fatalf("a create in a project that does not exist answered %d", refused.Code)
	}
	if counts := committedCounts(t, registry); counts["issue.created"] != 2 {
		t.Fatalf("counted %v, want issue.created 2", counts)
	}
}

// gatedOutboxPublisher answers each send recordingOutboxPublisher takes only once its gate is open,
// so the outbox, which stamps a plain answer as it takes it, stamps it after the gate opened.
type gatedOutboxPublisher struct {
	recordingOutboxPublisher
	gate atomic.Pointer[chan struct{}]
}

func (p *gatedOutboxPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *gatedOutboxPublisher) gated(answer <-chan error) <-chan error {
	gate := p.gate.Load()
	if gate == nil {
		return answer
	}
	out := make(chan error, 1)
	go func() {
		<-*gate
		out <- <-answer
	}()
	return out
}

func (p *gatedOutboxPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.gated(p.recordingOutboxPublisher.PublishAsync(item))
}

func (p *gatedOutboxPublisher) Request(subject string, item contracts.Envelope, options bus.RequestOptions) <-chan error {
	return p.gated(p.recordingOutboxPublisher.Request(subject, item, options))
}

func (p *gatedOutboxPublisher) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	return p.gated(p.recordingOutboxPublisher.PublishStoredAsync(subject, item, msgID))
}

// sendTotals is the count and sum of every destination's series of outbox.SendTimeMetric.
func sendTotals(t *testing.T, registry *metrics.Registry) (count, sum float64) {
	t.Helper()
	for line := range strings.SplitSeq(scrape(t, registry), "\n") {
		name, value, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(name, outbox.SendTimeMetric+"_count{"):
			count += parsed
		case strings.HasPrefix(name, outbox.SendTimeMetric+"_sum{"):
			sum += parsed
		}
	}
	return count, sum
}

// awaitEveryEventPublished waits until the outbox has recorded every event in database published.
func awaitEveryEventPublished(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the outbox to publish every event", func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where published_at is null`).Scan(&unpublished); err != nil {
			t.Fatalf("count the unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
	})
}

// A write's sends are timed from the moment its commit returned, though its events are published
// to the broker later: each write below is held between its commit and its publish (the docs
// service's afterCommit hook), the test's clock moves 3 s there, and the outbox sends and records
// the write's events during the hold. Every send of those events is observed at 3 s, not at 0 (the
// publish's time) and not in the top bucket (no commit time at all): an issue create, which the
// route publishes after Ledger.Commit returns; an ask's answer, which closes the ask through
// askReadBack.commit; and a project document's create, a ledger whose own events it publishes.
func TestOutboxSendTimeRunsFromTheCommit(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	fake := clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
	registry := metrics.New()
	deps.Events.TimeDelivery(events.NewLiveDelivery(registry, fake))
	publisher := &gatedOutboxPublisher{}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		outbox.New(outbox.Deps{
			Store: database, Publisher: publisher, Broker: deps.Events, Listen: database.Pool.Listener,
			RoleClaims: claimedRole{}, Sessions: claimedRole{}, SendTimes: outbox.NewSendTimes(registry),
		}).Run(ctx)
	})
	defer func() {
		cancel()
		running.Wait()
	}()
	documents := deps.Docs.(*docs.Service)
	key := createPlainIssue(t, handler, "SEND")
	ask := createdID(t, requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Ship it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated))

	for _, row := range []struct {
		name           string
		method, target string
		body           any
		want           int
	}{
		{"an issue create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "SEND", "title": "Held at its commit"}, http.StatusCreated},
		{"an ask's answer", http.MethodPost, "/api/v1/asks/" + ask + "/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK},
		{"a project document's create", http.MethodPost, "/api/v1/projects/SEND/artifacts", map[string]string{"name": "notes", "content": "# Notes\n"}, http.StatusCreated},
	} {
		awaitEveryEventPublished(t, database)
		beforeCount, beforeSum := sendTotals(t, registry)
		gate := make(chan struct{})
		publisher.gate.Store(&gate)
		reached, release := make(chan struct{}), make(chan struct{})
		var armed atomic.Bool
		armed.Store(true)
		documents.AfterCommitForTest(func() {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			fake.Advance(3 * time.Second)
			close(gate)
			close(reached)
			<-release
		})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- dispatchRequest(t, handler, row.method, row.target, row.body, "alice") }()
		testwait.Receive(t, row.name+" to reach the hold after its commit", reached)
		awaitEveryEventPublished(t, database)
		close(release)
		if response := testwait.Receive(t, row.name+" to answer", answered); response.Code != row.want {
			t.Fatalf("%s: status=%d body=%s, want %d", row.name, response.Code, response.Body.String(), row.want)
		}
		documents.AfterCommitForTest(nil)
		publisher.gate.Store(nil)
		count, sum := sendTotals(t, registry)
		if sends := count - beforeCount; sends < 1 || sum-beforeSum != 3*sends {
			t.Fatalf("%s: %v sends observed summing %v s, want at least one, each at 3 s", row.name, sends, sum-beforeSum)
		}
	}
}
