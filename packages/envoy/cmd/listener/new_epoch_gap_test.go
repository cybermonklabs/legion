package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copyRead bounds each read of a stream's copies awaitCopies sends: a stream with no leader
// answers none, and the wait sends the read again rather than wait out the test's deadline on one.
const copyRead = 2 * time.Second

// awaitCopies waits until each of streams has a leader and two copies besides it, each current and
// online, read through js: every copy of a three-copy stream caught up.
func awaitCopies(t *testing.T, js natsgo.JetStreamContext, streams []string) {
	t.Helper()
	testwait.Until(t, "every stream to have three current copies", func() (string, bool) {
		var waiting []string
		for _, stream := range streams {
			ctx, cancel := context.WithTimeout(context.Background(), copyRead)
			info, err := js.StreamInfo(stream, natsgo.Context(ctx))
			cancel()
			switch {
			case err != nil:
				waiting = append(waiting, fmt.Sprintf("%s: %v", stream, err))
			case info.Cluster == nil || info.Cluster.Leader == "":
				waiting = append(waiting, stream+" has no leader")
			case len(info.Cluster.Replicas) != 2 || slices.ContainsFunc(info.Cluster.Replicas, func(peer *natsgo.PeerInfo) bool { return !peer.Current || peer.Offline }):
				waiting = append(waiting, stream+" has a copy that is not current")
			}
		}
		return strings.Join(waiting, "; "), len(waiting) == 0
	})
}

