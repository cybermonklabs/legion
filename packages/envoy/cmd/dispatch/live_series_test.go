package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Of two server processes, one commits an event and the other writes its frame to a live socket:
// that frame is timed from the commit, and so is the publish by whichever process runs the outbox.
// Both serve the waits for their pools' connections.
func TestTheServersServeLiveDeliveryTimesAndPoolWaits(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	writer := startDispatchProcessWith(t, databaseURLOf(t, database), options)
	reader := startDispatchProcessWith(t, databaseURLOf(t, database), options)
	writer.waitHealthy(t)
	reader.waitHealthy(t)
	reader.openLiveEvents(t)
	writer.createIssue(t)

	scrape := func(process *dispatchProcess) string {
		return string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
	}
	delivered := func(body string, path events.DeliveryPath, le string) float64 {
		return metricSample(t, body, events.LiveDeliveryMetric+`_bucket{path="`+string(path)+`",le="`+le+`"}`)
	}
	var written, read string
	testwait.Until(t, "the created issue's events to be timed on the socket and on the bus", func() (string, bool) {
		written, read = scrape(writer), scrape(reader)
		bus := delivered(written, events.DeliveredBus, "60") + delivered(read, events.DeliveredBus, "60")
		return read, delivered(read, events.DeliveredSocket, "60") > 0 && bus > 0
	})
	for name, body := range map[string]string{"writer": written, "reader": read} {
		if count := metricSample(t, body, store.PoolAcquireMetric+`_count{pool="requests"}`); count == 0 {
			t.Errorf("the %s observed no wait for a connection of its shared pool", name)
		}
	}
}
