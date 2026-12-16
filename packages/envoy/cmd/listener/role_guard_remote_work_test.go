// The kept-role sweep and the claim route's handover make their reads of the bus holding no guard of
// the role's, and what such a read found authorizes nothing once the guard is taken.

package main

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// handedCount is how many forwards of the copy whose dedupe key is key the holder was handed.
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

// takenFrom stores a message to the role on previous's own subject, which previous did not read,
// and a takeover record of the role from previous that a pass copies it from, and returns the
// message with the sequence the stream stored it at.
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

// The sweep reads a role's lane heads holding no guard of the role's (sweepKeptRoleLanes): while
// its read of the default lane's head waits for its answer, another handover of the role takes the
// guard at once; once the read answers, the sweep takes the guard and hands both lanes over to the
// role's holder. The proxy holds back that read (testnats.Proxy.Withhold) on a connection that stays
// up, so the read waits for as long as the row chooses; the row takes the guard without waiting for
// it (roleKeepGuards.tryHold), gives it back, and lets the read go.
//
// On main the sweep takes the role's guard before it reads the lane heads, and the row fails at its
// take of the guard.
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

// A handover the sweep starts from a lane-head read another handover has since made stale - the
// copy the read found left, handed over before the sweep took the role's guard - hands that copy
// over no second time (handOverSweptRole): what the sweep's read found authorizes nothing under
// the guard, since the handover reads the lane's head again and claims each copy through the lane's
// drain cursor (keptLaneHandover.pass). The row makes the sweep's read of the lane
// (laneHasCopiesLeft), which finds the kept copy left; lets another handover of the role hand the
// copy over (drainKeptRole); and then starts the sweep's handover from what the read found, under
// the guard taken as the sweep takes it (roleKeepGuards.tryHold). The other handover keeps its
// record of what it forwarded in caches of its own (dedupeCache, attemptCache), as a listener's
// handover that is not this one does, so only the lane's cursor can tell the sweep's handover the
// copy is handed over. The holder must have been handed the copy once.
//
// The control is the same stale start after the lane's drain cursor is written back to before the
// copy, as a cursor that kept no record of the other handover's forward would read: the sweep's
// handover then hands the copy over again, and the row's count of forwards reads two.
func TestASweepHandoverStartedFromAStaleLaneHeadHandsNoCopyOverAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// writtenBack writes the lane's drain cursor back to before the copy once the other
		// handover has handed it over: the control.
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
			if !laneHasCopiesLeft(ctx, rig.cfg, lane, []walkedKeptCopy{{seq: kept.sequence}}, &keptSweepHold{}) {
				t.Fatalf("control: the sweep's read of the lane found no copy left past its cursor; the listener log says why:\n%s", rig.harness.logs.String())
			}
			other := rig.cfg
			other.dedupeCache, other.attemptCache = dedupe.New(10*time.Minute), dedupe.New(5*time.Minute)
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

// The claim route's handover of a role it granted (runTakenRoleDrain) reads the role's takeover
// records holding no guard of the role's: while that read waits for its answer, another handover of
// the role takes the guard at once. Once the read answers, the handover runs the record's pass,
// which copies the message the previous holder did not read to the role's kept lane, then takes the
// guard and hands the lane to the role's holder. The proxy holds back the read's STREAM.INFO, the
// one naming the role's takeover records (testnats.Proxy.Withhold), on a connection that stays up;
// the row takes the guard without waiting for it (roleKeepGuards.tryHold), gives it back, and lets
// the read go.
//
// On main the handover takes the role's guard before it reads the records, and the row fails at its
// take of the guard.
func TestTheClaimHandoverReadsTheTakeoverRecordsHoldingNoGuard(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newSweptGuardRig(t, proxy.URL(), "guard-free-records", "ses_guard_free_records")
	taken, seq := rig.takenFrom(t, "ses_guard_free_records_previous")
	// encoding/json writes the filter's ">" as \u003e, so the match stops before it.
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
	rig.requireHanded(t, takenFrameDedupeKey(taken.DedupeKey, seq))
}

// A pass the claim route's handover runs (runTakenRoleDrain) holds no guard of the role's, and one
// made from a takeover record another pass wrote after this one read it writes nothing over that
// write (writeTakeoverRecord): the guard is free as the pass is about to write, the other pass's
// write stays the record's, and the role's holder is handed the previous holder's unread message
// once, by the walk the handover makes under the guard afterwards. The row writes the record as
// another listener's pass would, from the fault seam that runs as the handover's pass is about to
// write it (takeoverFaultSet.beforeRecordWrite), and takes the guard there without waiting for it
// (roleKeepGuards.tryHold).
//
// On main the pass runs under the role's guard, and the row fails at its check of the guard. The
// refusal of the late write holds on main too: it is the record's compare-and-swap, which this row
// keeps as the control of a pass that holds no guard.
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
	if n := rig.handedCount(takenFrameDedupeKey(taken.DedupeKey, seq)); n != 1 {
		t.Fatalf("the holder was handed the previous holder's unread message %d times, want once; the listener log says why:\n%s", n, rig.harness.logs.String())
	}
}
