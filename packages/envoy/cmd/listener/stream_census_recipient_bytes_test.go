package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// envoy_stream_message_recipient_bytes_total sums, by family and kind, each counted message's
// stored size times its distinct eligible recipients of that kind: the bytes of the copies those
// recipients take, which the size and recipient histograms cannot give, since each holds one of
// the two factors alone. A message with no recipient of a kind adds nothing to that kind, and the
// census's other series read as they do without this one.
func TestTheCensusSumsEachMessagesStoredSizeTimesItsRecipients(t *testing.T) {
	t.Parallel()
	store, err := censusstate.New(testnats.Connect(t, testnats.URL(t)))
	if err != nil {
		t.Fatalf("build the census store: %v", err)
	}
	met := metrics.New()
	series := registerStreamCensusSeries(met, store)
	series.observe([]censusCount{
		{family: "team", size: 300, sessions: 4, roles: 1, serviceDurables: 2},
		{family: "team", size: 1000, sessions: 2, serviceDurables: 2},
		{family: "agent", size: 500, sessions: 1, roles: 3},
		{family: "dispatch", size: 700},
	})

	bytes := map[[2]string]int{
		{"team", censusKindSession}:        300*4 + 1000*2,
		{"team", censusKindRole}:           300,
		{"team", censusKindServiceDurable}: 300*2 + 1000*2,
		{"agent", censusKindSession}:       500,
		{"agent", censusKindRole}:          500 * 3,
	}
	for _, family := range bus.SubjectFamilies() {
		for _, kind := range []string{censusKindSession, censusKindRole, censusKindServiceDurable} {
			sample := fmt.Sprintf("%s{family=%q,kind=%q}", streamMessageRecipientBytesMetric, family, kind)
			if got := censusSample(t, met, streamMessageRecipientBytesMetric, sample); got != float64(bytes[[2]string{family, kind}]) {
				t.Errorf("%s = %v, want %d", sample, got, bytes[[2]string{family, kind}])
			}
		}
	}

	for _, want := range []struct {
		metric, sample string
		value          int
	}{
		{streamMessagesStoredMetric, streamMessagesStoredMetric + `{family="team"}`, 2},
		{streamMessagesStoredMetric, streamMessagesStoredMetric + `{family="dispatch"}`, 1},
		{streamMessageSizeMetric, streamMessageSizeMetric + `_sum{family="team"}`, 1300},
		{streamMessageSizeMetric, streamMessageSizeMetric + `_count{family="dispatch"}`, 1},
		{streamMessageRecipientsMetric, streamMessageRecipientsMetric + `_sum{family="team",kind="session"}`, 6},
		{streamMessageRecipientsMetric, streamMessageRecipientsMetric + `_count{family="dispatch",kind="role"}`, 1},
	} {
		if got := censusSample(t, met, want.metric, want.sample); got != float64(want.value) {
			t.Errorf("%s = %v, want %d", want.sample, got, want.value)
		}
	}
}
