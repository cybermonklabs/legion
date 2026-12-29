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

// epochAnswer is an answer to a read of the copy stream's epoch, and the time its request was sent.
type epochAnswer struct {
	epoch int64
	sent  time.Time
}

// staleAnswersCounted gives answers in order to a new ciCopyEpoch and returns how many of them its
// counter counted as stale.
func staleAnswersCounted(answers []epochAnswer) int64 {
	stale := metrics.New().NewCounter(ciCopyStaleEpochMetric, "test")
	identity := &ciCopyEpoch{logger: logging.New("test"), stale: stale}
	for _, a := range answers {
		identity.reportStale(a.epoch, a.sent)
	}
	var counted int64
	for _, sample := range stale.Samples() {
		counted += sample.Value
	}
	return counted
}

// A server that still holds a deleted ENVOY_CI_COPIES and counts itself its leader can answer a
// read with the replaced stream's epoch. An epoch is a creation time, so an answer is stale when
// its request was sent after a newer epoch's stream was created; the listener then logs a WARN line
// and counts it, whether the newer epoch was answered first or later. The skew rows ask the old
// epoch 100 ms and 300 ms after the newer stream's creation, in both orders, and so hold
// staleAnswerSkew (200 ms) between them: with no allowance the 100 ms answer is counted, and with
// an allowance of 300 ms or more the 300 ms answer is not.
func TestAReadOfAReplacedStreamsEpochIsReported(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	replaced := old.Add(10 * time.Second) // The newer stream's creation time.
	e1, e2 := old.UnixMicro(), replaced.UnixMicro()
	for _, tc := range []struct {
		name    string
		answers []epochAnswer
		stale   int64
	}{
		{name: "each answer names the stream that existed", answers: []epochAnswer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}}},
		{name: "the old epoch after the newer one, asked after the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}, {e1, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch before the newer one, asked after the newer stream was created",
			answers: []epochAnswer{{e1, replaced.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch to a request sent before the newer stream was created",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(-time.Second)}}},
		{name: "the old epoch after the newer one, asked 100 ms after the newer stream was created, within the skew allowance",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(100 * time.Millisecond)}}},
		{name: "the old epoch after the newer one, asked 300 ms after the newer stream was created, past the skew allowance",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(300 * time.Millisecond)}}, stale: 1},
		{name: "the old epoch before the newer one, asked 100 ms after the newer stream was created, within the skew allowance",
			answers: []epochAnswer{{e1, replaced.Add(100 * time.Millisecond)}, {e2, replaced.Add(time.Second)}}},
		{name: "the old epoch before the newer one, asked 300 ms after the newer stream was created, past the skew allowance",
			answers: []epochAnswer{{e1, replaced.Add(300 * time.Millisecond)}, {e2, replaced.Add(time.Second)}}, stale: 1},
		{name: "no stream", answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {0, replaced.Add(2 * time.Second)}, {e1, old.Add(time.Second)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if counted := staleAnswersCounted(tc.answers); counted != tc.stale {
				t.Fatalf("the answers %v counted %d stale answers; want %d", tc.answers, counted, tc.stale)
			}
		})
	}
}

// The witness keeps the latest send time of the requests answered with the newest epoch it has
// seen. A repeated answer of that epoch moves the time forward and never back. So when the old
// epoch answers a request sent after the newer stream was created, and then a read answers the
// newer epoch, that stale answer is counted, whichever of the old epoch's answers came last.
func TestARepeatedEpochAnswerKeepsTheLatestSendTime(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	replaced := old.Add(10 * time.Second) // The newer stream's creation time.
	e1, e2 := old.UnixMicro(), replaced.UnixMicro()
	for _, tc := range []struct {
		name    string
		answers []epochAnswer
		stale   int64
	}{
		{name: "both old answers were asked before the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e1, old.Add(2 * time.Second)}, {e2, replaced.Add(time.Second)}}},
		{name: "the repeated old answer was asked later, after the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e1, replaced.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the repeated old answer was asked earlier, before the newer stream was created",
			answers: []epochAnswer{{e1, replaced.Add(time.Second)}, {e1, old.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if counted := staleAnswersCounted(tc.answers); counted != tc.stale {
				t.Fatalf("the answers %v counted %d stale answers; want %d", tc.answers, counted, tc.stale)
			}
		})
	}
}
