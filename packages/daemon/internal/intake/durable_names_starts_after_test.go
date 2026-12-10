package intake

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

// A fresh durable whose row starts after another consumer (natsgrant.DaemonConsumer.StartsAfter:
// the project durable after the Dispatch one) and that has no selection record and no checkpoint,
// on a database where the consumer it starts after exists, is created just after that consumer's
// acknowledgement floor as the boot read it before its update, by start sequence (openPublic,
// first): an earlier release delivered the row's messages on that consumer, so each one it has
// not acknowledged is the new durable's to deliver. The protocol holds that start to no later than
// the cutover boundary (consumernames.Names.Ensure), so a boundary below the floor starts it at the
// boundary. That create writes one INFO line, the fixed names' line with the physical name beside
// it, naming the start the consumer was created at. The control is the first boot, which creates
// both in the same boot: the project durable then starts natively, at the next message, and
// writes no such line.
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
			logs := &lockedBuffer{}
			spec := freshSpec(t, logs, js)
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
			var last *jetstream.PubAck
			for i := range 3 {
				last = publish(t, js, "notifications.dispatch.issue.CAPTURE-1.updated", []byte{byte('0' + i)})
			}
			fetchSeqs(t, stream, currentName(t, pool, dispatch))
			assertAcknowledgedThrough(t, stream, currentName(t, pool, dispatch), last)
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
				t.Fatalf("the second boot created %s %v at %d (start time %v), want it by start sequence at %d: Dispatch's floor %d, held to the boundary %d", next, info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime, tc.start, last.Sequence, tc.boundary)
			}
			if rec := selectionOf(t, pool, project); rec.Start != tc.start {
				t.Fatalf("the record of %s saves start %d, want %d", project, rec.Start, tc.start)
			}

			if n := logLines(logs.String(), startsAfterLine); n != 1 {
				t.Fatalf("%d lines %q over both boots, want one, of the create of %s at %d; logs:\n%s", n, startsAfterLine, next, tc.start, logs)
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(logLine(logs.String(), startsAfterLine)), &line); err != nil {
				t.Fatalf("the line %q is no JSON: %v", startsAfterLine, err)
			}
			if keys, want := slices.Sorted(maps.Keys(line)), []string{"consumer", "earlier", "level", "msg", "physical", "start_seq", "time"}; !slices.Equal(keys, want) {
				t.Fatalf("the line's fields = %v, want %v: %v", keys, want, line)
			}
			for key, want := range map[string]any{"level": "INFO", "consumer": project, "earlier": dispatch, "physical": next, "start_seq": float64(tc.start)} {
				if line[key] != want {
					t.Fatalf("the line %q holds %s %v, want %v: %v", startsAfterLine, key, line[key], want, line)
				}
			}
		})
	}
}

// A fresh boot whose Dispatch durable's record holds the operator's convert's open replace of its
// fixed name, with no start saved, settles it with a create just after the fixed consumer's
// acknowledgement floor (consumernames' Step 0), and that open returns the fixed floor
// (durableNames.open, convertsReplace): the project durable, which starts after the Dispatch one
// and has no selection record and no checkpoint, is created by start sequence just after it, as
// the fixed names create it just after the floor of the fixed Dispatch consumer the stream holds.
// The control is a Dispatch record that selects a fresh current the stream no longer holds, which
// the boot creates again by start sequence at the start its record proves: that open returns no
// floor, as the fixed names return none for a Dispatch consumer the stream did not hold, and the
// project durable starts at the next message. Both Dispatch creates are by start sequence at the
// same start, so only what made each tells them apart.
func TestADurableThatStartsAfterAConvertsReplaceStartsJustAfterTheFixedFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// convert is the convert's open replace of the fixed Dispatch name, whose fixed consumer
		// acknowledged the three messages the row publishes; otherwise the Dispatch record selects
		// a fresh current the stream does not hold, with the saved start 4.
		convert bool
		// policy and start are the project durable's.
		policy jetstream.DeliverPolicy
		start  uint64
	}{
		{name: "a convert's open replace of the fixed name", convert: true, policy: jetstream.DeliverByStartSequencePolicy, start: 4},
		{name: "a missing current created again", policy: jetstream.DeliverNewPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			// No boundary, which would hold the project durable's start by sequence to it.
			state := consumernames.StoreState{Family: rigFamily(), Cutover: consumernames.CutoverDone, StreamID: sentinelStreamID}
			if _, err := storeOf(t, rigFamily(), pool).WriteSentinel(ctx, state, 0); err != nil {
				t.Fatalf("write the sentinel: %v", err)
			}
			js, stream, _ := freshJetStream(t)
			spec := freshSpec(t, &lockedBuffer{}, js)
			dispatch, project := tableRow(spec.Project, "dispatch").Name, tableRow(spec.Project, "project").Name
			if tc.convert {
				if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: dispatch, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
					t.Fatalf("create the fixed name %s: %v", dispatch, err)
				}
			}
			var last *jetstream.PubAck
			for i := range 3 {
				last = publish(t, js, "notifications.dispatch.issue.CAPTURE-1.updated", []byte{byte('0' + i)})
			}
			if tc.convert {
				fetchSeqs(t, stream, dispatch)
				assertAcknowledgedThrough(t, stream, dispatch, last)
				putRecord(t, pool, dispatch, consumernames.Record{Op: &consumernames.Op{Kind: consumernames.OpReplace, Owner: "the operator's convert",
					Old: dispatch, Candidate: consumernames.FreshName(dispatch), StartPending: true, ReservedAt: time.Now()}})
			} else {
				putRecord(t, pool, dispatch, consumernames.Record{Current: consumernames.FreshName(dispatch), Start: last.Sequence + 1})
			}

			consumers, err := OpenConsumers(ctx, js, pool, spec)
			if err != nil {
				t.Fatalf("the boot: %v", err)
			}
			defer consumers.Close()
			dispatchCurrent := currentName(t, pool, dispatch)
			info := heldInfo(t, stream, dispatchCurrent)
			if info == nil {
				t.Fatalf("the stream does not hold %s, the current of %s", dispatchCurrent, dispatch)
			}
			if info.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || info.Config.OptStartSeq != last.Sequence+1 {
				t.Fatalf("the boot created %s %v at %d, want it by start sequence at %d", dispatchCurrent, info.Config.DeliverPolicy, info.Config.OptStartSeq, last.Sequence+1)
			}
			next := currentName(t, pool, project)
			info = heldInfo(t, stream, next)
			if info == nil {
				t.Fatalf("the stream does not hold %s, the current of %s", next, project)
			}
			if info.Config.DeliverPolicy != tc.policy || info.Config.OptStartSeq != tc.start || info.Config.OptStartTime != nil {
				t.Fatalf("the boot created %s %v at %d (start time %v), want it %v at %d", next, info.Config.DeliverPolicy, info.Config.OptStartSeq, info.Config.OptStartTime, tc.policy, tc.start)
			}
			if tc.policy != jetstream.DeliverByStartSequencePolicy {
				return
			}
			if rec := selectionOf(t, pool, project); rec.Start != tc.start {
				t.Fatalf("the record of %s saves start %d, want %d", project, rec.Start, tc.start)
			}
		})
	}
}
