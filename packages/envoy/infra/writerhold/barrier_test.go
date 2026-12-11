package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// heldGrantCluster is a three-member hub whose user operator holds exactly
// natsgrant.Operator(OperatorPhaseHeld), and whose admin, with no grant, is the no_auth_user every
// other client is: the hold's steps run as the held operator, and the test's own setup as admin.
func heldGrantCluster(t *testing.T) (*testnats.Cluster, Hub) {
	t.Helper()
	grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = fmt.Sprintf("%q", subject)
		}
		return strings.Join(quoted, ", ")
	}
	cluster := testnats.StartClusterConfig(t, 3, fmt.Sprintf(`authorization {
  users = [
    { user: operator, password: operator1, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }
    { user: admin, password: admin1 }
  ]
}
no_auth_user: admin
`, quote(grant.Publish), quote(grant.Subscribe)))
	return cluster, hubOf(holdtest.NewKube(t, cluster))
}

// heldOperator connects to cluster as the held operator, with the operator's inbox prefix.
func heldOperator(t *testing.T, cluster *testnats.Cluster) *natsgo.Conn {
	t.Helper()
	nc, err := natsgo.Connect(cluster.URL(), natsgo.UserInfo("operator", "operator1"), natsgo.CustomInboxPrefix(natsgrant.OperatorInbox),
		natsgo.Name("operator/holdtest"), natsgo.Timeout(10*time.Second), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

// admin connects to cluster with no credential, as the no_auth_user, which holds every subject.
func admin(t *testing.T, cluster *testnats.Cluster) (*natsgo.Conn, jetstream.JetStream) {
	t.Helper()
	nc, err := natsgo.Connect(cluster.URL(), natsgo.Timeout(10*time.Second), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	return nc, js
}

// streamNames are the names STREAM.NAMES lists, read by the admin.
func streamNames(t *testing.T, js jetstream.JetStream) []string {
	t.Helper()
	var names []string
	lister := js.StreamNames(rowContext(t))
	for name := range lister.Name() {
		names = append(names, name)
	}
	require.NoError(t, lister.Err())
	return names
}

// The meta barrier runs under exactly the held operator's grant: it creates ENVOY_HOLD_BARRIER with
// the one subject _ENVOY_HOLD_BARRIER.<hold id>, one replica, memory storage and max_msgs 1, which a
// spy on the create sees, lists it through STREAM.NAMES, runs the caller's listing after that, and
// deletes it, so no barrier stream is left. A barrier stream another hold left, with its own
// subject, is deleted and made again. It fails when the barrier sends a subject the held grant
// lacks, or creates another stream, or keeps it.
func TestTheMetaBarrierIsAStreamCreatedListedAndDeleted(t *testing.T) {
	cluster, hub := heldGrantCluster(t)
	ctx := rowContext(t)
	declared, err := Discover(ctx, hub)
	require.NoError(t, err)
	operator := heldOperator(t, cluster)
	spy, adminJS := admin(t, cluster)
	creates, err := spy.SubscribeSync(natsserver.JSApiStreamCreateT[:len(natsserver.JSApiStreamCreateT)-2] + ">")
	require.NoError(t, err)
	require.NoError(t, spy.Flush())

	listings := 0
	barrier := MetaBarrier{Hub: hub, Declared: declared, HoldID: "hold1"}
	require.NoError(t, barrier.Run(ctx, operator, func(ctx context.Context) error {
		listings++
		require.NotContains(t, streamNames(t, adminJS), natsgrant.HoldBarrierStream, "the listing runs after the barrier stream is deleted")
		return nil
	}))
	require.Equal(t, 1, listings, "one meta term and leader held the barrier and the listing, so it listed once")
	msg, err := creates.NextMsg(10 * time.Second)
	require.NoError(t, err)
	require.Equal(t, "$JS.API.STREAM.CREATE."+natsgrant.HoldBarrierStream, msg.Subject)
	require.True(t, strings.HasPrefix(msg.Reply, natsgrant.OperatorInbox+"."), "the create's reply %q is under the operator's inbox", msg.Reply)
	var cfg jetstream.StreamConfig
	require.NoError(t, json.Unmarshal(msg.Data, &cfg))
	require.Equal(t, []string{"_ENVOY_HOLD_BARRIER.hold1"}, cfg.Subjects)
	require.Equal(t, 1, cfg.Replicas)
	require.Equal(t, jetstream.MemoryStorage, cfg.Storage)
	require.EqualValues(t, 1, cfg.MaxMsgs)
	require.Zero(t, cfg.MaxBytes)

	_, err = adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: natsgrant.HoldBarrierStream, Subjects: []string{"_ENVOY_HOLD_BARRIER.other"}, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	require.NoError(t, MetaBarrier{Hub: hub, Declared: declared, HoldID: "hold2"}.Run(ctx, operator, nil), "a barrier stream another hold left")
	require.NotContains(t, streamNames(t, adminJS), natsgrant.HoldBarrierStream)
}

// A listing that a meta leader change moves under is discarded: the meta group's term changes
// between the barrier and the listing's end (the meta leader restarted inside the first listing),
// so the barrier and the listing are made again, and the listing counts only when one term and
// leader held both. Its control is TestTheMetaBarrierIsAStreamCreatedListedAndDeleted's one listing
// with no change. It fails when the barrier counts a listing across a term change.
func TestTheMetaBarrierListsAgainAfterTheMetaLeaderChanges(t *testing.T) {
	cluster, hub := heldGrantCluster(t)
	ctx := rowContext(t)
	declared, err := Discover(ctx, hub)
	require.NoError(t, err)
	operator := heldOperator(t, cluster)
	barrier := MetaBarrier{Hub: hub, Declared: declared, HoldID: "hold1"}
	before, err := barrier.awaitMeta(ctx)
	require.NoError(t, err)

	listings := 0
	require.NoError(t, barrier.Run(ctx, operator, func(context.Context) error {
		listings++
		if listings == 1 {
			leader := metaLeaderMember(t, hub, declared)
			cluster.Servers[leader].Stop(t)
			cluster.Servers[leader].Start(t)
			cluster.AwaitReady(t)
		}
		return nil
	}))
	require.Equal(t, 2, listings, "the listing across the meta leader's restart was discarded and made again")
	after, err := barrier.awaitMeta(ctx)
	require.NoError(t, err)
	require.Greater(t, after.Term, before.Term)
}

// metaLeaderMember is the index of the declared server that leads the meta group now.
func metaLeaderMember(t *testing.T, hub Hub, declared Declared) int {
	t.Helper()
	ctx := rowContext(t)
	for i, server := range declared {
		monitor, stop, err := hub.Monitor(ctx, server.Pod)
		require.NoError(t, err)
		var raftz struct {
			System map[string]struct {
				ID     string `json:"id"`
				Leader string `json:"leader"`
			} `json:"$SYS"`
		}
		err = monitor.Get(ctx, "/raftz?group="+metaGroupName, &raftz)
		stop()
		require.NoError(t, err)
		if group := raftz.System[metaGroupName]; group.ID != "" && group.ID == group.Leader {
			return i
		}
	}
	t.Fatal("no declared server leads the meta group")
	return -1
}

// The bucket barrier's read runs under exactly the held operator's grant on the session consumers'
// bucket: it reads the stream's leader, puts hold.barrier with the hold id, waits for its
// acknowledgement and reads its hold id back, and then the caller reads, which sees a record
// written before. It fails when the read sends a subject the held grant lacks, or reads before the
// barrier is acknowledged.
func TestTheBucketReadTakesTheBarrierUnderTheHeldGrant(t *testing.T) {
	cluster, _ := heldGrantCluster(t)
	ctx := rowContext(t)
	_, adminJS := admin(t, cluster)
	kv, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "envoy_session_consumers", Replicas: 3})
	require.NoError(t, err)
	_, err = kv.Put(ctx, "K", []byte("recorded"))
	require.NoError(t, err)
	operator := heldOperator(t, cluster)

	var got string
	require.NoError(t, ReadBucket(ctx, operator, "envoy_session_consumers", "hold1", func(ctx context.Context) error {
		entry, err := kv.Get(ctx, kvrecords.HoldBarrierKey)
		require.NoError(t, err, "the barrier was acknowledged before the read")
		require.Equal(t, "hold1", string(entry.Value()))
		got, err = lastBySubject(ctx, operator, "envoy_session_consumers", "K")
		return err
	}))
	require.Equal(t, "recorded", got)
	require.True(t, slices.Contains(streamNames(t, adminJS), "KV_envoy_session_consumers"))
}

// The bucket barrier's read completes under exactly the held operator's grant on every copied
// bucket too: the held phase puts each copied bucket's hold.barrier, so it reads each one back with
// STREAM.MSG.GET, and the caller's read of an earlier record follows. It fails when the held grant
// names a copied bucket's barrier put but not its read-back, which leaves every ReadBucket of that
// bucket UNKNOWN at the barrier.
func TestTheBucketReadTakesTheBarrierUnderTheHeldGrantOnEveryCopiedBucket(t *testing.T) {
	cluster, _ := heldGrantCluster(t)
	ctx := rowContext(t)
	_, adminJS := admin(t, cluster)
	operator := heldOperator(t, cluster)
	for _, bucket := range bus.CopiedBuckets() {
		kv, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3, History: 1})
		require.NoError(t, err)
		_, err = kv.Put(ctx, "K", []byte("recorded"))
		require.NoError(t, err)
		var got string
		require.NoError(t, ReadBucket(ctx, operator, bucket, "hold1", func(ctx context.Context) error {
			var err error
			got, err = lastBySubject(ctx, operator, bucket, "K")
			return err
		}), "ReadBucket of the copied bucket %s under the held grant", bucket)
		require.Equal(t, "recorded", got, bucket)
	}
}

