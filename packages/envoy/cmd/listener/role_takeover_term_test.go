package main

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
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
