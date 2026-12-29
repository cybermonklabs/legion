package main

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (r *sweptGuardRig) handedCount(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, forwarded := range r.handed {
		if forwarded == roleForwardDedupePrefix+key {
			n++
		}
	}
	return n
}

func (r *sweptGuardRig) takenFrom(t *testing.T, previous string) (contracts.Envelope, uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	taken := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, r.role+"-taken")
	ack, err := r.client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), taken, "")
	if err != nil {
		t.Fatalf("store the previous holder's message: %v", err)
	}
	record := bus.TakeoverRecord{Role: r.role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: ack.Sequence}
	if err := r.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(r.role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	return taken, ack.Sequence
}

func TestTheSweepReadsARolesLaneHeadsHoldingNoGuard(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newSweptGuardRig(t, proxy.URL(), "guard-free-sweep-read", "ses_guard_free_sweep_read")
	first := rig.keep(t, bus.Keep{}, "default")
	second := rig.keep(t, bus.Keep{For: 30 * time.Minute}, "30m")
	head := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"last_by_subj":"`+bus.KeptRoleSubject(rig.role)+`"`)
	t.Cleanup(head.Release)
	ctx := testwait.Context(t)
	sweep := newKeptRoleSweep()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		sweepPassEnded(ctx, rig.cfg, sweep)
	}()
	testwait.Receive(t, "the proxy to hold back the sweep's read of the default lane's head", head.Held())
	release, free := rig.cfg.roleKeepDrains.tryHold(rig.role)
	if free {
		release()
	}
	head.Release()
	testwait.Receive(t, "the sweep's pass and the handover it started to end", passed)
	if !free {
		t.Fatal("the role's guard was held while the sweep's read of the default lane's head waited for its answer: the sweep reads the lane heads under the guard")
	}
	rig.requireHanded(t, first.DedupeKey, second.DedupeKey)
}

func TestASweepHandoverStartedFromAStaleLaneHeadHandsNoCopyOverAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		writtenBack bool
		want        int
	}{
		{name: "after_another_handover", want: 1},
		{name: "control_cursor_written_back", writtenBack: true, want: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSweptGuardRig(t, testnats.URL(t), "stale-sweep-head-"+row.name, "ses_stale_sweep_head_"+row.name)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, rig.role+"-kept")
			kept, err := keepRoleMessage(rig.cfg, rig.role, item, bus.Keep{})
			if err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", rig.harness.logs.String())
			}
			ctx := testwait.Context(t)
			lane := keptLane{role: rig.role}
			if !laneHasCopiesLeft(ctx, rig.cfg, lane, []walkedKeptCopy{{KeptPosition: bus.KeptPosition{Sequence: kept.sequence}}}, &keptSweepHold{}) {
				t.Fatalf("control: the sweep's read of the lane found no copy left past its cursor; the listener log says why:\n%s", rig.harness.logs.String())
			}
			other := rig.cfg
			other.dedupeCache, other.attemptCache = dedupe.New[bus.MsgKey](10*time.Minute), dedupe.New[bus.MsgKey](5*time.Minute)
			t.Cleanup(other.dedupeCache.Stop)
			t.Cleanup(other.attemptCache.Stop)
			if err := drainKeptRole(ctx, other, rig.role, other.now); err != nil {
				t.Fatalf("the other handover of the role: %v", err)
			}
			if n := rig.handedCount(item.DedupeKey); n != 1 {
				t.Fatalf("control: the other handover handed the copy over %d times, want once", n)
			}
			if row.writtenBack {
				cursor, err := rig.client.ReadKeptRoleCursor(ctx, rig.role)
				if err != nil {
					t.Fatalf("read the lane's drain cursor: %v", err)
				}
				body, err := json.Marshal(bus.KeptRoleCursor{Kept: kept.sequence - 1})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(rig.role), body, cursor.Sequence); err != nil {
					t.Fatalf("write the lane's drain cursor back to before the copy: %v", err)
				}
			}
			release, held := rig.cfg.roleKeepDrains.tryHold(rig.role)
			if !held {
				t.Fatal("control: the role's guard was held once the other handover had ended")
			}
			handOverSweptRole(ctx, rig.cfg, rig.role, nil, []keptLane{lane}, release)
			if n := rig.handedCount(item.DedupeKey); n != row.want {
				t.Fatalf("the holder was handed the copy %d times once the sweep's handover ended, want %d; the listener log says why:\n%s", n, row.want, rig.harness.logs.String())
			}
		})
	}
}

func TestTheClaimHandoverReadsTheTakeoverRecordsHoldingNoGuard(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newSweptGuardRig(t, proxy.URL(), "guard-free-records", "ses_guard_free_records")
	taken, seq := rig.takenFrom(t, "ses_guard_free_records_previous")
	read := proxy.Withhold("$JS.API.STREAM.INFO."+bus.Stream, `"subjects_filter":"`+bus.TakeoverSubjectPrefix+rig.role+`.`)
	t.Cleanup(read.Release)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runTakenRoleDrain(testwait.Context(t), rig.cfg, rig.role)
	}()
	testwait.Receive(t, "the proxy to hold back the handover's read of the role's takeover records", read.Held())
	release, free := rig.cfg.roleKeepDrains.tryHold(rig.role)
	if free {
		release()
	}
	read.Release()
	testwait.Receive(t, "the claim route's handover to end", ended)
	if !free {
		t.Fatal("the role's guard was held while the claim route's handover read the role's takeover records: the handover reads them under the guard")
	}
	rig.requireHanded(t, takenFrameDedupeKey(taken.DedupeKey, taken.Source, seq))
}

