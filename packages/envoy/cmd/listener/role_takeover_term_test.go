package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

const (
	termRole     = "term-role"
	termPrevious = "ses_term_previous"
	termTaker    = "ses_term_taker"
)

func startTermTakeover(t *testing.T, harness listenerDeliveryHarness) (string, bus.StoredTakeoverRecord) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+termRole, "term-row."+id.New())
	if _, err := harness.client.JS().Publish(contracts.LegacyAgentSubject(termPrevious), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a role message of %s on %s's subject: %v", termRole, termPrevious, err)
	}
	if _, _, err := harness.registry.SetRole(termTaker, "test-machine", termRole, false); err != nil {
		t.Fatalf("%s claims %s: %v", termTaker, termRole, err)
	}
	record := bus.TakeoverRecord{Role: termRole, Previous: termPrevious, ClaimedAt: time.Now().UnixMilli(), FloorMissed: true}
	if err := harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(termRole, termPrevious, id.New()), record); err != nil {
		t.Fatalf("write the takeover record of %s: %v", termRole, err)
	}
	records := termRecords(t, harness)
	if len(records) != 1 {
		t.Fatalf("the stream holds %d takeover records of %s, want the one this row wrote", len(records), termRole)
	}
	return item.EventID, records[0]
}

func termRecords(t *testing.T, harness listenerDeliveryHarness) []bus.StoredTakeoverRecord {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	records, err := harness.client.TakeoverRecords(ctx, termRole)
	if err != nil {
		t.Fatalf("read the takeover records of %s: %v", termRole, err)
	}
	return records
}

// A takeover pass the kept lane's sweep reaches once its receive term is over, or once the lease's
// loss deadline has passed - the lease stepped down, or another pod may hold it - writes nothing:
// no copy on the role's kept lane, and the record as the stream held it. The control is the same
// sweep within a live term, which copies the message and writes the record on.
func TestATakeoverPassReachedAfterTheLeaseSteppedDownWritesNothing(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(context.Background())
	end()
	for _, tc := range []struct {
		name   string
		term   *relayTerm
		writes bool
	}{
		{name: "the lease stepped down: its loss deadline has passed", term: &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return 0 }}},
		{name: "the receive term ended", term: &relayTerm{ctx: ended, untilLoss: func() time.Duration { return time.Minute }}},
		{name: "control: a live term", term: &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return time.Minute }}, writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			eventID, stored := startTermTakeover(t, harness)
			relays := &sessionRelays{term: tc.term}
			cfg := keptSweepConfig(harness.config, relays)

			ctx, cancel := context.WithTimeout(context.Background(), roleKeepHandoverWindow)
			defer cancel()
			handOverSweptRole(ctx, cfg, termRole, []bus.StoredTakeoverRecord{stored}, nil, func() {})

			copies := copiesOf(storedEnvelopes(t, harness.client, bus.KeptRoleSubject(termRole)), eventID)
			records := termRecords(t, harness)
			if len(records) != 1 {
				t.Fatalf("the stream holds %d takeover records of %s after the sweep's pass, want 1", len(records), termRole)
			}
			after := records[0]
			if !tc.writes {
				if copies != 0 {
					t.Errorf("the role's kept lane holds %d copies of %s after a pass this pod's term no longer allows; want none", copies, eventID)
				}
				if after.Sequence != stored.Sequence || after.Record != stored.Record {
					t.Errorf("the takeover record is %+v at %d after a pass this pod's term no longer allows; want it as it stood, %+v at %d", after.Record, after.Sequence, stored.Record, stored.Sequence)
				}
				return
			}
			if copies != 1 {
				t.Errorf("the role's kept lane holds %d copies of %s after a pass within a live term; want 1", copies, eventID)
			}
			if after.Sequence == stored.Sequence || after.Record.Next == 0 {
				t.Errorf("the takeover record is %+v at %d after a pass within a live term; want it written on past %d", after.Record, after.Sequence, stored.Sequence)
			}
		})
	}
}

