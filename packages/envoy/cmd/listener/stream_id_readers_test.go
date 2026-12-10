package main

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// snapshotUnder is a snapshot of the notification stream taken now on client, whose restore
// carries the stream identity streamID (bus.StreamIDMetadataKey), as `envoy-infra store restore`
// restores a stream under a new identity with no update after it.
func snapshotUnder(t *testing.T, client *bus.Client, streamID string) testnats.StreamSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snap, err := testnats.SnapshotStream(ctx, client.Conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if snap, err = snap.WithMetadata(bus.StreamIDMetadataKey, streamID); err != nil {
		t.Fatal(err)
	}
	return snap
}

// stampNewEpoch stamps streamID on the notification stream in place, as `envoy-infra store
// new-epoch` does after a lossy quorum recovery: one update of the stream's own configuration with
// a new StreamIDMetadataKey, which keeps every message and every consumer.
func stampNewEpoch(t *testing.T, client *bus.Client, streamID string) {
	t.Helper()
	js := client.JS()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	config := info.Config
	config.Metadata = maps.Clone(info.Config.Metadata)
	config.Metadata[bus.StreamIDMetadataKey] = streamID
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("stamp the new stream id %s: %v", streamID, err)
	}
}

// frameStreamID is the stream identity a frame names (relayHeaderStreamID).
func frameStreamID(frame relayedFrame) string {
	return frame.msg.Header.Get(relayHeaderStreamID)
}

// After a restore (`envoy-infra store restore`), whose restored stream carries a new stream id and
// none of the session's consumer, every frame the relay sends the session names the restored
// stream's id: the session's next registration, which asks to resume on the stream before, is
// answered a gap, and the frames of the restored stream, its earlier message again and a marker
// stored after the restore, each carry the new id. The frame before the restore is the control: it
// carries the id the stream had. It fails when a relay sends a frame of the restored stream under
// the id its earlier start read.
func TestTheRelayFrameAfterARestoreCarriesTheNewStreamID(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_relay_after_restore"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before := rig.streamID(t)
	item, seq := rig.storeEvent(t, agent)
	first := standIn.receive(t, 1)[0]
	if first.item.EventID != item.EventID || frameStreamID(first) != before {
		t.Fatalf("the frame before the restore is event %q under stream id %q, want %q under %q", first.item.EventID, frameStreamID(first), item.EventID, before)
	}
	awaitAcked(t, rig.consumers, sessionID, seq)

	restored := "restored-" + id.New()
	restoreNotificationStream(t, rig.harness.client, snapshotUnder(t, rig.harness.client, restored))
	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", before, seq))
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Fatalf("the registration resuming on stream %s after the restore was answered %s, want gap true", before, answer.raw)
	}
	marker, _ := rig.storeEvent(t, agent)
	for {
		frame := testwait.Receive(t, "the frames after the restore, through the marker", standIn.frames)
		if got := frameStreamID(frame); got != restored {
			t.Fatalf("a frame after the restore (seq %d, event %q) names stream id %q, want the restored stream's %q", frame.seq, frame.item.EventID, got, restored)
		}
		if frame.item.EventID == marker.EventID {
			return
		}
	}
}

