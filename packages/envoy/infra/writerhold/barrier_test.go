package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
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

// Two holds in a row on one three-copy bucket (envoy_session_consumers, history 1): during each
// hold the bucket holds exactly one barrier record, its own hold's id, so during the second hold
// it holds one record with the second hold's id; and after each hold's release, whose removal of
// the key (purgeBarriers) runs before the row leaves held, it holds none. Two fault controls fail
// the same readings: per-hold barrier keys leave the first hold's record beside the second's
// during the second hold, and a release without the purge leaves its hold's record after it.
func TestTwoHoldsInARowLeaveOneBarrierRecordOnAThreeCopyBucket(t *testing.T) {
	cluster, _ := heldGrantCluster(t)
	ctx := rowContext(t)
	_, adminJS := admin(t, cluster)
	bucket := bus.SessionConsumersBucket
	_, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3, History: 1})
	require.NoError(t, err)
	for _, copied := range bus.CopiedBuckets() {
		_, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: copied, Replicas: 3, History: 1})
		require.NoError(t, err)
	}
	stream, err := adminJS.Stream(ctx, kvStreamPrefix+bucket)
	require.NoError(t, err)
	require.EqualValues(t, 1, stream.CachedInfo().Config.MaxMsgsPerSubject)
	operator := heldOperator(t, cluster)

	for _, holdID := range []string{"hold1", "hold2"} {
		var seen string
		require.NoError(t, ReadBucket(ctx, operator, bucket, holdID, func(ctx context.Context) error {
			var err error
			seen, err = lastBySubject(ctx, operator, bucket, kvrecords.HoldBarrierKey)
			return err
		}))
		require.Equal(t, holdID, seen)
		require.Equal(t, []string{holdID}, barrierRecords(t, stream, bucket), "during %s the bucket holds exactly one barrier record, its own", holdID)
		require.NoError(t, purgeBarriers(ctx, operator), "%s's release", holdID)
		require.Empty(t, barrierRecords(t, stream, bucket), "after %s's release the bucket holds a barrier record", holdID)
	}

	// Control: per-hold keys, each released by the purge of hold.barrier, leave the first hold's
	// record beside the second's during the second hold.
	for _, holdID := range []string{"hold1", "hold2"} {
		if holdID == "hold2" {
			require.NoError(t, purgeBarriers(ctx, operator), "hold1's release")
		}
		_, err := adminJS.Publish(ctx, "$KV."+bucket+"."+kvrecords.HoldBarrierKey+"."+holdID, []byte(holdID))
		require.NoError(t, err)
	}
	require.Equal(t, []string{"hold1", "hold2"}, barrierRecords(t, stream, bucket), "control: per-hold keys during the second hold")
	require.NoError(t, stream.Purge(ctx, jetstream.WithPurgeSubject("$KV."+bucket+".hold.>")))

	// Control: a release without the purge leaves its hold's record after it.
	require.NoError(t, ReadBucket(ctx, operator, bucket, "hold3", func(context.Context) error { return nil }))
	require.Equal(t, []string{"hold3"}, barrierRecords(t, stream, bucket), "control: after a release without the purge")
}

// barrierRecords are the values of bucket's barrier records in its stream, read by the admin: the
// last record of each subject under $KV.<bucket>.hold. that the stream's state counts, the fixed
// key hold.barrier and any per-hold hold.barrier.<id>, sorted.
func barrierRecords(t *testing.T, stream jetstream.Stream, bucket string) []string {
	t.Helper()
	ctx := rowContext(t)
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter("$KV."+bucket+".hold.>"))
	require.NoError(t, err)
	var values []string
	for subject := range info.State.Subjects {
		msg, err := stream.GetLastMsgForSubject(ctx, subject)
		require.NoError(t, err, "the last record of %s", subject)
		values = append(values, string(msg.Data))
	}
	slices.Sort(values)
	return values
}

