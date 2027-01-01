//go:build testhooks

package main

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A relay that takes a session over and makes its consumer again takes its boundary from the end of the
// stream that NATS names at that moment. Where NATS names an old end, the session's first receipts for the
// messages between that end and the last one that the earlier relay was given count as received, and only
// the one at that end counts as a receipt after a hand-over. The sends do not depend on the end: each copy
// counts as sent and as redelivered, since the replaced consumer had delivered its message. Control: the
// same order where NATS names the true end, and each of the three counts as a receipt after a hand-over.
func TestReceiptsPastAnOldStreamEndDoNotCountAsAHandOvers(t *testing.T) {
	t.Parallel()
	const (
		floor, oldEnd, delivered = 2, 3, 5

		read    = "$JS.API.STREAM.INFO." + bus.Stream
		created = "the relay's create"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []struct {
			name                 string
			old                  bool
			received, handedOver float64
		}{
			{name: "an old end", old: true, received: 2, handedOver: 1},
			{name: "the true end", received: 0, handedOver: 3},
		} {
			t.Run(fmt.Sprintf("names %s, NATS names %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r, replaced := newLandedCreateRig(t, mode)
				old, err := r.admin.RequestWithContext(testwait.Context(t), read, nil)
				if err != nil {
					t.Fatalf("read the stream before its last messages: %v", err)
				}
				if last := streamLastSeq(t, r.harness.client); last != oldEnd {
					t.Fatalf("the plant did not take: the stream ends at %d before its last messages, want %d", last, oldEnd)
				}
				for range delivered - oldEnd {
					storeAs(t, r.relayRig, landedCreateSession, "held-")
				}
				testwait.Until(t, "the earlier relay's pull request to be given the last messages", func() (string, bool) {
					info := r.info(t)
					return fmt.Sprintf("floor %d, delivered %d, %d awaiting an answer", info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending),
						info.AckFloor.Stream == floor && info.Delivered.Stream == delivered && info.NumAckPending == delivered-floor
				})
				r.relays.runExited(r.run, relayCancelNotOurs)
				standIn := startSessionStandIn(t, r.url, landedCreateSession, answerDone)
				if row.old {
					consumers := r.deps.consumers.consumers
					consumers.SetCreateFault(func(string) error {
						consumers.SetCreateFault(nil)
						r.stall.stall()
						r.stall.dropped.Add(droppedRequest{subject: created})
						return nil
					})
					r.stall.pass(`"subjects_filter"`)
					r.stall.stall(read)
				}
				r.relays.looks.relaysBy(r.relays.wanted)
				r.gain(&bindEvidence{heldBefore: true})
				for creates := !row.old; !creates; {
					request := testwait.Next(t, "the relay to read the stream or to create its consumer", &r.stall.dropped, func(droppedRequest) bool { return true })
					if creates = request.subject == created; !creates {
						answerDropped(t, r.admin, request, old.Data)
					}
				}

				for i, frame := range standIn.receive(t, delivered-floor) {
					if want := uint64(floor + 1 + i); frame.seq != want {
						t.Fatalf("copy %d is of message %d, want %d", i+1, frame.seq, want)
					}
				}
				awaitCounts(t, r.met, outcomeCounts{outcomeSeries(outcomeSent): 3, outcomeSeries(outcomeRedelivered): 3, outcomeSeries(outcomeDone): 3})
				if stands := r.info(t); stands.Created.Equal(replaced.Created) {
					t.Fatalf("the plant did not take: the relay kept the consumer of %s", stands.Created)
				}
				boundary := uint64(oldEnd)
				if !row.old {
					boundary = r.createRead(t, delivered)
				}
				if view, _ := r.relayOf(landedCreateSession); view.boundary != boundary {
					t.Errorf("the relay's boundary is %d, want %d", view.boundary, boundary)
				}
				requireCounts(t, r.met, outcomeCounts{outcomeSeries(outcomeReceived): row.received, handoverReceiptsMetric: row.handedOver})
			})
		}
	}
}
