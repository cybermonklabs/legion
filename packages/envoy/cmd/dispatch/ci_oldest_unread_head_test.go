package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type oldestUnreadPair struct {
	database  *store.Store
	processes [2]*dispatchProcess
}

func startOldestUnreadPair(t *testing.T) *oldestUnreadPair {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := &oldestUnreadPair{database: storetest.Open(t)}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	for i := range pair.processes {
		pair.processes[i] = startDispatchProcessWith(t, pair.database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: natsURL, SigningKey: "oldest-unread-head-key", Env: map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": time.Second.String()},
		})
	}
	for _, process := range pair.processes {
		process.waitHealthy(t)
	}
	return pair
}

func sampledBy(process *dispatchProcess) (map[string]int64, error) {
	body, err := process.tryCall(http.MethodGet, "/metrics", "", http.StatusOK)
	if err != nil {
		return nil, err
	}
	series := map[string]int64{}
	for line := range strings.Lines(string(body)) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		switch name {
		case store.DBXidNextMetric, store.DBXidAgeMetric, store.DBWALBytesMetric, store.DBSampledAtMetric,
			store.CIOldestUnreadHeadMetric:
			number, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("the sample %q holds no whole number: %w", line, err)
			}
			series[name] = number
		}
	}
	return series, nil
}

func (p *oldestUnreadPair) bothServe(t *testing.T, what string, holds func(series map[string]int64) bool) {
	t.Helper()
	everyOutput := outputs{{label: "A", process: p.processes[0]}, {label: "B", process: p.processes[1]}}
	var scrapes [2]map[string]int64
	testwait.Until(t, what, func() (withOutput[string], bool) {
		for i, process := range p.processes {
			series, err := sampledBy(process)
			if err != nil {
				return readWith(err.Error(), everyOutput), false
			}
			scrapes[i] = series
		}
		return readWith(fmt.Sprintf("A serves %v, B serves %v", scrapes[0], scrapes[1]), everyOutput),
			holds(scrapes[0]) && holds(scrapes[1])
	})
}

func TestOldestUnreadHeadAgeIsServedByEveryProcess(t *testing.T) {
	t.Parallel()
	pair := startOldestUnreadPair(t)
	pair.bothServe(t, "both processes to serve their database read and no age while event-fed CI does not serve", func(series map[string]int64) bool {
		_, sampled := series[store.DBSampledAtMetric]
		_, aged := series[store.CIOldestUnreadHeadMetric]
		return sampled && !aged
	})
	if _, err := pair.database.Pool.Exec(t.Context(), `
		insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', 1, 0, 'lane-control:1:event-fed', '{}', true, now())`); err != nil {
		t.Fatalf("switch to event-fed CI: %v", err)
	}
	testwait.Eventually(t, "a receipt of the stream that the CI intake reads", func() bool {
		tag, err := pair.database.Pool.Exec(t.Context(), `
			insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
			select 'acme/widgets', 1, $1, 'check_run', 1, '', 0, 'waits', stream_epoch, last_applied_seq + 1, $2, now() - interval '3 hours'
			from ci_event_positions where durable = $3 and worker = 0`,
			strings.Repeat("a", 40), cievidence.CopiesStream, envoybustest.DispatchCICopiesPosition)
		if err != nil {
			t.Fatalf("store a receipt that waits: %v", err)
		}
		return tag.RowsAffected() == 1
	})
	pair.bothServe(t, "both processes to serve the receipt's age", func(series map[string]int64) bool {
		age, aged := series[store.CIOldestUnreadHeadMetric]
		return aged && age >= 180*60 && age < 210*60
	})
}
