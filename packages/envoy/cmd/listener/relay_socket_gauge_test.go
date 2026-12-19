package main

import (
	"net/http"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var relaySocketsSample = regexp.MustCompile(`(?m)^envoy_listener_relay_sockets (\d+)$`)

// relaySocketsRead is the one envoy_listener_relay_sockets sample met serves.
func relaySocketsRead(t *testing.T, met *metrics.Registry) int {
	t.Helper()
	text := string(met.Text(relaySocketsMetric))
	match := relaySocketsSample.FindAllStringSubmatch(text, -1)
	if len(match) != 1 {
		t.Fatalf("the registry serves no one %s sample:\n%s", relaySocketsMetric, text)
	}
	n, err := strconv.Atoi(match[0][1])
	if err != nil {
		t.Fatalf("the %s sample %q is no count: %v", relaySocketsMetric, match[0][1], err)
	}
	return n
}

// envoy_listener_relay_sockets is the relay sockets a replica holds open: 0 before any opens, one
// more as each upgrade is admitted, one less as each socket is released, whichever end closed it,
// and unchanged by an upgrade the replica refuses. The retirement reader reads a session's use of
// the edge from it, so a socket open between two of the collector's lines shows on the line after.
func TestTheRelaySocketGaugeCountsOpenSockets(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withMaxSockets(2))
	met := metrics.New()
	gauge := newRelaySocketsGauge(met)
	rig.sockets.mu.Lock()
	rig.sockets.openGauge = gauge
	rig.sockets.mu.Unlock()
	if got := relaySocketsRead(t, met); got != 0 {
		t.Fatalf("the gauge reads %d before any socket opened, want 0", got)
	}

	first, _ := rig.open(t, "session-gauge-a")
	if got := relaySocketsRead(t, met); got != 1 {
		t.Fatalf("the gauge reads %d with one socket open, want 1", got)
	}
	rig.open(t, "session-gauge-b")
	if got := relaySocketsRead(t, met); got != 2 {
		t.Fatalf("the gauge reads %d with two sockets open, want 2", got)
	}

	token := "access-token-of-session-gauge-c-" + t.Name()
	rig.broker.Says(token, relaySocketAnswer("session-gauge-c", rig.caller.JKT(), time.Hour, relaySocketProject))
	if _, response, err := rig.dialAs(t, "session-gauge-c", rig.upgradeHeader(t, "session-gauge-c", token), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a third socket past the replica's cap of two was not refused 503: %v (%s)", err, describeUpgrade(response))
	}
	if got := relaySocketsRead(t, met); got != 2 {
		t.Fatalf("the gauge reads %d after a refused upgrade, want the 2 still open", got)
	}

	first.writeMu.Lock()
	err := first.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	first.writeMu.Unlock()
	if err != nil {
		t.Fatalf("close the first socket from its client: %v", err)
	}
	testwait.Eventually(t, "the gauge to count the socket its client closed out", func() bool { return relaySocketsRead(t, met) == 1 })

	rig.sockets.stop()
	testwait.Eventually(t, "the gauge to read 0 once the replica stopped", func() bool { return relaySocketsRead(t, met) == 0 })
}