// everyBarrierBucket is every bucket a hold's barrier key can be in: the session consumers'
// records and each copied bucket.
func everyBarrierBucket() []string {
	return append([]string{bus.SessionConsumersBucket}, bus.CopiedBuckets()...)
}

// requireNoBarrierKey requires bucket's barrier key to be gone: its STREAM.MSG.GET (last_by_subj)
// on nc answers `message not found` (err_code 10037), so no record of the key is left, a delete or
// purge marker included.
func requireNoBarrierKey(t *testing.T, nc *natsgo.Conn, bucket string) {
	t.Helper()
	got, err := lastBySubject(rowContext(t), nc, bucket, kvrecords.HoldBarrierKey)
	var apiErr *jetstream.APIError
	require.ErrorAs(t, err, &apiErr, "%s still holds a barrier record (%q)", bucket, got)
	require.Equal(t, jetstream.JSErrCodeMessageNotFound, apiErr.ErrorCode, "the read back of %s's barrier key", bucket)
}

// The removal of the barrier key that hold release and hold abort run before the row leaves held
// (purgeBarriers) runs under exactly the held grant and leaves no hold.barrier in any bucket it can
// be in, each holding the key a hold put: the read back of each finds no record of the key, so the
// removal wrote no marker either. The control is a KV delete of the key, which leaves a delete
// marker that the read back finds, which a bucket of history 1 keeps and an older reader reads. It
// fails when the removal misses a bucket, when the held grant lacks a bucket's purge, or when the
// removal leaves a marker.
func TestTheBarrierRemovalLeavesNoKeyInAnyBucket(t *testing.T) {
	hub := startGrantHub(t)
	ctx := rowContext(t)
	_, js, legacy := hub.admin(t)
	seedProtected(t, legacy)
	held := hub.operator(t, natsgrant.OperatorPhaseHeld)
	require.ElementsMatch(t, everyBarrierBucket(), barrierBuckets())
	for _, bucket := range everyBarrierBucket() {
		holdBarrier(t, held, bucket)
	}
	require.NoError(t, purgeBarriers(ctx, held))
	for _, bucket := range everyBarrierBucket() {
		requireNoBarrierKey(t, held, bucket)
	}
	require.NoError(t, purgeBarriers(ctx, held), "a rerun of the removal, with no key left")

	t.Run("control: a KV delete leaves a marker the read back finds", func(t *testing.T) {
		holdBarrier(t, held, bus.SessionConsumersBucket)
		kv, err := js.KeyValue(ctx, bus.SessionConsumersBucket)
		require.NoError(t, err)
		require.NoError(t, kv.Delete(ctx, kvrecords.HoldBarrierKey))
		_, err = lastBySubject(ctx, held, bus.SessionConsumersBucket, kvrecords.HoldBarrierKey)
		require.NoError(t, err, "the KV delete's marker is the key's last record")
	})
}

// A bucket whose stream is absent holds no key, so the removal skips it and removes the key from
// every bucket that exists: with the session consumers' bucket absent, as the cutover and
// selection-recovery workflows declare it, and with a copied bucket absent, as a recreate that
// stopped after its delete leaves it. The absence is the census's rule (absentOnEveryMember):
// STREAM.NAMES does not list the stream, and every reply to its STREAM.INFO answers it not found.
// It fails when the removal refuses an absent bucket, so the hold can never be released or
// aborted, or misses a bucket that exists.
func TestTheBarrierRemovalSkipsAnAbsentBucket(t *testing.T) {
	for _, absent := range []string{bus.SessionConsumersBucket, bus.RoleClaimBucket} {
		t.Run(absent, func(t *testing.T) {
			hub := startGrantHub(t)
			ctx := rowContext(t)
			_, _, legacy := hub.admin(t)
			seedProtected(t, legacy, kvStreamPrefix+absent)
			held := hub.operator(t, natsgrant.OperatorPhaseHeld)
			present := slices.DeleteFunc(everyBarrierBucket(), func(bucket string) bool { return bucket == absent })
			for _, bucket := range present {
				holdBarrier(t, held, bucket)
			}
			require.NoError(t, purgeBarriers(ctx, held), "the removal with %s absent", absent)
			for _, bucket := range present {
				requireNoBarrierKey(t, held, bucket)
			}
			_, found, err := StreamInfo(ctx, held, kvStreamPrefix+absent)
			require.NoError(t, err)
			require.False(t, found, "the removal made %s", absent)
		})
	}
}

