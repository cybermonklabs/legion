package streams

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// stop reads an error that stopped update as a failure (exit 1) only when the write made nothing:
// Apply's answered error, a placement refusal (10005), which it never reads again so
// RetryPlacement still sees it, and an answered Ensure error whose stream reads again as before.
// An answered error whose stream reads otherwise again held the answer to a read after the write
// landed: the change is recorded and the stop is UNKNOWN (exit 2), naming only the differences the
// write made good. A stream gone after its write, one that cannot be read again, an error that is
// not answered and an update that drew no answer joined to the answered read after it are UNKNOWN.
func TestStopFailsOnlyAWriteThatMadeNothing(t *testing.T) {
	placement := fmt.Errorf("create ENVOY_NOTIFICATIONS: %w", &nats.APIError{Code: 400, ErrorCode: PlacementCode, Description: "no suitable peers for placement"})
	afterCreate := fmt.Errorf("await the leader of ENVOY_NOTIFICATIONS after its create: %w", &nats.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"})
	unanswered := fmt.Errorf("create ENVOY_NOTIFICATIONS: %w", context.DeadlineExceeded)
	updateThenRead := fmt.Errorf("the update drew no answer when the wait ended: %w, and the read after it: %w", context.DeadlineExceeded, &nats.APIError{Code: 503, ErrorCode: 10008})
	copies := streamset.Difference{Setting: "num_replicas", Want: "3", Got: "1", Raise: true}
	age := streamset.Difference{Setting: "max_age", Want: "720h0m0s", Got: "1h0m0s", Raise: true}
	missing := reading{missing: true}
	raise := reading{drift: []streamset.Difference{copies, age}}
	for _, row := range []struct {
		name   string
		err    error
		before reading
		now    reading
		unread string
		apply  bool
		exit   int
		change string
	}{
		{name: "a placement refusal, not read again", err: placement, before: missing, now: reading{}, exit: 1},
		{name: "a create refused, still missing", err: afterCreate, before: missing, now: missing, exit: 1},
		{name: "a raise refused, still as it was", err: afterCreate, before: raise, now: raise, exit: 1},
		{name: "a create that landed before an answered read", err: afterCreate, before: missing, now: reading{}, exit: 2, change: Made},
		{name: "a raise of the copies alone that landed", err: afterCreate, before: raise, now: reading{drift: []streamset.Difference{age}}, exit: 2, change: "raised: " + copies.String()},
		{name: "a stream gone after a raise", err: afterCreate, before: raise, now: missing, exit: 2},
		{name: "a stream that cannot be read again", err: afterCreate, before: missing, unread: "STREAM.NAMES: nats: timeout", exit: 2},
		{name: "a write that drew no answer", err: unanswered, before: missing, now: reading{}, exit: 2},
		{name: "an update that drew no answer joined to an answered read", err: updateThenRead, before: raise, now: raise, exit: 2},
		{name: "Apply's refusal", err: &reconcile.Refusal{Reason: "a lower value would cut stored messages"}, apply: true, exit: 1},
		{name: "the hub's answer to Apply", err: fmt.Errorf("make stream ENVOY_CI_REVISIONS: %w", &reconcile.APIError{Code: 400, ErrCode: PlacementCode}), apply: true, exit: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var w *write
			read := false
			if !row.apply {
				w = &write{before: row.before, read: func() (reading, string) {
					read = true
					return row.now, row.unread
				}}
			}
			var report Report
			report.stop(bus.Stream, row.err, w)
			require.Equal(t, row.exit, report.ExitCode(), "%v", report.Lines())
			if row.exit == 1 {
				require.True(t, errors.Is(report.Failures[0].Err, row.err), "the failure lost its error")
			}
			if row.err == placement || row.err == unanswered || row.err == updateThenRead {
				require.False(t, read, "stop read the stream again after an error that settles the stop alone")
			}
			if row.change == "" {
				require.Empty(t, report.Changes)
				return
			}
			require.Equal(t, []Finding{{Stream: bus.Stream, What: row.change}}, report.Changes)
		})
	}
}

// readAgain reads a stream on a real server as update read it before its write: the notification
// stream missing, then at a byte limit below the declared one, read twice alike (the same drift),
// then raised to it (a changed drift). With each reading as before, an answered Ensure error stops
// update as a failure while the stream reads unchanged, and as the raise and UNKNOWN once it
// reads changed.
func TestReadAgainReadsTheStreamAsUpdateRead(t *testing.T) {
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	stream, ok := streamset.Find(streamset.Declared(streamset.Settings{StreamMaxBytes: 2 << 20}), bus.Stream)
	require.True(t, ok)
	ctx := t.Context()
	read := func() reading {
		t.Helper()
		now, unread := readAgain(ctx, conn, stream)
		require.Empty(t, unread)
		return now
	}
	answer := fmt.Errorf("await the leader of %s: %w", stream.Name, &nats.APIError{Code: 503, ErrorCode: 10008})
	stopAfter := func(before reading) Report {
		var report Report
		report.stop(stream.Name, answer, &write{before: before, read: func() (reading, string) { return readAgain(ctx, conn, stream) }})
		return report
	}

	before := read()
	require.True(t, before.missing, "a stream the server lacks read present")
	require.Equal(t, 1, stopAfter(before).ExitCode(), "a stream still missing is a write that made nothing")

	lowered := stream.Config
	lowered.MaxBytes = 1 << 20
	_, err = js.AddStream(&lowered)
	require.NoError(t, err)
	before = read()
	require.False(t, before.missing)
	require.Contains(t, differences(before.drift), "max_bytes is 1048576, want 2097152")
	require.True(t, read().same(before), "two reads of an unchanged stream differ")
	require.Equal(t, 1, stopAfter(before).ExitCode(), "a stream that reads as before is a write that made nothing")

	_, err = js.UpdateStream(&stream.Config)
	require.NoError(t, err)
	after := read()
	require.False(t, after.same(before), "a raised byte limit reads as before")
	report := stopAfter(before)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []Finding{changeFrom(stream.Name, before, after)}, report.Changes)
	require.Contains(t, report.Changes[0].What, "max_bytes is 1048576, want 2097152")
}
