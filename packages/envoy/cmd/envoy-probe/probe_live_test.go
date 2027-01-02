package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
)

// The observation build's probe runs on a listener process and a hub of its own, and every reading comes
// from its own /metrics and standard output. Its clock moves to a moment only once the probe reports the
// timer due there as armed, and the next move waits for the lines and the heartbeat of the last one.
//
//   - Two minutes of sends: the last send moves to each send, and each message is received.
//   - A receipt held to 58 s, and one held to 62 s: the first counts in no overdue count. The second is
//     counted once, 60 s after its send, and its late receipt lowers the overdue gauge but not the count.
//   - The path held: the oldest unreceived send stays at its first, and the overdue count grows from 60 s
//     after that send until the release.
//   - The sends paused: two intervals pass with no send, and the last send stays where it was.
//
// At the end, the send-to-receipt histogram counts each receipt line.
func TestTheProbeOnAListenerProcessTimesEachStop(t *testing.T) {
	t.Parallel()
	s := startStack(t, "live")
	p := startProbe(t, s.probeOn(t, probeBinary(t, true)))
	p.awaitSession(t)
	start := p.clock(t).Now
	at := func(n int) time.Time { return start.Add(time.Duration(n) * probe.DefaultInterval) }
	paths := map[string][]string{"paths": {probe.PathNativeSession}}
	holdNext := func(age string) {
		t.Helper()
		p.controlDo(t, "/test/holds/next", map[string]string{"path": probe.PathNativeSession, "age": age})
	}

	body := p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric), 0)
	require(t, body, series(probe.OverdueMetric), 0)
	require(t, body, series(probe.OldestUnreceivedMetric), 0)
	require(t, body, series(probe.LastSendMetric), unix(start))

	interval := func(n int) string {
		t.Helper()
		p.step(t, at(n))
		if n%6 == 0 {
			p.awaitHeartbeats(t, 1+n/6)
		}
		return p.scrape(t)
	}
	tick := func(n int) string {
		t.Helper()
		body := interval(n)
		if line := p.await(t, "its send", sent(n)); line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at(n)) {
			t.Fatalf("send %d is %+v, want accepted at %s", n, line, at(n))
		}
		require(t, body, series(probe.LastSendMetric), unix(at(n)))
		return body
	}
	arrives := func(n int) string {
		t.Helper()
		tick(n)
		if line := p.await(t, "its receipt", received(n)); line.Seconds == nil || *line.Seconds != 0 || line.Overdue {
			t.Fatalf("the receipt of message %d is %+v, want it at its send", n, line)
		}
		return p.scrape(t)
	}

	for n := 1; n <= 8; n++ {
		body := arrives(n)
		require(t, body, series(probe.OverdueTotalMetric), 0)
		require(t, body, series(probe.SendToReceiptMetric+"_count"), float64(n))
		require(t, body, series(probe.OldestUnreceivedMetric), 0)
	}

	holdNext("58s")
	tick(9)
	p.await(t, "the hold of message 9", held(9))
	for n := 10; n <= 12; n++ {
		body := arrives(n)
		require(t, body, series(probe.OldestUnreceivedMetric), unix(at(9)))
		require(t, body, series(probe.OverdueTotalMetric), 0)
	}
	p.step(t, at(9).Add(58*time.Second))
	if line := p.await(t, "the receipt of message 9", received(9)); line.Seconds == nil || *line.Seconds != 58 || line.Overdue {
		t.Fatalf("the receipt held to 58 s is %+v, want it at 58 s and not overdue", line)
	}
	body = p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric), 0)
	require(t, body, series(probe.OverdueMetric), 0)
	require(t, body, series(probe.OldestUnreceivedMetric), 0)
	require(t, body, series(probe.SendToReceiptMetric+"_max"), 58)

	holdNext("62s")
	tick(13)
	p.await(t, "the hold of message 13", held(13))
	for n := 14; n <= 16; n++ {
		body := arrives(n)
		require(t, body, series(probe.OverdueTotalMetric), 0)
		require(t, body, series(probe.OldestUnreceivedMetric), unix(at(13)))
	}
	body = arrives(17)
	require(t, body, series(probe.OverdueTotalMetric), 1)
	require(t, body, series(probe.OverdueMetric), 1)
	require(t, body, series(probe.OldestUnreceivedMetric), unix(at(13)))
	p.step(t, at(13).Add(62*time.Second))
	if line := p.await(t, "the receipt of message 13", received(13)); line.Seconds == nil || *line.Seconds != 62 || !line.Overdue {
		t.Fatalf("the receipt held to 62 s is %+v, want it at 62 s and overdue", line)
	}
	body = p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric), 1)
	require(t, body, series(probe.OverdueMetric), 0)
	require(t, body, series(probe.OldestUnreceivedMetric), 0)
	require(t, body, series(probe.SendToReceiptMetric+"_max"), 62)

	p.controlDo(t, "/test/holds", paths)
	for n := 18; n <= 23; n++ {
		body := tick(n)
		p.await(t, "its hold", held(n))
		overdue := float64(max(0, n-21))
		require(t, body, series(probe.OverdueTotalMetric), 1+overdue)
		require(t, body, series(probe.OverdueMetric), overdue)
		require(t, body, series(probe.OldestUnreceivedMetric), unix(at(18)))
	}
	p.controlDo(t, "/test/holds/release", paths)
	for n := 18; n <= 23; n++ {
		took := at(23).Sub(at(n))
		if line := p.await(t, "the receipt of a released message", received(n)); line.Seconds == nil || *line.Seconds != took.Seconds() || line.Overdue != (took >= probe.DefaultReceiptBound) {
			t.Fatalf("the receipt of message %d is %+v, want it at %s", n, line, took)
		}
	}
	body = p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric), 3)
	require(t, body, series(probe.OverdueMetric), 0)
	require(t, body, series(probe.OldestUnreceivedMetric), 0)

	p.controlDo(t, "/test/sends", map[string]bool{"paused": true})
	for n := 24; n <= 25; n++ {
		require(t, interval(n), series(probe.LastSendMetric), unix(at(23)))
		p.requireRunning(t)
	}
	p.controlDo(t, "/test/sends", map[string]bool{"paused": false})
	p.step(t, at(26))
	if line := p.await(t, "its first send after the resume", sent(24)); line.SentAt == nil || !line.SentAt.Equal(at(26)) {
		t.Fatalf("the first send after the resume is %+v, want send 24 at %s", line, at(26))
	}
	p.await(t, "its receipt", received(24))
	if sends := p.matching(func(l probeLine) bool { return l.Event == "send" }); len(sends) != 24 {
		t.Fatalf("the probe made %d sends by its first interval after the resume, want 24", len(sends))
	}
	receipts := len(p.matching(func(l probeLine) bool { return l.Event == "receipt" }))
	require(t, p.scrape(t), series(probe.SendToReceiptMetric+"_count"), float64(receipts))
}
