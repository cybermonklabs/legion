package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's start reads ENVOY_CI_EVENTS through its client's requester (bus.Client's
// APIRequester), and a read whose reply the drop of its connection lost does not end the start:
// the requester answers the loss at the drop, the start logs it as a failed attempt and tries
// again every ciLaneStartPause, and once the connection is back it makes the stream and its
// durable (ensureCIEventsStream).
//
// The control is ensureCIEventsStream ending at its first failure that is no refusal: the start
// answers the loss.
func TestTheCILaneStartSendsAgainAReadWhoseReplyTheDropLost(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	hold := testnats.StartReplyHold(t, hub.url)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)

	held := hold.Hold(ciStreamInfoSubject)
	var output bytes.Buffer
	started := make(chan error, 1)
	go func() {
		started <- ensureCIEventsStream(context.Background(), client.APIRequester(), 2*time.Minute, logging.NewWithWriter("test", &output))
	}()
	listenerAwaitWithheld(t, "the start's read of "+ciLaneStreamName, held, true, started)
	hold.Cut()
	testwait.Until(t, "the client to read its connection down", func() (string, bool) {
		return client.Connection().Status().String(), !client.Connection().IsConnected()
	})
	hold.Restore()

	if err := testwait.Receive(t, "the start after its read's reply was lost", started); err != nil {
		t.Fatalf("the start whose read of %s the drop lost = %v, want the stream made once the connection was back", ciLaneStreamName, err)
	}
	if !slices.ContainsFunc(strings.Split(output.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "the read or create of the stream failed") && strings.Contains(line, `"attempt":1,`) &&
			strings.Contains(line, bus.ErrRequestLostWithConnection.Error())
	}) {
		t.Fatalf("the start logged no failed first attempt naming the lost read; its output:\n%s", output.String())
	}
	if streamAbsent(t, hub.js, ciLaneStreamName) {
		t.Fatalf("the start made no %s", ciLaneStreamName)
	}
	requireClickHousesDurable(t, hub.js, 3)
}
