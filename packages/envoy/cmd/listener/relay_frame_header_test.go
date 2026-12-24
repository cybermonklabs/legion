package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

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
	session := "ses_header_bound"
	agent := contracts.LegacyAgentSubject(session)
	for _, stored := range []string{"notifications.dispatch.agent.ACME." + session, "notifications.github._._.merge_state." + session + ".acme.pub.1"} {
		header := bus.RelayFrameHeader(agent, most, streamID, most, storedAt, true, longest)
		header.Set(bus.RelayHeaderStoredSubject, stored)
		if got, reserved := bus.MessageBytes(&natsgo.Msg{Header: header}), bus.RelayFrameHeaderBytes(stored); got != reserved {
			t.Errorf("the relay's largest header for the form copy on %s, shown under %s, takes %d bytes and the listener reserves %d: want them equal", stored, agent, got, reserved)
		}
	}
}
