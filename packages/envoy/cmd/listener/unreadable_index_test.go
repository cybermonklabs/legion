package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeptRoleDrainForwardsWhileTheIndexEndCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cursor bool
	}{
		{name: "the index end is the sweep record"},
		{name: "the index end is another role's cursor", cursor: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
			forwards := make(chan string, 8)
			cfg := harness.config
			cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
				forwards <- item.EventID
				return nil
			})
			cfg = wireTestRoleForwarder(t, cfg)
			ctx := testwait.Context(t)
			role := "unread-index-role-" + id.New()
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-index."+id.New())
			kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatalf("keep a copy on role %s's lane: %v", role, err)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if row.cursor {
				data, err := json.Marshal(bus.KeptRoleCursor{})
				if err != nil {
					t.Fatalf("encode another role's cursor: %v", err)
				}
				if _, err := harness.client.JS().Publish(bus.KeptRoleCursorSubject("unread-index-other-"+id.New()), data, natsgo.Context(ctx)); err != nil {
					t.Fatalf("store another role's cursor: %v", err)
				}
			}
			sweepAgain(t, cfg, sweep)
			newest, err := harness.client.LastStoredSequence(ctx, bus.KeptTopicPrefix+">")
			if err != nil || newest != sweep.through || newest == kept.sequence {
				t.Fatalf("the newest kept message is %d (%v) and the sweep's index ends at %d; want the index to end at the newest kept message, past the copy at %d", newest, err, sweep.through, kept.sequence)
			}
			claimRoleWith(t, harness, "ses_unread_index_holder", role, liveRoleActEntry)
			reads.FailSequence(sweep.through, -1)
			ended := startDrain(ctx, cfg, role, time.Now)
			if forwarded := testwait.Receive(t, "the copy's forward while the index end cannot be read", forwards); forwarded != item.EventID {
				t.Fatalf("the drain forwarded event %s, want %s", forwarded, item.EventID)
			}
			if err := testwait.Receive(t, "the drain's end", ended); err != nil {
				t.Fatalf("the drain ended with %v while only the index end at %d was unreadable", err, sweep.through)
			}
			if !unreadAt(reads, sweep.through) {
				t.Errorf("the drain never read the index end at %d, so it did not meet the fault:\n%s", sweep.through, harness.logs.String())
			}
		})
	}
}

func unreadAt(reads *bustest.UnreadableReads, seq uint64) bool {
	for _, read := range reads.Reads() {
		if read.Kind == bustest.SequenceRead && read.Seq == seq && read.Unread {
			return true
		}
	}
	return false
}