// Two holds in a row on one three-copy bucket (envoy_session_consumers, history 1) leave exactly
// one barrier record holding the second hold's id, advancing last_seq from 1 to 2 while keeping
// the message count at 1. Control: per-hold barrier keys on a history-1 bucket leave 2 records.
func TestTwoHoldsInARowLeaveOneBarrierRecordOnAThreeCopyBucket(t *testing.T) {
	cluster, _ := heldGrantCluster(t)
	ctx := rowContext(t)
	_, adminJS := admin(t, cluster)
	kv, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:   bus.SessionConsumersBucket,
		Replicas: 3,
		History:  1,
	})
	require.NoError(t, err)
	operator := heldOperator(t, cluster)

	var firstSeen string
	require.NoError(t, ReadBucket(ctx, operator, bus.SessionConsumersBucket, "hold1", func(ctx context.Context) error {
		var err error
		firstSeen, err = lastBySubject(ctx, operator, bus.SessionConsumersBucket, kvrecords.HoldBarrierKey)
		return err
	}))
	require.Equal(t, "hold1", firstSeen)

	stream, err := adminJS.Stream(ctx, kvStreamPrefix+bus.SessionConsumersBucket)
	require.NoError(t, err)
	infoAfterFirst, err := stream.Info(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, infoAfterFirst.Config.MaxMsgsPerSubject)
	require.EqualValues(t, 1, infoAfterFirst.State.Msgs)
	require.EqualValues(t, 1, infoAfterFirst.State.LastSeq)

	var secondSeen string
	require.NoError(t, ReadBucket(ctx, operator, bus.SessionConsumersBucket, "hold2", func(ctx context.Context) error {
		var err error
		secondSeen, err = lastBySubject(ctx, operator, bus.SessionConsumersBucket, kvrecords.HoldBarrierKey)
		return err
	}))
	require.Equal(t, "hold2", secondSeen)

	infoAfterSecond, err := stream.Info(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, infoAfterSecond.State.Msgs, "two holds in a row must leave exactly 1 barrier record")
	require.EqualValues(t, 2, infoAfterSecond.State.LastSeq, "replacing the fixed barrier key advances last_seq")
	entry, err := kv.Get(ctx, kvrecords.HoldBarrierKey)
	require.NoError(t, err)
	require.Equal(t, "hold2", string(entry.Value()))

	// Control: per-hold barrier keys on a history-1 three-copy bucket leave 2 records.
	controlKV, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:   "envoy_barrier_per_hold_control",
		Replicas: 3,
		History:  1,
	})
	require.NoError(t, err)
	_, err = controlKV.Put(ctx, "hold.barrier.hold1", []byte("hold1"))
	require.NoError(t, err)
	_, err = controlKV.Put(ctx, "hold.barrier.hold2", []byte("hold2"))
	require.NoError(t, err)
	controlStream, err := adminJS.Stream(ctx, kvStreamPrefix+"envoy_barrier_per_hold_control")
	require.NoError(t, err)
	controlInfo, err := controlStream.Info(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, controlInfo.State.Msgs, "control: per-hold keys accumulate 2 records")
}

