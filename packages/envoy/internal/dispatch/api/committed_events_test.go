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
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func gainedSince(before, after map[string]int64) map[string]int64 {
	gained := map[string]int64{}
	for eventType, count := range after {
		if rise := count - before[eventType]; rise != 0 {
			gained[eventType] = rise
		}
	}
	return gained
}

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
