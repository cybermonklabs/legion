package writerhold

import (
	"context"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// heldOperatorConn connects as the operator while the row is held, so the auth service grants the
// held phase, closed when the test ends.
func (h *heldStack) heldOperatorConn() *nats.Conn {
	h.t.Helper()
	require.Equal(h.t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	return nc
}

// barrierKeyRecords is the count of bucket's barrier key records, from its STREAM.INFO with
// subjects_filter on the key's subject, on nc, which every operator phase grants.
func barrierKeyRecords(t *testing.T, nc *nats.Conn, bucket string) uint64 {
	t.Helper()
	subject := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	var info struct {
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	require.NoError(t, streams.Request(context.Background(), nc, "$JS.API.STREAM.INFO."+kvStreamPrefix+bucket,
		map[string]string{"subjects_filter": subject}, &info), "the STREAM.INFO of %s", bucket)
	return info.State.Subjects[subject]
}

// putBarriers puts the barrier key in each of buckets as a held command does, and requires each
// to hold it: the control that the release or abort after it has a key to remove.
func (h *heldStack) putBarriers(buckets ...string) {
	h.t.Helper()
	held := h.heldOperatorConn()
	for _, bucket := range buckets {
		holdBarrier(h.t, held, bucket)
		require.EqualValues(h.t, 1, barrierKeyRecords(h.t, held, bucket), "the barrier key of %s before the row's move", bucket)
	}
}

// requireNoBarrierKeyAfterTheMove requires the row released and no bucket of buckets to hold the
// barrier key, read on a new operator connection, which the released phase grants.
func (h *heldStack) requireNoBarrierKeyAfterTheMove(buckets ...string) {
	h.t.Helper()
	require.Equal(h.t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	released, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer released.Close()
	for _, bucket := range buckets {
		require.Zero(h.t, barrierKeyRecords(h.t, released, bucket), "%s holds the barrier key after the row's move", bucket)
	}
}

// barrierEndHold is a held cutover hold that action can end: release after hold set alone, and
// abort after create-bucket stopped. Its hold set recorded absent as the stores it found absent.
func (h *heldStack) barrierEndHold(action string, absent ...string) string {
	h.t.Helper()
	ctx := context.Background()
	id := h.prepared(holdrecord.WorkflowCutover)
	h.heldWithoutTheSteps(id, absent...)
	if action == actionAbort {
		_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: "create-bucket"}, nil)
		require.NoError(h.t, err)
		require.NoError(h.t, h.s.Records.AppendStop(ctx, id, "create-bucket", "the row's stop"))
	}
	return id
}

// hold release and hold abort each remove the barrier key from every bucket it can be in before
// the row leaves held: with the key in the session consumers' bucket and in every copied bucket,
// release ends the hold and leaves no key in any bucket, and so does abort after a stopped
// command. It fails when either command moves the row with a key left in a bucket.
func TestHoldReleaseAndAbortRemoveTheBarrierKeyFromEveryBucket(t *testing.T) {
	for _, action := range []string{actionRelease, actionAbort} {
		t.Run(action, func(t *testing.T) {
			h := newHeldStack(t)
			h.seedProtectedStreams()
			id := h.barrierEndHold(action)
			h.putBarriers(BarrierBuckets()...)
			code, _, stderr := h.run(action, "--hold", id, "--reason", "the barrier keys go")
			require.Zero(t, code, "%s: %s", action, stderr)
			h.requireNoBarrierKeyAfterTheMove(BarrierBuckets()...)
		})
	}
}

// A bucket whose stream is absent holds no key, so release and abort complete and leave no key in
// any bucket that exists: in a cutover hold whose session consumers' bucket is absent, as the
// cutover workflow declares it, and in a hold whose copied bucket is absent, as a recreate that
// stopped after its delete leaves it. The absent bucket stays absent. Release passes over it only
// because hold set recorded it absent; abort needs no record, and names it. It fails when the
// removal refuses an absent bucket, which would leave the hold with no way out, or misses one that
// exists, when release refuses a store recorded absent, or when abort does not name a missing one.
func TestHoldReleaseAndAbortWithAnAbsentBucket(t *testing.T) {
	for _, absent := range []string{bus.SessionConsumersBucket, bus.RoleClaimBucket} {
		for _, action := range []string{actionRelease, actionAbort} {
			t.Run(absent+"/"+action, func(t *testing.T) {
				h := newHeldStack(t)
				h.seedProtectedStreams()
				present := slices.DeleteFunc(BarrierBuckets(), func(bucket string) bool { return bucket == absent })
				recorded, says := []string{kvStreamPrefix + absent}, "the hub does not hold "+kvStreamPrefix+absent+", which was absent when the hold was set"
				if action == actionAbort {
					recorded, says = nil, "the hub lacks "+kvStreamPrefix+absent+"; the abort ends the hold without them"
				}
				id := h.barrierEndHold(action, recorded...)
				js, err := jetstream.New(h.heldOperatorConn())
				require.NoError(t, err)
				require.NoError(t, js.DeleteStream(context.Background(), kvStreamPrefix+absent), "delete %s under the hold", absent)
				h.putBarriers(present...)
				code, stdout, stderr := h.run(action, "--hold", id, "--reason", absent+" is absent")
				require.Zero(t, code, "%s with %s absent: %s", action, absent, stderr)
				require.Contains(t, stdout, says)
				h.requireNoBarrierKeyAfterTheMove(present...)
				h.requireStreamAbsent(kvStreamPrefix + absent)
			})
		}
	}
}

// A removal of the barrier key that fails keeps the row held: release, and abort after a stopped
// command, each exit 2 naming the bucket, write their stop entry, and move nothing. The faults are
// a hub (barrierHub) on which a bucket that exists answers not found from one member and its
// leaderless group answers no purge, so it is never skipped as absent; one on which the STREAM.INFO
// of a bucket STREAM.NAMES does not list answers an error; and one that refuses a purge. Each
// command's rerun on the hub itself purges again, ends the hold and leaves no key in any bucket.
// It fails when a command moves the row past a removal that failed.
func TestHoldReleaseAndAbortStayHeldWhenTheBarrierRemovalFails(t *testing.T) {
	for _, action := range []string{actionRelease, actionAbort} {
		t.Run(action, func(t *testing.T) {
			roles := kvStreamPrefix + bus.RoleClaimBucket
			faults := []struct {
				name string
				hub  *barrierHub
			}{
				{"a bucket that exists answers not found from one member", &barrierHub{infos: map[string][]string{roles: {ledInfo(t, roles, "n1"), streamNotFound}}, unpurged: []string{roles}}},
				{"the STREAM.INFO of an unlisted bucket answers an error", &barrierHub{unlisted: []string{roles}, infos: map[string][]string{roles: {unavailableBody}}}},
				{"a purge refused", &barrierHub{purges: map[string]string{roles: unavailableBody}}},
			}
			for _, fault := range faults {
				t.Run(fault.name, func(t *testing.T) {
					h := newHeldStack(t)
					h.seedProtectedStreams()
					id := h.barrierEndHold(action, fault.hub.unlisted...)
					h.putBarriers(BarrierBuckets()...)
					connect := h.op.Connect
					url := fault.hub.start(t).url
					h.op.Connect = func(context.Context) (*nats.Conn, error) {
						return testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
					}
					code, _, stderr := h.run(action, "--hold", id, "--reason", fault.name)
					require.Equal(t, 2, code, "%s over %s: %s", action, fault.name, stderr)
					require.Contains(t, stderr, "UNKNOWN "+StepBarrier, fault.name)
					require.Contains(t, stderr, roles, fault.name)
					require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase, "%s moved the row over %s", action, fault.name)
					command := holdrecord.CommandRelease
					if action == actionAbort {
						command = holdrecord.CommandAbort
					}
					require.Equal(t, holdrecord.StateStop, latestState(h.journal(id), command), fault.name)

					h.op.Connect = connect
					code, _, stderr = h.run(action, "--hold", id, "--reason", "the rerun on the hub")
					require.Zero(t, code, "%s's rerun: %s", action, stderr)
					h.requireNoBarrierKeyAfterTheMove(BarrierBuckets()...)
				})
			}
		})
	}
}
