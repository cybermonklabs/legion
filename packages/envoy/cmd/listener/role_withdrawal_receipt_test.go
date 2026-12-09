package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runForeignWithdrawalReceipt(t *testing.T) {
	t.Helper()
	t.Run("RD3", func(t *testing.T) {
		t.Run("foreign-arbitration-record", func(t *testing.T) {
			rig := newCrashRig(t)
			const holder, role = "ses_foreign_arbitration", "foreign-arbitration"
			rig.gone(holder)
			item, original := indexOriginal(t, rig.harness.client, holder, role)
			key := item.DedupeKey[len(contracts.RoleForwardDedupePrefix):]
			foreign := item
			foreign.DedupeKey = "another-logical-key"
			if _, err := rig.cfg().client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject(role), foreign, takenFrameMsgID(key, role, original.Sequence)); err != nil {
				t.Fatal(err)
			}
			if err := publishTakeover(testwait.Context(t), rig.cfg(), role, holder); err != nil {
				t.Fatal(err)
			}
			records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
			if err != nil || len(records) != 1 {
				t.Fatalf("takeover records: %+v %v", records, err)
			}
			result, err := runTakeoverPass(testwait.Context(t), rig.cfg(), records[0])
			if err == nil || result.record.Record.Next > original.Sequence {
				t.Errorf("foreign arbitration record advanced the takeover cursor: next=%d original=%d err=%v", result.record.Record.Next, original.Sequence, err)
			}
			stand := rig.relayed(holder, answerDone)
			if got := framesOf(rig.throughMarker(stand, holder), item.PayloadSummary); len(got) != 0 {
				t.Errorf("foreign arbitration record delivered the original: %v", frameEvents(got))
			}
			info := testwait.Until(t, "the real relay to process the marker acknowledgement", func() (uint64, bool) {
				state, err := rig.consumers.Info(testwait.Context(t), holder)
				if err != nil {
					t.Fatal(err)
				}
				return state.AckFloor.Stream, state.NumAckPending <= 1
			})
			if info >= original.Sequence {
				t.Fatalf("foreign arbitration record advanced the original consumer floor: floor=%d original=%d", info, original.Sequence)
			}
		})
	})
}