// barrierHub is a server with no JetStream on which a responder answers the JetStream calls of the
// barrier key's removal as a test sets them, each per stream: STREAM.NAMES, every reply to a
// STREAM.INFO (one body per member that answers), the STREAM.PURGE (no responder when unset, as a
// leaderless group answers none) and the read back. Unset, a stream is listed, its purge succeeds
// and its read back answers `message not found`.
type barrierHub struct {
	url      string
	unlisted []string
	names    string
	infos    map[string][]string
	purges   map[string]string
	unpurged []string
	gets     map[string]string
	mu       sync.Mutex
	purged   []string
}

// The bodies the barrierHub answers with.
const (
	noMessageBody   = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	unavailableBody = `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`
	purgedBody      = `{"type":"io.nats.jetstream.api.v1.stream_purge_response","success":true,"purged":1}`
	keyStillThere   = `{"message":{"subject":"hold.barrier","seq":1,"data":"aG9sZDE="}}`
)

// start answers the hub's calls on a server of its own, until t ends, and returns h.
func (h *barrierHub) start(t *testing.T) *barrierHub {
	t.Helper()
	_, h.url = testnats.StartConfig(t, "", nil, true)
	conn, err := testnats.ConnectSeed(t, h.url, "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	respond := func(subject string, answer func(msg *natsgo.Msg)) {
		_, err := conn.Subscribe(subject, answer)
		require.NoError(t, err)
	}
	var listed []string
	for _, bucket := range everyBarrierBucket() {
		stream := kvStreamPrefix + bucket
		if !slices.Contains(h.unlisted, stream) {
			listed = append(listed, stream)
		}
	}
	respond(natsserver.JSApiStreams, func(msg *natsgo.Msg) {
		body := h.names
		if body == "" {
			page, err := json.Marshal(map[string]any{"total": len(listed), "offset": 0, "limit": 1024, "streams": listed})
			if err != nil {
				panic(err)
			}
			body = string(page)
		}
		_ = msg.Respond([]byte(body))
	})
	for _, bucket := range everyBarrierBucket() {
		stream := kvStreamPrefix + bucket
		replies, set := h.infos[stream]
		if !set {
			info, err := json.Marshal(jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: stream}})
			require.NoError(t, err)
			replies = []string{string(info)}
		}
		respond(fmt.Sprintf(natsserver.JSApiStreamInfoT, stream), func(msg *natsgo.Msg) {
			for _, body := range replies {
				_ = msg.Respond([]byte(body))
			}
		})
		if !slices.Contains(h.unpurged, stream) {
			purge, set := h.purges[stream]
			if !set {
				purge = purgedBody
			}
			respond(fmt.Sprintf(natsserver.JSApiStreamPurgeT, stream), func(msg *natsgo.Msg) {
				h.mu.Lock()
				h.purged = append(h.purged, stream)
				h.mu.Unlock()
				_ = msg.Respond([]byte(purge))
			})
		}
		get, set := h.gets[stream]
		if !set {
			get = noMessageBody
		}
		respond(fmt.Sprintf(natsserver.JSApiMsgGetT, stream), func(msg *natsgo.Msg) { _ = msg.Respond([]byte(get)) })
	}
	require.NoError(t, conn.Flush())
	return h
}

// operator connects to the hub with the operator's inbox prefix, closed when t ends.
func (h *barrierHub) operator(t *testing.T) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, h.url, "", natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// purgedStreams are the streams whose purge the hub answered, in order.
func (h *barrierHub) purgedStreams() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.purged)
}