// ReadBucket proceeds to its caller's read only after STREAM.MSG.GET (last_by_subj) reads back the
// hold's own id from $KV.<bucket>.hold.barrier. If another hold id is observed until the deadline,
// ReadBucket ends UNKNOWN (StepBarrier) without invoking the read callback.
func TestReadBucketIsUnknownWhenBarrierHoldIDIsNotObserved(t *testing.T) {
	ctx := t.Context()
	_, url := testnats.StartConfig(t, "", nil, true)
	stream := kvStreamPrefix + bus.SessionConsumersBucket
	barrierSubj := "$KV." + bus.SessionConsumersBucket + "." + kvrecords.HoldBarrierKey

	infoBody, err := json.Marshal(jetstream.StreamInfo{
		Config:  jetstream.StreamConfig{Name: stream},
		Cluster: &jetstream.ClusterInfo{Name: "hub", Leader: "s1"},
	})
	require.NoError(t, err)
	ackBody, err := json.Marshal(map[string]any{"stream": stream, "seq": 1})
	require.NoError(t, err)
	var observedValue atomic.Value
	observedValue.Store("other-hold")

	responder, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	_, err = responder.Subscribe(fmt.Sprintf(natsserver.JSApiStreamInfoT, stream), func(msg *natsgo.Msg) {
		_ = msg.Respond(infoBody)
	})
	require.NoError(t, err)
	_, err = responder.Subscribe(barrierSubj, func(msg *natsgo.Msg) {
		_ = msg.Respond(ackBody)
	})
	require.NoError(t, err)
	_, err = responder.Subscribe(fmt.Sprintf(natsserver.JSApiMsgGetT, stream), func(msg *natsgo.Msg) {
		body, _ := json.Marshal(map[string]any{
			"message": map[string]any{
				"subject": barrierSubj,
				"seq":     1,
				"data":    []byte(observedValue.Load().(string)),
			},
		})
		_ = msg.Respond(body)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())

	nc, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(nc.Close)

	readCalled := false
	shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	err = ReadBucket(shortCtx, nc, bus.SessionConsumersBucket, "hold1", func(context.Context) error {
		readCalled = true
		return nil
	})
	requireUnknown(t, err, StepBarrier, "did not read back hold id", "hold1", "other-hold")
	require.False(t, readCalled, "ReadBucket called read before observing its own hold id")

	// Control: when STREAM.MSG.GET returns this hold's id, ReadBucket proceeds to read.
	observedValue.Store("hold1")
	require.NoError(t, ReadBucket(ctx, nc, bus.SessionConsumersBucket, "hold1", func(context.Context) error {
		readCalled = true
		return nil
	}))
	require.True(t, readCalled, "control: ReadBucket did not proceed after observing its own hold id")
}