func TestADrainWhoseIndexCannotBeReadGivesUpNoReadableCopyTheIndexNamesBelowTheFloor(t *testing.T) {
	t.Parallel()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	forwards := make(chan string, 8)
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- item.EventID
		return nil
	})
	cfg = wireTestRoleForwarder(t, cfg)
	ctx := testwait.Context(t)
	role := "unread-index-floor-" + id.New()
	lane := keptLane{role: role}
	const holder = "ses_unread_index_floor_holder"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-index-floor."+id.New())
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	time.Sleep(2 * time.Second)
	later := role + "-later"
	if _, err := keepRoleMessage(cfg, later, listenerTestEnvelope(contracts.RoleTopicPrefix+later, "unread-index-floor-later."+id.New()), bus.Keep{}); err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", later, err)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	cfg.keptFloorAge = time.Second
	sweepAgain(t, cfg, sweep)
	stream, _, _, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		t.Fatalf("read the stream's position: %v", err)
	}
	floor, cached := cfg.keptIndex.cachedFloor(stream, time.Now())
	if !cached || floor.seq <= kept.sequence {
		t.Fatalf("the floor the last pass read is %+v (kept %v), want it past role %s's copy at %d", floor, cached, role, kept.sequence)
	}
	index := cfg.keptIndex.view(lane)
	if !index.ready || !slices.Contains(index.copies, kept.sequence) {
		t.Fatalf("the index of role %s's lane is %+v, want a ready index that names the copy at %d", role, index, kept.sequence)
	}
	record, err := harness.client.LastStoredSequence(ctx, bus.KeptSweepSubject)
	if err != nil || record == 0 {
		t.Fatalf("read the sweep's record: %d, %v", record, err)
	}
	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	walk := func() (roleKeepDrainResult, error) {
		t.Helper()
		head, err := readKeptLaneHead(ctx, harness.client, lane)
		if err != nil {
			t.Fatalf("read role %s's lane head: %v", role, err)
		}
		return walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
	}
	requireNoFloorNotice := func(when string) {
		t.Helper()
		for _, notice := range givenUpNoticesOf(t, harness.client, role) {
			if notice.Reason == bus.KeptGivenUpBelowFloor {
				t.Fatalf("%s role %s's lane holds the given-up notice %+v; want none: the index names the copy at %d, which the stream still reads", when, role, notice, kept.sequence)
			}
		}
	}

	reads.FailSequence(index.through, -1)
	reads.FailSequence(record, -1)
	result, err := walk()
	t.Logf("the walk while the index end at %d and the record at %d could not be read ended %v, forwarded %d (%v)", index.through, record, result.end, result.forwarded, err)
	if !unreadAt(reads, index.through) || !unreadAt(reads, record) {
		t.Fatalf("the walk did not read both the index end at %d and the record at %d, so it did not meet the fault:\n%s", index.through, record, harness.logs.String())
	}
	requireNoFloorNotice("after the walk that could not read the index,")
	delivered := len(forwards)
	if cursor, err := harness.client.ReadKeptRoleCursor(ctx, role); err != nil || delivered == 0 && cursor.Cursor.Kept >= kept.sequence {
		t.Fatalf("role %s's cursor after the walk = %+v, %v, with %d forwards; want the copy at %d forwarded or left for a later walk", role, cursor, err, delivered, kept.sequence)
	}

	reads.Heal()
	if delivered == 0 {
		if result, err := walk(); err != nil || result.forwarded != 1 {
			t.Fatalf("the walk once the index reads again forwarded %d (%v), want the copy at %d", result.forwarded, err, kept.sequence)
		}
	}
	if forwarded := testwait.Receive(t, "the copy's forward", forwards); forwarded != item.EventID {
		t.Fatalf("the walks forwarded event %s, want %s", forwarded, item.EventID)
	}
	requireNoFloorNotice("after the walks,")
	if cursor, err := harness.client.ReadKeptRoleCursor(ctx, role); err != nil || cursor.Cursor.Kept < kept.sequence {
		t.Fatalf("role %s's cursor after the walks = %+v, %v; want it past the copy at %d", role, cursor, err, kept.sequence)
	}
}

// TestADrainWhoseIndexCannotBeReadGivesUpNoReadableCopyAboveTheStreamsFirst keeps a copy on a role's
// lane, which has no cursor, has passes index it, and then removes every message below a filler
// stored just before the copy, as age removes them, so the stream's first sequence lies past the
// lane's cursor and below the copy. With the read floor past every message and both reads that
// validate the index unreadable, a drain may give up only the stretch below the stream's first
// sequence: the copy the index named is still in the stream, so it must lie in no given-up notice,
// and once the index reads again a walk forwards it.
func TestADrainWhoseIndexCannotBeReadGivesUpNoReadableCopyAboveTheStreamsFirst(t *testing.T) {
	t.Parallel()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	forwards := make(chan string, 8)
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- item.EventID
		return nil
	})
	cfg = wireTestRoleForwarder(t, cfg)
	ctx := testwait.Context(t)
	role := "unread-index-base-" + id.New()
	lane := keptLane{role: role}
	const holder = "ses_unread_index_base_holder"
	for range 2 {
		if _, err := harness.client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	filler, err := harness.client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("store the filler message below the copy: %v", err)
	}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-index-base."+id.New())
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	later := role + "-later"
	if _, err := keepRoleMessage(cfg, later, listenerTestEnvelope(contracts.RoleTopicPrefix+later, "unread-index-base-later."+id.New()), bus.Keep{}); err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", later, err)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	if err := harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: filler.Sequence}, natsgo.Context(ctx)); err != nil {
		t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", filler.Sequence, err)
	}
	_, first, _, err := cfg.client.StreamPosition(ctx)
	if err != nil || first != filler.Sequence || first <= 1 || first >= kept.sequence {
		t.Fatalf("UNKNOWN: the stream's first sequence is %d (%v), want %d, past the lane's cursor at 0 and below the copy at %d", first, err, filler.Sequence, kept.sequence)
	}
	index := cfg.keptIndex.view(lane)
	if !index.ready || !slices.Contains(index.copies, kept.sequence) || index.through <= kept.sequence {
		t.Fatalf("UNKNOWN: the index of role %s's lane is %+v, want a ready index that names the copy at %d and ends past it", role, index, kept.sequence)
	}
	record, err := harness.client.LastStoredSequence(ctx, bus.KeptSweepSubject)
	if err != nil || record == 0 {
		t.Fatalf("read the sweep's record: %d, %v", record, err)
	}
	cfg.keptFloorBytes = 1
	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	walk := func() (roleKeepDrainResult, error) {
		t.Helper()
		head, err := readKeptLaneHead(ctx, harness.client, lane)
		if err != nil {
			t.Fatalf("read role %s's lane head: %v", role, err)
		}
		return walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
	}
	requireNoNoticeOfTheCopy := func(when string) {
		t.Helper()
		for _, notice := range givenUpNoticesOf(t, harness.client, role) {
			if notice.From <= kept.sequence && kept.sequence <= notice.Through {
				t.Fatalf("%s role %s's lane holds the given-up notice %+v; want none that covers the copy at %d, which the stream still holds above its first sequence %d", when, role, notice, kept.sequence, first)
			}
		}
	}

	reads.FailSequence(index.through, -1)
	reads.FailSequence(record, -1)
	result, err := walk()
	t.Logf("the walk while the index end at %d and the record at %d could not be read ended %v, forwarded %d (%v)", index.through, record, result.end, result.forwarded, err)
	if !unreadAt(reads, index.through) || !unreadAt(reads, record) {
		t.Fatalf("the walk did not read both the index end at %d and the record at %d, so it did not meet the fault:\n%s", index.through, record, harness.logs.String())
	}
	requireNoNoticeOfTheCopy("after the walk that could not read the index,")
	delivered := len(forwards)
	if cursor, err := harness.client.ReadKeptRoleCursor(ctx, role); err != nil || delivered == 0 && cursor.Cursor.Kept >= kept.sequence {
		t.Fatalf("role %s's cursor after the walk = %+v, %v, with %d forwards; want the copy at %d forwarded or left for a later walk", role, cursor, err, delivered, kept.sequence)
	}

	reads.Heal()
	if delivered == 0 {
		if result, err := walk(); err != nil || result.forwarded != 1 {
			t.Fatalf("the walk once the index reads again forwarded %d (%v), want the copy at %d", result.forwarded, err, kept.sequence)
		}
	}
	if forwarded := testwait.Receive(t, "the copy's forward", forwards); forwarded != item.EventID {
		t.Fatalf("the walks forwarded event %s, want %s", forwarded, item.EventID)
	}
	requireNoNoticeOfTheCopy("after the walks,")
}