// The removal of the barrier key fails closed: a bucket that STREAM.NAMES lists takes the purge and
// the read back whatever its STREAM.INFO replies say, and a bucket it does not list is skipped as
// absent only when every reply to its STREAM.INFO answers it not found, with at least one. Each
// other answer is UNKNOWN naming the bucket, which keeps the row held: a bucket that exists and
// that one member answers not found, whose leaderless group answers no purge (a member without a
// local copy answers 10059 while the group has no leader, so the first reply says nothing of the
// stream); a member that answers present, a reply neither the stream nor not found, or no reply,
// for a bucket STREAM.NAMES does not list; a listing that is not whole; a purge refused; the key
// read back after its purge; and `stream not found` for the read back of a listed bucket. The
// controls are a hub that answers each call well, and a bucket STREAM.NAMES does not list that
// every member answers not found, which takes no purge. It fails when the removal skips a bucket
// that exists, or passes any reading but these two.
func TestTheBarrierRemovalIsUnknownUnlessEachBucketIsPurgedOrAbsent(t *testing.T) {
	roles := kvStreamPrefix + bus.RoleClaimBucket
	for _, row := range []struct {
		name  string
		hub   *barrierHub
		names []string
	}{
		{"a bucket that exists answers not found from one member, and its leaderless group no purge",
			&barrierHub{infos: map[string][]string{roles: {streamNotFound}}, unpurged: []string{roles}}, []string{roles, "PURGE", "no responders"}},
		{"a member answers present a bucket STREAM.NAMES does not list",
			&barrierHub{unlisted: []string{roles}, infos: map[string][]string{roles: {streamNotFound, `{"config":{"name":"` + roles + `"}}`}}}, []string{roles, "answer it present"}},
		{"a reply neither the stream nor not found, for a bucket STREAM.NAMES does not list",
			&barrierHub{unlisted: []string{roles}, infos: map[string][]string{roles: {streamNotFound, unavailableBody}}}, []string{roles, "neither the stream nor not found"}},
		{"no reply to the STREAM.INFO of a bucket STREAM.NAMES does not list",
			&barrierHub{unlisted: []string{roles}, infos: map[string][]string{roles: {}}}, []string{roles, "no reply"}},
		{"a listing that is not whole",
			&barrierHub{names: `{"total":1,"offset":0,"limit":1024,"streams":[],"missing":["` + roles + `"]}`}, []string{natsserver.JSApiStreams, "missing"}},
		{"a purge refused", &barrierHub{purges: map[string]string{roles: unavailableBody}}, []string{roles, "10008"}},
		{"the key read back after its purge", &barrierHub{gets: map[string]string{roles: keyStillThere}}, []string{roles, "still holds", "hold1"}},
		{"stream not found for the read back of a listed bucket", &barrierHub{gets: map[string]string{roles: streamNotFound}}, []string{roles, "10059"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := purgeBarriers(rowContext(t), row.hub.start(t).operator(t))
			requireUnknown(t, err, StepBarrier, row.names...)
			t.Logf("%v", err)
		})
	}
	t.Run("control: every call answered well", func(t *testing.T) {
		hub := (&barrierHub{}).start(t)
		require.NoError(t, purgeBarriers(rowContext(t), hub.operator(t)))
		var want []string
		for _, bucket := range everyBarrierBucket() {
			want = append(want, kvStreamPrefix+bucket)
		}
		require.Equal(t, want, hub.purgedStreams(), "every listed bucket takes the purge")
	})
	t.Run("control: a bucket STREAM.NAMES does not list that every member answers not found", func(t *testing.T) {
		hub := (&barrierHub{unlisted: []string{roles}, infos: map[string][]string{roles: {streamNotFound, streamNotFound}}}).start(t)
		require.NoError(t, purgeBarriers(rowContext(t), hub.operator(t)))
		require.NotContains(t, hub.purgedStreams(), roles, "the purge of an absent bucket")
	})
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
