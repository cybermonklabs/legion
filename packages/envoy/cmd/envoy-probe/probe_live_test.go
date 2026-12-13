package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
)

// l-v-probe (D12's P11): the built probe, its observation build, on a listener process and a hub
// of its own, its clock moved through its control and every reading taken from the probe's own
// /metrics and standard output. The clock moves to a moment only once the probe reports the timer
// due there as armed, and the next move waits for the send, receipt or hold line, and the series,
// the last move made; a held receipt's release is a timer of its own, armed once the probe holds
// the message's frame.
//
//   - Two minutes of sends, one of each path every 15 s: each path's last send moves to each send,
//     and each message is received, with no overdue count.
//   - A direct receipt held to 58 s and a role receipt held to 62 s, each read before the clock
//     moves on: the first counts in no overdue count; the second is counted once, 60 s after its
//     send, and its late receipt lowers the overdue gauge but not the count.
//   - The role claim released (the role path stops): the role messages are accepted and never
//     received, so the role path's oldest unreceived send stays at its first, its overdue count
//     grows from 60 s after that send, and the direct path's stays 0.
//   - Both paths held: the direct path's oldest unreceived send stays at its first, and both
//     overdue counts grow.
//   - The sends paused while the probe runs: two intervals pass with no send and each path's last
//     send stays at its last.
//
// At the end, each path's send-to-receipt histogram counts each receipt line of that path.
func TestTheProbeOnAListenerProcessTimesEachStop(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-live")
	options := s.probeOn(t, probeBinary(t, true), "ses_probe_live", true)
	p := startProbe(t, options)
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	start := p.clock(t).Now
	at := func(n int) time.Time { return start.Add(time.Duration(n) * probe.DefaultInterval) }
	paths := []string{probe.PathDirect, probe.PathRole}

	body := p.scrape(t)
	for _, path := range paths {
		require(t, body, series(probe.OverdueTotalMetric, path), 0)
		require(t, body, series(probe.OverdueMetric, path), 0)
		require(t, body, series(probe.OldestUnreceivedMetric, path), 0)
		require(t, body, series(probe.LastSendMetric, path), 0)
	}

	// tick moves the clock to the n-th send, waits for both paths' sends, accepted at its moment,
	// and for the receipt of each path of receive, at its send, and answers the probe's series
	// then, each path's last send at the send.
	tick := func(n int, receive ...string) string {
		t.Helper()
		p.step(t, at(n))
		for _, path := range paths {
			if line := p.await(t, "its send "+path, sent(path, n)); line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at(n)) {
				t.Fatalf("send %d of %s is %+v, want accepted at %s", n, path, line, at(n))
			}
		}
		for _, path := range receive {
			if line := p.await(t, "the receipt of "+path, received(path, n)); line.Seconds == nil || *line.Seconds != 0 || line.Overdue {
				t.Fatalf("the receipt of %s %d is %+v, want it at its send", path, n, line)
			}
		}
		body := p.scrape(t)
		for _, path := range paths {
			require(t, body, series(probe.LastSendMetric, path), unix(at(n)))
		}
		return body
	}

	// Two minutes of sends.
	for n := 1; n <= 8; n++ {
		body := tick(n, paths...)
		for _, path := range paths {
			require(t, body, series(probe.OverdueTotalMetric, path), 0)
			require(t, body, series(probe.SendToReceiptMetric+"_count", path), float64(n))
			require(t, body, series(probe.OldestUnreceivedMetric, path), 0)
		}
	}

	// A direct receipt held to 58 s: received before the bound, it counts in no overdue count.
	p.controlDo(t, "/test/holds/next", map[string]string{"path": probe.PathDirect, "age": "58s"})
	tick(9, probe.PathRole)
	p.await(t, "the hold of direct 9", held(probe.PathDirect, 9))
	for n := 10; n <= 12; n++ {
		body := tick(n, paths...)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathDirect), unix(at(9)))
		require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
	}
	p.step(t, at(9).Add(58*time.Second))
	if line := p.await(t, "the receipt of direct 9", received(probe.PathDirect, 9)); line.Seconds == nil || *line.Seconds != 58 || line.Overdue {
		t.Fatalf("the receipt held to 58 s is %+v, want it at 58 s and not overdue", line)
	}
	body = p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
	require(t, body, series(probe.OverdueMetric, probe.PathDirect), 0)
	require(t, body, series(probe.OldestUnreceivedMetric, probe.PathDirect), 0)
	require(t, body, series(probe.SendToReceiptMetric+"_max", probe.PathDirect), 58)

	// A role receipt held to 62 s: overdue 60 s after its send, counted once.
	p.controlDo(t, "/test/holds/next", map[string]string{"path": probe.PathRole, "age": "62s"})
	tick(13, probe.PathDirect)
	p.await(t, "the hold of role 13", held(probe.PathRole, 13))
	for n := 14; n <= 16; n++ {
		body := tick(n, paths...)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathRole), 0)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), unix(at(13)))
	}
	body = tick(17, paths...)
	require(t, body, series(probe.OverdueTotalMetric, probe.PathRole), 1)
	require(t, body, series(probe.OverdueMetric, probe.PathRole), 1)
	require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), unix(at(13)))
	require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
	p.step(t, at(13).Add(62*time.Second))
	if line := p.await(t, "the receipt of role 13", received(probe.PathRole, 13)); line.Seconds == nil || *line.Seconds != 62 || !line.Overdue {
		t.Fatalf("the receipt held to 62 s is %+v, want it at 62 s and overdue", line)
	}
	body = p.scrape(t)
	require(t, body, series(probe.OverdueTotalMetric, probe.PathRole), 1)
	require(t, body, series(probe.OverdueMetric, probe.PathRole), 0)
	require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), 0)
	require(t, body, series(probe.SendToReceiptMetric+"_max", probe.PathRole), 62)
	require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)

	// The role path stopped: its first unreceived send is the 18th.
	p.controlDo(t, "/test/role", map[string]bool{"claim": false})
	for n := 18; n <= 21; n++ {
		body := tick(n, probe.PathDirect)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathRole), 1)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), unix(at(18)))
		require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
	}
	for _, step := range []struct {
		n       int
		overdue float64
	}{{22, 1}, {23, 2}} {
		body := tick(step.n, probe.PathDirect)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathRole), 1+step.overdue)
		require(t, body, series(probe.OverdueMetric, probe.PathRole), step.overdue)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), unix(at(18)))
		require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
		require(t, body, series(probe.OverdueMetric, probe.PathDirect), 0)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathDirect), 0)
	}
	roleOverdue := func(body string) float64 { return sample(t, body, series(probe.OverdueTotalMetric, probe.PathRole)) }
	lastRole := roleOverdue(p.scrape(t))

	// Both paths held: the direct path's first unreceived send is the 24th.
	p.controlDo(t, "/test/holds", map[string][]string{"paths": paths})
	for n := 24; n <= 27; n++ {
		body := tick(n)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), 0)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathDirect), unix(at(24)))
	}
	for _, step := range []struct {
		n       int
		overdue float64
	}{{28, 1}, {29, 2}} {
		body := tick(step.n)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathDirect), step.overdue)
		require(t, body, series(probe.OverdueMetric, probe.PathDirect), step.overdue)
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathDirect), unix(at(24)))
		require(t, body, series(probe.OldestUnreceivedMetric, probe.PathRole), unix(at(18)))
		if role := roleOverdue(body); role <= lastRole {
			t.Fatalf("at send %d the role path's overdue count is %v, %v at the step before: it does not grow", step.n, role, lastRole)
		} else {
			lastRole = role
		}
	}

	// The sends paused while the probe runs: two intervals pass, each path's last send stays at
	// the 29th, and the sends once resumed are numbered 30, made at the next interval, so neither
	// paused interval sent one.
	p.controlDo(t, "/test/sends", map[string]bool{"paused": true})
	for n := 30; n <= 31; n++ {
		p.step(t, at(n))
		body := p.scrape(t)
		for _, path := range paths {
			require(t, body, series(probe.LastSendMetric, path), unix(at(29)))
		}
		p.requireRunning(t)
	}
	p.controlDo(t, "/test/sends", map[string]bool{"paused": false})
	p.step(t, at(32))
	for _, path := range paths {
		if line := p.await(t, "its first send "+path+" after the resume", sent(path, 30)); line.SentAt == nil || !line.SentAt.Equal(at(32)) {
			t.Fatalf("the first send of %s after the resume is %+v, want send 30 at %s", path, line, at(32))
		}
	}
	if sends := p.matching(func(l probeLine) bool { return l.Event == "send" }); len(sends) != 2*30 {
		t.Fatalf("the probe made %d sends by its first interval after the resume, want %d", len(sends), 2*30)
	}

	body = p.scrape(t)
	for _, path := range paths {
		receipts := len(p.matching(func(l probeLine) bool { return l.Event == "receipt" && l.Path == path }))
		require(t, body, series(probe.SendToReceiptMetric+"_count", path), float64(receipts))
	}
}