// TestADuplicateKeepOfAnOlderCopyItCannotReadStoresASecondCopyAndOneListenerForwardsOne repeats one
// envelope in one listener while its older kept copy cannot be read: the repeat stores a second copy,
// a duplicate and not a loss, and the drain passes both. The holder's subject gets one forward
// because this listener's key caches (dedupeCache, attemptCache) know the first forward; the test
// does not show the stream's duplicate window suppressing the second.
func TestADuplicateKeepOfAnOlderCopyItCannotReadStoresASecondCopyAndOneListenerForwardsOne(t *testing.T) {
	t.Parallel()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	cfg := wireTestRoleForwarder(t, harness.config)
	ctx := testwait.Context(t)
	role := "unread-older-role-" + id.New()
	const holder = "ses_unread_older_holder"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-older."+id.New())
	first, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the first copy on role %s's lane: %v", role, err)
	}
	later := role + "-later"
	if _, err := keepRoleMessage(cfg, later, listenerTestEnvelope(contracts.RoleTopicPrefix+later, "unread-older-later."+id.New()), bus.Keep{}); err != nil {
		t.Fatalf("keep a later copy on role %s's lane: %v", later, err)
	}
	reads.FailSequence(first.sequence, -1)
	second, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil || second.repeat || second.sequence <= first.sequence {
		t.Fatalf("the duplicate keep of a send whose older copy at %d cannot be read = %+v, %v; want a second copy, a duplicate and not a loss", first.sequence, second, err)
	}
	if !unreadAt(reads, first.sequence) {
		t.Fatalf("the duplicate keep never read the older copy at %d, so it did not meet the fault", first.sequence)
	}
	if copies := copiesOf(storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != 2 {
		t.Fatalf("role %s's lane holds %d copies of event %s; want the older copy and the second one", role, copies, item.EventID)
	}

	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
		t.Fatalf("drain role %s while its older copy cannot be read by sequence: %v", role, err)
	}
	cursor, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil || cursor.Cursor.Kept < second.sequence {
		t.Fatalf("role %s's cursor after the drain = %+v, %v; want it past both copies, at or after %d", role, cursor, err, second.sequence)
	}
	delivered := 0
	for _, subject := range contracts.TopicForms(contracts.LegacyAgentSubject(holder)) {
		delivered += copiesOf(storedEnvelopes(t, harness.client, subject), item.EventID)
	}
	if delivered != 1 {
		t.Fatalf("holder %s's subject holds %d copies of event %s; want 1: this listener's key caches know the first forward when the drain reaches the second copy",
			holder, delivered, item.EventID)
	}

	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	stream, _, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		t.Fatalf("read the stream's position: %v", err)
	}
	if index, err := keptLaneView(ctx, cfg, keptLane{role: role}, stream, last); err != nil || !index.ready || index.unread != nil {
		t.Fatalf("role %s's index after the duplicate = %+v, %v; want a ready index the listener reads while the older copy still cannot be read", role, index, err)
	}
}