// After a new epoch (`envoy-infra store new-epoch`), which stamps a new stream id in place and keeps
// the session's consumer, so nothing restarts the session's relay, the relay's next frame once
// relayIdentityEvery has passed on its clock names the new id: the relay reads the stream's
// identity again (sessionRelays.streamReplaced) and restarts at the ack floor under it. A session
// whose resume point names the old id is then told of the gap by the frame itself, as the
// plugins' consumer delivery tells one (packages/envoy-client, "a relay frame with another stream
// id is reported as a gap"). The control reads the identity again only once an hour: its frame
// still names the id the relay's start read. It fails when a running relay sends every frame
// under the id its start read.
func TestTheRelayFrameAfterANewEpochCarriesTheNewStreamID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		identityEvery time.Duration
		wantNew       bool
	}{
		{name: "the relay's own interval", identityEvery: relayIdentityEvery, wantNew: true},
		{name: "control: an identity read once an hour", identityEvery: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			fake := clocktest.New(time.Unix(0, 0))
			rig.relays.clock = fake
			rig.relays.identityEvery = tc.identityEvery
			rig.relays.setOwned(true)
			const sessionID = "ses_relay_after_new_epoch"
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			before := rig.streamID(t)
			item, seq := rig.storeEvent(t, agent)
			first := standIn.receive(t, 1)[0]
			if first.item.EventID != item.EventID || frameStreamID(first) != before {
				t.Fatalf("the frame before the new epoch is event %q under stream id %q, want %q under %q", first.item.EventID, frameStreamID(first), item.EventID, before)
			}
			awaitAcked(t, rig.consumers, sessionID, seq)

			epoch := "new-epoch-" + id.New()
			stampNewEpoch(t, rig.harness.client, epoch)
			fake.Advance(relayIdentityEvery)
			marker, _ := rig.storeEvent(t, agent)
			frame := standIn.noneBefore(t, marker)

			want := before
			if tc.wantNew {
				want = epoch
			}
			if got := frameStreamID(frame); got != want {
				t.Fatalf("the frame after the new epoch names stream id %q, want %q (before %q, the new epoch %q)", got, want, before, epoch)
			}
		})
	}
}

// After a restore under a new stream id, which brings back the messages at their sequences, the
// next pass of the role keep sweep reads the restored stream's id and walks the kept copies from
// the first again (keptRoleSweep.begin): a restore from a snapshot taken after a pass keeps the
// message the walk's start rests on, so the read back of that message (readBackStands) finds it
// standing, and only the identity tells the sweep its walk counts in a stream that is gone. The
// row keeps one copy whose hour has ended; a pass ends it, the next reads its cursor past it, and
// once a pass walks nothing more the walk's start rests past the copy. The stream is then restored
// from a snapshot taken after those passes. The control restores it under the identity it had: the
// pass after it walks nothing again. It fails when a pass after the restore keeps the walk's start
// of the stream before.
func TestTheRoleKeepSweepReadsTheRestoredStreamsID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		newID   bool
		rewalks int64
	}{
		{name: "restored under a new stream id", newID: true, rewalks: 1},
		{name: "control: restored under its own stream id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithKeepInterval(time.Hour)))
			cfg := harness.config
			cfg.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			const role = "sweep-restored-id"
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			item := listenerCopy(role, "", "a copy kept before the restore")
			ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
			if err != nil {
				t.Fatalf("keep a copy on role %s's lane: %v", role, err)
			}
			walked := func() int64 {
				t.Helper()
				return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
			}

			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			waitFor(t, "role "+role+"'s cursor passing its copy, whose hour ended", func() bool {
				stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
				return err == nil && stored.Cursor.Kept >= ack.Sequence
			})
			sweepAgain(t, cfg, sweep)
			settled := walked()
			sweepAgain(t, cfg, sweep)
			if got := walked(); got != settled || settled == 0 {
				t.Fatalf("%s is %d, then %d after one more pass over one stream, want the copy walked and then not again", sweepWalkedSeries, settled, got)
			}
			before := sweep.stream

			streamID := before
			if tc.newID {
				streamID = "restored-" + id.New()
			}
			restoreNotificationStream(t, harness.client, snapshotUnder(t, harness.client, streamID))
			sweepAgain(t, cfg, sweep)

			if sweep.stream != streamID {
				t.Fatalf("the pass after the restore walked under stream id %q, want the restored stream's %q", sweep.stream, streamID)
			}
			if got := walked(); got != settled+tc.rewalks {
				t.Fatalf("%s is %d after the pass over the stream restored under %q (it was %q), want %d", sweepWalkedSeries, got, streamID, before, settled+tc.rewalks)
			}
		})
	}
}
