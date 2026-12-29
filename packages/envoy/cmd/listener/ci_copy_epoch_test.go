package main

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCICopyEpochFollowsStreamRecreation(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	_, uri := testnats.Start(t)
	broker := testnats.Connect(t, uri)
	t.Cleanup(broker.Close)
	listener := testnats.Connect(t, uri)
	t.Cleanup(listener.Close)
	js, err := broker.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	create := func() int64 {
		t.Helper()
		info, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}})
		if err != nil {
			t.Fatal(err)
		}
		return info.Created.UnixMicro()
	}
	first := create()
	identity := &ciCopyEpoch{logger: logging.New("test")}
	if err := identity.bind(testnats.Context(t), listener); err != nil {
		t.Fatal(err)
	}
	if got := identity.Load(); got != first || first <= 0 {
		t.Fatalf("startup epoch = %d; broker Created specifies %d", got, first)
	}
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the copy-stream deletion to clear the epoch", func() bool { return identity.Load() == 0 })
	second := create()
	if second <= 0 || second == first {
		t.Fatalf("recreated broker epoch %d did not differ from %d", second, first)
	}
	testwait.Eventually(t, "the copy-stream creation to install its new epoch", func() bool { return identity.Load() == second })
}

// A server that still holds a deleted ENVOY_CI_COPIES and counts itself its leader can answer a
// read with the replaced stream's epoch. An epoch is a creation time, so an answer is stale when
// its request was sent after a newer epoch's stream was created; the listener then logs a WARN line
// and counts it, whether the newer epoch was answered first or later.
func TestAReadOfAReplacedStreamsEpochIsReported(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	replaced := old.Add(10 * time.Second) // The newer stream's creation time.
	e1, e2 := old.UnixMicro(), replaced.UnixMicro()
	type answer struct {
		epoch int64
		sent  time.Time
	}
	for _, tc := range []struct {
		name    string
		answers []answer
		stale   int
	}{
		{name: "each answer names the stream that existed", answers: []answer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}}},
		{name: "the old epoch after the newer one, asked after the newer stream was created",
			answers: []answer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}, {e1, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch before the newer one, asked after the newer stream was created",
			answers: []answer{{e1, replaced.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch to a request sent before the newer stream was created",
			answers: []answer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(-time.Second)}}},
		{name: "the old epoch within the clock skew allowance",
			answers: []answer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(staleAnswerSkew / 2)}}},
		{name: "no stream", answers: []answer{{e2, replaced.Add(time.Second)}, {0, replaced.Add(2 * time.Second)}, {e1, old.Add(time.Second)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stale := metrics.New().NewCounter(ciCopyStaleEpochMetric, "test")
			identity := &ciCopyEpoch{logger: logging.New("test"), stale: stale}
			for _, a := range tc.answers {
				identity.reportStale(a.epoch, a.sent)
			}
			var counted int64
			for _, sample := range stale.Samples() {
				counted += sample.Value
			}
			if counted != int64(tc.stale) {
				t.Fatalf("the answers %v counted %d stale answers; want %d", tc.answers, counted, tc.stale)
			}
		})
	}
}
