package main

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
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
	replaced := old.Add(10 * time.Second)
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

func TestCICopyEpochReadNamesARefusedLeaderRequest(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := client.Connection().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&nats.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}})
	if err != nil {
		t.Fatal(err)
	}
	identity := openCICopyEpoch(t.Context(), client, logging.New("test"), nil)
	grant.Grant(t, "$JS.API.INFO")
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "cache lock available", true: "another read holds the cache lock"}[held], func(t *testing.T) {
			if held {
				identity.mu.Lock()
				defer identity.mu.Unlock()
			}
			epoch, err := identity.Read(testnats.Context(t))
			if epoch != 0 || !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, nats.ErrPermissionViolation) {
				t.Fatalf("the refused per-copy read = epoch %d, error %v; want no epoch and the publish refusal", epoch, err)
			}
			if named, ok := bus.RefusedPublishSubject(err); !ok || named != subject {
				t.Fatalf("the refused per-copy read = %v, want the refused subject %s", err, subject)
			}
			if cached := identity.Load(); cached != info.Created.UnixMicro() {
				t.Fatalf("the refused per-copy read replaced the cached epoch with %d", cached)
			}
		})
	}
	grant.Grant(t, ">")
	if epoch, err := identity.Read(testnats.Context(t)); err != nil || epoch != info.Created.UnixMicro() {
		t.Fatalf("the per-copy read after the grant allows it = epoch %d, error %v; want %d", epoch, err, info.Created.UnixMicro())
	}
}

func TestCICopyEpochStartKeepsStaleAnswerReporting(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	logs := &cmdtest.LockedBuffer{}
	stale := metrics.New().NewCounter(ciCopyStaleEpochMetric, "test")
	identity := openCICopyEpoch(t.Context(), client, logging.NewWithWriter("test", logs), stale)
	const old, newer = int64(1798493808123456), int64(1798493818123456)
	identity.reportStale(newer, time.UnixMicro(newer).Add(time.Second))
	identity.reportStale(old, time.UnixMicro(newer).Add(2*time.Second))
	var counted int64
	for _, sample := range stale.Samples() {
		counted += sample.Value
	}
	if counted != 1 {
		t.Fatalf("the epoch opened at startup counted %d stale answers, want 1", counted)
	}
	if found := linesIn(logs.String(), "CI copy stream identity: a read answered the epoch of a replaced stream", map[string]any{
		"level": "WARN", "stale_epoch": float64(old), "newer_epoch": float64(newer),
	}); len(found) != 1 {
		t.Fatalf("the epoch opened at startup did not log the replaced stream's epochs:\n%s", logs.String())
	}
}
