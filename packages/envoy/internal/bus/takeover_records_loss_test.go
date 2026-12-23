package bus

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of a role's takeover records (Client.TakeoverRecords) whose STREAM.INFO reaches the
// server while the proxy freezes the server's replies, so its answer is withheld, and whose
// connection the proxy then cuts, answers ErrRequestLostWithConnection within 100 ms of nats.go's
// report of the drop, while the connection is still down: the claim route's handover
// (cmd/listener's runTakenRoleDrain) makes that read under the role's guard, and lets the guard go
// to wait for the connection only once the read has answered. The read made again once the
// connection is back answers the record the stream holds.
//
//nolint:paralleltest // the read's answer is bounded to 100 ms after nats.go reports the drop.
func TestATakeoverRecordsReadWhoseReplyTheDropLostAnswersTheLoss(t *testing.T) {
	const role, previous = "lost-takeover-read", "ses_lost_takeover_read"
	client, proxy := jetStreamPlaceProxied(t)
	subject := TakeoverSubject(role, previous, "attempt1")
	if err := client.WriteTakeoverRecord(testwait.Context(t), subject, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1}); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	// Watched from after the write, so no STREAM.INFO the write made reads as the read's.
	arrived := jetStreamPlaceArrivals(t, jsAPI("STREAM.INFO", Stream))
	ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
	defer cancel()
	proxy.FreezeServerReplies()
	answered := make(chan jetStreamPlaceAnswer, 1)
	go func() {
		_, err := client.TakeoverRecords(ctx, role)
		answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
	}()
	awaitJetStreamPlaceSend(t, answered, arrived, "the read's STREAM.INFO to reach the server while its reply is frozen")
	requireJetStreamPlaceLoss(t, client, proxy, answered)

	proxy.Restore()
	records, err := client.TakeoverRecords(testwait.Context(t), role)
	if err != nil || len(records) != 1 || records[0].Subject != subject || records[0].Record.Previous != previous {
		t.Fatalf("the read made again once the connection was back = %+v (%v), want the one record on %s", records, err, subject)
	}
}
