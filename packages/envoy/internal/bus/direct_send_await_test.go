package bus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A session that says how long it waits has Dispatch wait for a direct Send's record that long. The
// wait asks the stream less often the longer it lasts, and its last reads must still come before its
// end, so most of these records land in its last two seconds.
// If this test fails because it is brittle, delete it.
func TestAWaitForADirectSendRecordReadsOneThatLandsAnyTimeBeforeItsEnd(t *testing.T) {
	t.Parallel()
	const wait = contracts.UserTurnAcceptLongest - time.Second
	const mostReads = 80
	landings := []time.Duration{0, 90 * time.Millisecond, time.Second, 5 * time.Second, 11 * time.Second}
	for left := 2 * time.Second; left > directSendRecordPoll; left -= 50 * time.Millisecond {
		landings = append(landings, wait-left)
	}
	const subject = DirectSendReceiptPrefix + "origin.ses_late.message.1"
	record := DirectSendPublication{StreamID: "stream", Sequence: 7, EventID: "event", Epoch: "epoch"}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(map[string]any{"message": map[string]any{
		"subject": subject, "seq": 8, "data": data, "hdrs": []byte("NATS/1.0\r\n" + nats.MsgIdHdr + ": " + subject + "\r\n\r\n"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Bubble(t, func(t testing.TB) {
		var landsAt time.Time
		reads := 0
		conn, err := nats.Connect(nats.DefaultURL, nats.NoReconnect(), nats.InProcessServer(testnats.NewPipeServer(func(asked string) (string, bool) {
			if asked == streamInfoSubject {
				return `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + Stream + `","num_replicas":1},"total":0,"state":{"messages":0},"cluster":{"leader":"stand-in"}}`, true
			}
			reads++
			if time.Now().Before(landsAt) {
				return `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`, true
			}
			return string(stored), true
		})))
		if err != nil {
			t.Fatalf("connect to the stand-in: %v", err)
		}
		defer conn.Close()
		client := &Client{Conn: conn}
		for _, lands := range landings {
			reads = 0
			began := time.Now()
			landsAt = began.Add(lands)
			ctx, cancel := context.WithDeadline(t.Context(), began.Add(wait))
			got, err := awaitDirectSendRecord[DirectSendPublication](ctx, client, subject)
			cancel()
			if err != nil || got != record {
				t.Fatalf("the wait of %s for a record that landed after %s answered %v, %v, want the record", wait, lands, got, err)
			}
			if late := time.Since(landsAt); late > max(directSendRecordPoll, lands/7) {
				t.Fatalf("a record that landed after %s was read %s later", lands, late)
			}
			if reads > mostReads {
				t.Fatalf("the wait for a record that landed after %s read the stream %d times, want at most %d", lands, reads, mostReads)
			}
		}
	})
}