func TestALateTakeoverRecordWriteIsRefusedOverAWriteOrARemovalMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	newer := bus.TakeoverRecord{Role: termRole, Previous: termPrevious, ClaimedAt: 1, Next: 7}
	for _, tc := range []struct {
		name string
		late func(t *testing.T, harness listenerDeliveryHarness, stored bus.StoredTakeoverRecord)
		want *bus.TakeoverRecord
	}{
		{
			name: "another pass wrote the record",
			late: func(t *testing.T, harness listenerDeliveryHarness, stored bus.StoredTakeoverRecord) {
				if _, err := harness.client.WriteTakeoverRecordAt(context.Background(), stored, newer); err != nil {
					t.Errorf("another pass writes the record: %v", err)
				}
			},
			want: &newer,
		},
		{
			name: "the stream removed the record",
			late: func(t *testing.T, harness listenerDeliveryHarness, stored bus.StoredTakeoverRecord) {
				if err := harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: stored.Subject}); err != nil {
					t.Errorf("remove the record from the stream: %v", err)
				}
			},
		},
		{name: "control: nothing between the read and the write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			_, stored := startTermTakeover(t, harness)
			writes := 0
			setTakeoverFaults(t, harness.config, takeoverFaultSet{
				beforeRecordWrite: func(string, string, uint64, bool) {
					writes++
					if writes == 1 && tc.late != nil {
						tc.late(t, harness, stored)
					}
				},
			})

			ctx, cancel := context.WithTimeout(context.Background(), roleKeepHandoverWindow)
			defer cancel()
			result, err := runTakeoverPass(ctx, harness.config, stored)
			passed := result.record
			if writes == 0 {
				t.Fatal("the pass wrote no record, so nothing came between its read and its write")
			}
			records := termRecords(t, harness)
			if tc.late == nil {
				if err != nil {
					t.Fatalf("the pass with nothing between its read and its write answered %v; want its record written", err)
				}
				if len(records) != 1 || records[0].Sequence != passed.Sequence || records[0].Record != passed.Record {
					t.Fatalf("the stream holds %+v after the pass; want its record %+v at %d", records, passed.Record, passed.Sequence)
				}
				return
			}
			switch {
			case tc.want == nil && len(records) != 0:
				t.Errorf("the stream holds %+v after the late pass; want no record, as its removal left it", records)
			case tc.want != nil && (len(records) != 1 || records[0].Record != *tc.want):
				t.Errorf("the stream holds %+v after the late pass; want the newer body %+v", records, *tc.want)
			}
			if !errors.Is(err, bus.ErrTakeoverRecordMoved) {
				t.Errorf("the late pass answered %v; want %v", err, bus.ErrTakeoverRecordMoved)
			}
		})
	}
}

// A takeover copy the kept lane's sweep runs that the receive term ends while it is in flight stops
// the passes with one INFO line and no WARN: the copy's plain context error is the term's end
// (takeoverWriteContext), not a copy that failed, so runTakeoverPasses reports the term's end as it
// does for a pass started past the term. The reference returns the context error from the copy, so
// the pass logs a WARN "copy pass failed".
func TestATakeoverCopyCutByTheTermsEndLogsTheStopNotAFailure(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	eventID, stored := startTermTakeover(t, harness)

	relays := &sessionRelays{term: &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return time.Nanosecond }}}
	cfg := keptSweepConfig(harness.config, relays)

	ctx, cancel := context.WithTimeout(context.Background(), roleKeepHandoverWindow)
	defer cancel()
	handOverSweptRole(ctx, cfg, termRole, []bus.StoredTakeoverRecord{stored}, nil, func() {})

	if copies := copiesOf(storedEnvelopes(t, harness.client, bus.KeptRoleSubject(termRole)), eventID); copies != 0 {
		t.Errorf("the role's kept lane holds %d copies of %s after a copy the term cut; want none", copies, eventID)
	}
	logs := harness.logs.String()
	if !strings.Contains(logs, "listener takeover copy passes stopped") {
		t.Errorf("a copy the term cut logged no INFO that the passes stopped:\n%s", logs)
	}
	if strings.Contains(logs, "listener takeover copy pass failed") {
		t.Errorf("a copy the term cut logged a WARN that a copy pass failed; want the term's end reported:\n%s", logs)
	}
}