func TestAClaimHandoverPassMadeFromAMovedRecordWritesNothingOverIt(t *testing.T) {
	t.Parallel()
	rig := newSweptGuardRig(t, testnats.URL(t), "moved-record", "ses_moved_record")
	const previous = "ses_moved_record_previous"
	taken, seq := rig.takenFrom(t, previous)
	ctx := testwait.Context(t)
	var (
		seamRan, guardFree atomic.Bool
		movedAt            atomic.Uint64
		moveErr            atomic.Pointer[error]
	)
	setTakeoverFaults(t, rig.cfg, takeoverFaultSet{beforeRecordWrite: func(role, from string, next uint64, _ bool) {
		if role != rig.role || from != previous || !seamRan.CompareAndSwap(false, true) {
			return
		}
		if release, free := rig.cfg.roleKeepDrains.tryHold(role); free {
			guardFree.Store(true)
			release()
		}
		records, err := rig.client.TakeoverRecords(ctx, role)
		if err == nil && len(records) == 1 {
			moved := records[0].Record
			moved.Next = next
			var at uint64
			if at, err = rig.client.WriteTakeoverRecordAt(ctx, records[0], moved); err == nil {
				movedAt.Store(at)
			}
		} else if err == nil {
			err = fmt.Errorf("the role's takeover records read %d record(s), want one", len(records))
		}
		if err != nil {
			moveErr.Store(&err)
		}
	}})
	runTakenRoleDrain(ctx, rig.cfg, rig.role)
	if !seamRan.Load() {
		t.Fatalf("control: the handover's pass wrote no record, so the row moved none; the listener log says why:\n%s", rig.harness.logs.String())
	}
	if err := moveErr.Load(); err != nil {
		t.Fatalf("control: the row could not write the record as another pass: %v", *err)
	}
	if !guardFree.Load() {
		t.Fatal("the role's guard was held as the claim route's handover's pass was about to write its record: the pass runs under the guard")
	}
	records, err := rig.client.TakeoverRecords(ctx, rig.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record back: got %v, %v; want one record", records, err)
	}
	if got, want := records[0].Sequence, movedAt.Load(); got != want {
		t.Fatalf("the takeover record is the write stored at %d, want the other pass's at %d: the pass made from the record before it wrote over it", got, want)
	}
	if n := rig.handedCount(takenFrameDedupeKey(taken.DedupeKey, taken.Source, seq)); n != 1 {
		t.Fatalf("the holder was handed the previous holder's unread message %d times, want once; the listener log says why:\n%s", n, rig.harness.logs.String())
	}
}