func TestASweepPassThatCannotReadItsStateStillRunsPendingHandovers(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"the recorded state", "the kept end", "the read floor"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			reads, harness, requirePending := newPendingSweepRig(t)
			ctx := testwait.Context(t)
			copyRole := "c-sweep-copy-" + id.New()
			if _, err := keepRoleMessage(harness.config, copyRole, listenerTestEnvelope(contracts.RoleTopicPrefix+copyRole, "sweep-copy."+id.New()), bus.Keep{}); err != nil {
				t.Fatalf("keep a copy on role %s's lane: %v", copyRole, err)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, harness.config, sweep)
			requirePending(2)
			faulted := func(read bustest.StoredRead) bool { return false }
			switch row {
			case "the recorded state":
				record, err := harness.client.LastStoredSequence(ctx, bus.KeptSweepSubject)
				if err != nil || record == 0 {
					t.Fatalf("read the sweep's record: %d, %v", record, err)
				}
				reads.FailSequence(record, -1)
				faulted = func(read bustest.StoredRead) bool { return read.Kind == bustest.SequenceRead && read.Seq == record }
				sweep = newKeptRoleSweep()
			case "the kept end":
				end, err := harness.client.LastStoredSequence(ctx, bus.KeptTopicPrefix+">")
				if err != nil || end == sweep.through {
					t.Fatalf("the newest kept message is %d (%v); want one past the sweep's mark at %d", end, err, sweep.through)
				}
				reads.FailSequence(end, -1)
				faulted = func(read bustest.StoredRead) bool { return read.Kind == bustest.SequenceRead && read.Seq == end }
			case "the read floor":
				reads.Fail(bustest.StartRead, "", -1)
				faulted = func(read bustest.StoredRead) bool { return read.Kind == bustest.StartRead }
			}
			before := len(reads.Reads())
			sweepAgain(t, harness.config, sweep)
			met := false
			for _, read := range reads.Reads()[before:] {
				met = met || read.Unread && faulted(read)
			}
			if !met {
				t.Fatalf("the pass never met the fault on %s", row)
			}
			requirePending(3)
		})
	}
}

func newPendingSweepRig(t *testing.T) (*bustest.UnreadableReads, listenerDeliveryHarness, func(int)) {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
	harness.config.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	countHandoversPending(&harness.config, harness.metrics)
	ctx := testwait.Context(t)
	const pendingRole, previous, successor = "b-pending-sweep", "ses_sweep_pending", "ses_sweep_successor"
	now := time.Now()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+pendingRole, "pending-sweep."+id.New())
	if _, err := harness.client.JS().Publish(contracts.LegacyAgentSubject(previous), marshalListenerEnvelope(t, item), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store the pending handover's unread mail: %v", err)
	}
	if err := harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(pendingRole, previous, successor),
		bus.TakeoverRecord{Role: pendingRole, Previous: previous, ClaimedAt: now.UnixMilli()}); err != nil {
		t.Fatalf("store the pending handover: %v", err)
	}
	pending, err := harness.client.TakeoverRecords(ctx, pendingRole)
	if err != nil || len(pending) != 1 {
		t.Fatalf("read the pending handover: %v, %v", pending, err)
	}
	if _, err := runTakeoverPasses(ctx, harness.config, pending); err != nil {
		t.Fatalf("run the pending handover before the sweep: %v", err)
	}
	requirePending := func(want int) {
		t.Helper()
		found := 0
		for _, line := range handoverPendingRecords(t, harness.logs.String()) {
			if line.Role == pendingRole {
				found++
			}
		}
		if found != want || handoversPendingOn(t, harness) != int64(want) {
			t.Fatalf("role %s's pending handover has %d recurring ERROR events and counter %d; want %d of each:\n%s",
				pendingRole, found, handoversPendingOn(t, harness), want, harness.logs.String())
		}
	}
	requirePending(1)
	return reads, harness, requirePending
}