// A recovery from a lost quorum can lose acknowledged messages: the copy that leads afterwards
// may lack the last ones, and the writes after it take their sequence numbers again, so a session
// whose cursor those writes pass cannot tell from its sequence alone that the stream went back,
// and a resume whose stream id is the stream's own reads no gap. envoy-infra store new-epoch
// stamps a new stream id (bus.StreamIDMetadataKey) on the stream after such a recovery, and the
// listener answers a resume naming the old id as a gap whatever its sequence, which tells the
// recipient.
//
// On a three-server hub, sessions register and hold a cursor, the highest sequence they wrote;
// two servers stop, their stores are removed, and they start again empty. In nats-server 2.15.3 a
// wiped server sees a stream's assignment through the meta group's catch-up, which keeps the
// group's preferred peer (setStreamAssignmentCatchup), and a preferred peer with an empty log
// campaigns at once and counts the other empty server's vote, so two wiped servers started beside
// a survivor that never restarted can elect a stream's leader with an empty log, which the
// survivor follows. A server that recovers its own assignments clears the preferred peer
// (setStreamAssignmentRecovering), so the survivor stops and starts again on its kept store before
// both empty servers start, as the recovery mode's pod delete restarts it in production
// (envoy-infra hold set --recovery). The survivor, the one copy with a log, then leads the meta
// group and every stream's group again once both are up, and they take its copies, until every
// stream has its three copies again. New writes then pass every cursor.
// The rig's listener is connected to the survivor alone and reconnects after the restart; the
// survivor's copy holds every acknowledged message, so this recovery loses none; the
// listener's answer to a resume depends on the stream's id and last sequence, which is all a lossy
// recovery changes it reads. The control, before the new epoch, is a resume naming the old id and
// a cursor below the stream's end, which reads no gap: the listener cannot tell such a stream from
// one that never went back. The stream's id is stamped as new-epoch stamps it (store.NewEpoch, in
// the infra module, which this module cannot import): one update carrying the configuration
// whole, its own metadata kept, a nuid in place of the id. After it, a resume naming the old id
// and its cursor is answered gap: true, with the new id, and its consumer starts at or below the
// first write after the recovery, so it is handed those writes; the second control, a resume
// naming the new id, reads no gap.
func TestANewEpochAfterALossyQuorumRecoveryIsAnsweredAsAGap(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	survivor, lost := cluster.Servers[0], cluster.Servers[1:]
	url := survivor.URL()
	bustest.ProvisionURL(t, url, 3)
	client, err := bus.Connect([]string{url}, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect the listener to the three-copy stream: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, url)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the survivor: %v", err)
	}
	streams := []string{bus.Stream}
	for _, bucket := range bus.CopiedBuckets() {
		streams = append(streams, "KV_"+bucket)
	}

	const (
		sessionID    = "ses_new_epoch_gap"
		oldIDControl = "ses_new_epoch_gap_old_id"
		newIDControl = "ses_new_epoch_gap_new_id"
	)
	cursors := map[string]uint64{}
	oldID := rig.streamID(t)
	for _, id := range []string{sessionID, oldIDControl, newIDControl} {
		for range 2 {
			cursors[id] = rig.store(t, contracts.LegacyAgentSubject(id))
		}
		answer := rig.subscribe(t, consumerResumeRegistration(id, "epoch-1", oldID, cursors[id]))
		if answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.StreamID != oldID {
			t.Fatalf("the first registration of %s answered %s, want delivery mode consumer on stream %s", id, answer.raw, oldID)
		}
		rig.deregister(t, id, "")
		rig.awaitNoConsumer(t, id)
	}

	for _, server := range lost {
		server.Stop(t)
	}
	for _, server := range lost {
		if err := os.RemoveAll(filepath.Join(server.StoreDir(), "jetstream")); err != nil {
			t.Fatalf("remove the store of %s: %v", server.Name(), err)
		}
	}
	// The survivor restarts on its kept store before either empty server starts, as the recovery
	// mode's pod delete restarts it in production, so it clears each group's preferred peer.
	survivor.Stop(t)
	survivor.Start(t)
	for _, server := range lost {
		server.Start(t)
	}
	// testnats.Connect never reconnects, so the survivor's stop closed admin. Its replacement waits
	// for JetStream to answer an account info, which needs a meta leader, so it is dialled only
	// once both lost servers have started.
	admin = testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	if js, err = admin.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream on the restarted survivor: %v", err)
	}
	awaitCopies(t, js, streams)

	var firstNew uint64
	for i := range 3 {
		seq := rig.store(t, contracts.LegacyAgentSubject(sessionID))
		if i == 0 {
			firstNew = seq
		}
	}
	for id, cursor := range cursors {
		if firstNew <= cursor {
			t.Fatalf("the first write after the recovery took sequence %d, at or below the cursor %d of %s: the writes do not pass the cursors", firstNew, cursor, id)
		}
	}

	control := rig.subscribe(t, consumerResumeRegistration(oldIDControl, "epoch-2", oldID, cursors[oldIDControl]))
	if control.Delivery == nil || control.Delivery.Gap == nil || *control.Delivery.Gap {
		t.Fatalf("control: a resume naming the stream's own id and a cursor below its end answered %s, want gap false", control.raw)
	}
	if control.Delivery.ConsumerStart != cursors[oldIDControl]+1 {
		t.Fatalf("control: the resume of %s answered %s, want consumer_start %d, after its cursor", oldIDControl, control.raw, cursors[oldIDControl]+1)
	}

	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream before its new epoch: %v", err)
	}
	config := info.Config
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	newID := nuid.Next()
	config.Metadata[bus.StreamIDMetadataKey] = newID
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("stamp a new stream id on the stream: %v", err)
	}
	if got := rig.streamID(t); got != newID {
		t.Fatalf("the stream's id after the new epoch is %q, want %q", got, newID)
	}

	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", oldID, cursors[sessionID]))
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("the resume after the new epoch answered %s, want delivery mode consumer", answer.raw)
	}
	if answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Fatalf("a resume naming the stream id from before the new epoch answered %s, want gap true", answer.raw)
	}
	if answer.Delivery.StreamID != newID {
		t.Fatalf("the resume after the new epoch answered %s, want stream_id %s", answer.raw, newID)
	}
	if answer.Delivery.ConsumerStart == 0 || answer.Delivery.ConsumerStart > firstNew {
		t.Fatalf("the resume after the new epoch answered %s, want a consumer_start at or below %d, the first write after the recovery", answer.raw, firstNew)
	}
	if start := rig.startSeq(t, sessionID); start != answer.Delivery.ConsumerStart {
		t.Fatalf("the consumer of %s starts at %d, and its answer says %d", sessionID, start, answer.Delivery.ConsumerStart)
	}

	again := rig.subscribe(t, consumerResumeRegistration(newIDControl, "epoch-2", newID, cursors[newIDControl]))
	if again.Delivery == nil || again.Delivery.Gap == nil || *again.Delivery.Gap {
		t.Fatalf("control: a resume naming the new stream id answered %s, want gap false", again.raw)
	}
}
