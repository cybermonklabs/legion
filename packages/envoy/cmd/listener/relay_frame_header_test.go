package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The room the listener's checks reserve for a frame's headers (bus.RelayFrameHeaderBytes) is 264
// bytes and the subject's length, the relay's headers counted by hand from the protocol below, and
// it is the relay's largest header block exactly: the gap with the longest reason the relay can
// write, over every bus.RelayGapReason below bus.RelayGapReasonCount, which are all
// bus.RelayFrameHeader takes; the highest stream sequence and delivery count a uint64 holds; a
// stream identity of the width the bus writes (bus.StreamIDBytes); and a stored time in RFC 3339
// with nanoseconds, whose longest is 30 bytes. The bus counts the reserve from that writer itself,
// so the hand count is what holds the writer to the protocol: a header the relay adds, stops
// writing, or writes longer or shorter moves the block, and the reserve with it, off the hand count
// and fails this row. So does a reserve the bus counts from other values than the relay's largest:
// smaller ones would store messages no session can be handed whole, and larger ones would refuse
// messages every session could be handed whole. So does a gap reason with no name.
//
// The hand count is the block's first line, "NATS/1.0" and CRLF (10), its closing CRLF (2), and
// each header's line, its name, ": ", its value and CRLF: Envoy-Subject without its subject (17),
// Envoy-Stream-Seq (20) and Envoy-Delivered (19) beside 20 digits each, a uint64's most,
// Envoy-Stream-Id (19) beside the 32 of a stream identity, Envoy-Stored-At (19) beside 30,
// Envoy-Gap (13) beside "true", and Envoy-Gap-Reason (20) beside its longest value,
// repository_withheld (19): 264 bytes, the reserve docs/architecture.md names.
//
// The control is each value the row passes at its largest given at its smallest instead: the block
// must shrink by exactly the bytes that value loses in the header it is written to, so the row's
// largest values are what the relay writes into the block. A header the relay writes from anything
// but the value it is handed, or stops writing, fails it.
func TestTheRelayFrameHeaderBoundIsTheRelaysLargestHeader(t *testing.T) {
	t.Parallel()
	longest := bus.RelayGapRetention
	for reason := range bus.RelayGapReasonCount {
		if reason != bus.RelayGapRetention && reason.Name() == "" {
			t.Errorf("the gap reason %d has no name, so a frame marking its gap says it is the stream's retention gap", reason)
		}
		if len(reason.Name()) > len(longest.Name()) {
			longest = reason
		}
	}
	storedAt := time.Date(2026, 11, 26, 20, 1, 14, 748147695, time.UTC)
	if width := len(storedAt.Format(time.RFC3339Nano)); width != 30 {
		t.Fatalf("UNKNOWN: the stored time takes %d bytes, want the 30 of nanoseconds with no zero trimmed", width)
	}
	const most = 1<<64 - 1
	const handCounted = 12 + 17 + (20 + 20) + (19 + 32) + (19 + 20) + (19 + 30) + (13 + 4) + (20 + 19)
	streamID := strings.Repeat("f", bus.StreamIDBytes)
	reasonLine := len(bus.RelayHeaderGapReason+": \r\n") + len(longest.Name())
	for _, subject := range []string{
		contracts.LegacyAgentSubject("ses_header_bound"),
		"notifications.dispatch.issue.ACME-1.comment",
		"notifications.github.cybermonklabs.legion.pull_request.opened",
	} {
		header := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, most, streamID, most, storedAt, true, longest)})
		reserved := bus.RelayFrameHeaderBytes(subject)
		if want := handCounted + len(subject); reserved != want {
			t.Errorf("the listener reserves %d bytes for the relay's headers on %s, want %d, the protocol's headers counted by hand", reserved, subject, want)
		}
		if header != reserved {
			t.Errorf("the relay's largest header for %s takes %d bytes and the listener reserves %d: want them equal", subject, header, reserved)
		}
		for _, smaller := range []struct {
			name  string
			block natsgo.Header
			loses int
		}{
			{"a stream sequence of 1", bus.RelayFrameHeader(subject, 1, streamID, most, storedAt, true, longest), 19},
			{"a delivery count of 1", bus.RelayFrameHeader(subject, most, streamID, 1, storedAt, true, longest), 19},
			{"a stream identity of one byte", bus.RelayFrameHeader(subject, most, "f", most, storedAt, true, longest), bus.StreamIDBytes - 1},
			{"a stored time on the second", bus.RelayFrameHeader(subject, most, streamID, most, storedAt.Truncate(time.Second), true, longest), len(".748147695")},
			{"the stream's retention gap", bus.RelayFrameHeader(subject, most, streamID, most, storedAt, true, bus.RelayGapRetention), reasonLine},
			{"no gap", bus.RelayFrameHeader(subject, most, streamID, most, storedAt, false, longest), len(bus.RelayHeaderGap+": true\r\n") + reasonLine},
		} {
			if lost := header - bus.MessageBytes(&natsgo.Msg{Header: smaller.block}); lost != smaller.loses {
				t.Errorf("control: %s for %s takes %d bytes off the block, want %d: the row's largest value there is not what the relay writes", smaller.name, subject, lost, smaller.loses)
			}
		}
	}
}
