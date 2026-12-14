package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (f *eventsFixture) writeTourProducerCases(t *testing.T, tour *routeTour) {
	t.Helper()
	for _, step := range tourSteps() {
		if step.Method == http.MethodGet || step.Status < 200 || step.Status >= 300 ||
			step.Pattern == "/artifacts/{id}/rebuilds" || !eventProducerTourPattern(step.Pattern) {
			continue
		}
		route := tour.stepRoute(t, step)
		request := step.Setup(t, tour)
		settleEventsFixture(t, tour.database, tour.served)
		f.observeWriter(t, step.name(), nil, func() {
			response := tour.send(t, route, request, "")
			if response.Code != step.Status {
				t.Fatalf("real event writer %s: status=%d body=%.1000s, want %d", step.name(), response.Code, response.Body.String(), step.Status)
			}
			settleEventsFixture(t, tour.database, tour.served)
		})
	}
}

func eventProducerTourPattern(pattern string) bool {
	for _, prefix := range []string{"/projects", "/issues", "/artifacts", "/asks", "/comments", "/messages", "/results", "/agents", "/priorities", "/me/marks"} {
		if pattern == prefix || strings.HasPrefix(pattern, prefix+"/") {
			return true
		}
	}
	return false
}

func (f *eventsFixture) requireEveryActiveWriter(t *testing.T) {
	t.Helper()
	written := map[string][]string{}
	for _, proof := range f.writerProofs {
		if !slices.Contains(written[proof.eventType], proof.source) {
			written[proof.eventType] = append(written[proof.eventType], proof.source)
		}
	}
	for eventType, source := range eventTypeWriters {
		if len(written[eventType]) == 0 {
			t.Errorf("no actual production writer exercised %s (%s); captured or setup events do not count", eventType, source)
			continue
		}
		t.Logf("events active writer: type=%s source=%s observed_producers=%q", eventType, source, written[eventType])
	}
}

func TestEveryActiveEventWriterProducesRestorableReadableEvents(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	fixture := writeEventsFixture(t, tour.handler, tour.database, tour.served)
	settleEventsFixture(t, tour.database, tour.served)
	oldCut := databaseCut(t, tour.database)
	awaitDatabasePast(t, tour.database, oldCut.Time())
	oldThrough := eventsScalar[int64](t, tour.database, "the old event cursor before real producers", `select max(id) from events`)
	old := oldEvents{through: oldThrough, cut: oldCut, windows: eventReplayWindows(t, tour.database, oldThrough)}
	oldReads := readOldEvents(t, tour.handler, tour.served, tour.database, fixture.world, old)

	fixture.writeTourProducerCases(t, tour)
	fixture.writeServiceProducerCases(t, tour)
	settleEventsFixture(t, tour.database, tour.served)
	fixture.requireEveryActiveWriter(t)
	requireSameReads(t, "after all real producer paths", oldReads, readOldEvents(t, tour.handler, tour.served, tour.database, fixture.world, old))
	currentCut := databaseCut(t, tour.database)
	awaitDatabasePast(t, tour.database, currentCut.Time())
	through := eventsScalar[int64](t, tour.database, "the cursor after every active writer", `select max(id) from events`)
	current := oldEvents{through: through, cut: currentCut, windows: eventReplayWindows(t, tour.database, through)}
	currentReads := readOldEvents(t, tour.handler, tour.served, tour.database, fixture.world, current)
	fixture.addProducerReadAnswers(t, tour.handler, current, currentReads)
	fixture.requireProducerReadIDs(t, currentReads)
	requireNewNamedEventReads(t, currentReads, oldThrough)

	restored := storetest.Restore(t, tour.database)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: restored})
	requireSameReads(t, "old events after every producer and full restore", oldReads, readOldEvents(t, handler, served, restored, fixture.world, old))
	after := readOldEvents(t, handler, served, restored, fixture.world, current)
	fixture.addProducerReadAnswers(t, handler, current, after)
	fixture.requireProducerReadIDs(t, after)
	requireSameReads(t, "all real producers after full restore", currentReads, after)
	requireNewNamedEventReads(t, after, oldThrough)
}
