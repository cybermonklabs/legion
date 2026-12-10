package intake

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A fresh durable whose row starts after another consumer (natsgrant.DaemonConsumer.StartsAfter:
// the project durable after the Dispatch one) and that has no selection record and no checkpoint,
// on a database where the consumer it starts after exists, is created just after that consumer's
// acknowledgement floor as the boot read it before its update, by start sequence (openPublic,
// first): an earlier release delivered the row's messages on that consumer, so each one it has
// not acknowledged is the new durable's to deliver. The protocol holds that start to no later than
// the cutover boundary (consumernames.Names.Ensure), so a boundary below the floor starts it at the
// boundary. The control is the first boot, which creates both in the same boot: the project
// durable then starts natively, at the next message.
func TestAFreshDurableThatStartsAfterAnotherStartsJustAfterItsFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		boundary uint64
		// start is the project durable's start for a Dispatch floor of 3, the three messages the
		// row publishes and acknowledges.
		start uint64
	}{
		{name: "no boundary", boundary: 0, start: 4},
		{name: "a boundary below the floor", boundary: 2, start: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			state := consumernames.StoreState{Family: rigFamily(), Cutover: consumernames.CutoverDone, StreamID: sentinelStreamID, Boundary: tc.boundary}
			if _, err := storeOf(t, rigFamily(), pool).WriteSentinel(ctx, state, 0); err != nil {
				t.Fatalf("write the sentinel: %v", err)
			}
			js, stream, _ := freshJetStream(t)
			spec := freshSpec(t, &lockedBuffer{}, js)
			dispatch, project := tableRow(spec.Project, "dispatch").Name, tableRow(spec.Project, "project").Name
			if row := tableRow(spec.Project, "project"); row.StartsAfter != dispatch {
				t.Fatalf("%s starts after %q, want %s", project, row.StartsAfter, dispatch)
			}

			consumers, err := OpenConsumers(ctx, js, pool, spec)
			if err != nil {
				t.Fatalf("the first boot: %v", err)
			}
			firstProject := currentName(t, pool, project)
			info := heldInfo(t, stream, firstProject)
			if info == nil {
				t.Fatalf("the stream does not hold %s, the current of %s", firstProject, project)
			}
			if info.Config.DeliverPolicy != jetstream.DeliverNewPolicy {
				t.Fatalf("the first boot created %s %v at %d, want it at the next message, beside a Dispatch durable created in the same boot", firstProject, info.Config.DeliverPolicy, info.Config.OptStartSeq)
			}
			var last uint64
			for i := range 3 {
				last = publish(t, js, "notifications.dispatch.issue.CAPTURE-1.updated", []byte{byte('0' + i)}).Sequence
			}
			acknowledgeThrough(t, stream, currentName(t, pool, dispatch), last)
			consumers.Close()

			if _, err := pool.Exec(ctx, `delete from intake_consumers where logical = $1`, consumernames.PGKey(rigFamily(), project)); err != nil {
				t.Fatalf("delete the selection record of %s: %v", project, err)
			}
			if err := stream.DeleteConsumer(ctx, firstProject); err != nil {
				t.Fatalf("delete %s: %v", firstProject, err)
			}
			dispatchCurrent := currentName(t, pool, dispatch)

			consumers, err = OpenConsumers(ctx, js, pool, spec)
			if err != nil {
				t.Fatalf("the second boot: %v", err)
			}
			defer consumers.Close()
			if current := currentName(t, pool, dispatch); current != dispatchCurrent {
				t.Fatalf("the second boot selected %s for %s, want %s kept", current, dispatch, dispatchCurrent)
			}
			next := currentName(t, pool, project)
			if !isFresh(project, next) || next == firstProject {
				t.Fatalf("the second boot selected %s for %s, want a fresh name other than %s", next, project, firstProject)
			}
			info = heldInfo(t, stream, next)
			if info == nil {
				t.Fatalf("the stream does not hold %s, the current of %s", next, project)
			}
			if info.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || info.Config.OptStartSeq != tc.start || info.Config.OptStartTime != nil {
				t.Fatalf("the second boot created %s %v at %d (start time %v), want it by start sequence at %d: Dispatch's floor %d, held to the boundary %d", next, info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime, tc.start, last, tc.boundary)
			}
			if rec := selectionOf(t, pool, project); rec.Start != tc.start {
				t.Fatalf("the record of %s saves start %d, want %d", project, rec.Start, tc.start)
			}
		})
	}
}

// acknowledgeThrough fetches name's messages and acknowledges each until its acknowledgement floor
// is last, as a consumer that applied them leaves it.
func acknowledgeThrough(t *testing.T, stream jetstream.Stream, name string, last uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	testwait.Eventually(t, name+"'s acknowledgement floor at the last message", func() bool {
		batch, err := consumer.Fetch(10, jetstream.FetchMaxWait(500*time.Millisecond))
		if err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		for msg := range batch.Messages() {
			if err := msg.DoubleAck(ctx); err != nil {
				t.Fatalf("acknowledge a message of %s: %v", name, err)
			}
		}
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream == last
	})
}
