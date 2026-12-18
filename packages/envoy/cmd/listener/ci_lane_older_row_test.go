package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener of an older row, here the start given a copy of the row at #10262's byte limit, on a
// stream held at this row's limit sends no update and logs the difference at WARN: during a rolling
// update, an older pod beside a newer one never lowers what the newer one raised. The real surface's
// raise part runs #10262's own listener binary on the raised stream.
func TestAListenerOfAnOlderRowLeavesARaisedStreamAsItIs(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	testnats.CreateStreamOn(t, hub.conn, ciEventsRow(t).Config())
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	updates, err := hub.conn.SubscribeSync("$JS.API.STREAM.UPDATE." + ciLaneStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	older := ciEventsRow(t)
	older.Stream.MaxBytes = heldMaxBytes
	var output bytes.Buffer
	if err := ensureCIStream(context.Background(), hub.conn, older, 2*time.Minute, logging.NewWithWriter("test", &output)); err != nil {
		t.Fatalf("the start of the older row on the raised stream = %v, want it to use the stream", err)
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if msg, err := updates.NextMsg(0); err == nil {
		t.Errorf("the start of the older row sent an update of %s: %s", ciLaneStreamName, msg.Data)
	}
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != ciLaneMaxBytes {
		t.Fatalf("%s after the start of the older row is %+v (%v), want the byte limit %d", ciLaneStreamName, info, err, int64(ciLaneMaxBytes))
	}
	difference := fmt.Sprintf("stream %s: max_bytes is %d, declared %d; the listener uses it as the hub holds it", ciLaneStreamName, int64(ciLaneMaxBytes), int64(heldMaxBytes))
	if level := logLine(t, output.String(), difference)["level"]; level != "WARN" {
		t.Errorf("the difference is logged at %v, want WARN", level)
	}
}
