package bus

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// catchupBucket is the base name for each row's bucket.
const catchupBucket = "envoy_catchup_test"

// memberJetStream is a JetStream context on member i of cluster alone, as a program of the
// deployment that connected to that member holds: every request a start makes goes to that one
// member, so a member that has not applied a create answers for it. Its connection belongs to a
// client built with answered on the real clock and closed as a client when the test ends. Bucket
// reads and the start's hang guard take answered's give-up span, and JetStream requests keep
// testnats.MaxWait: every request a row sends through it is one the row needs answered. A start's
// reads keep their own read limits, and a write the start sends again after a send with no answer
// keeps the bus's own RequestTimeout (resentWriteWait), whatever this context's wait is.
func memberJetStream(t *testing.T, cluster *testnats.Cluster, i int) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := serverClient(t, cluster.Servers[i].URL()).Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(i), err)
	}
	return conn, js
}

// behindMember is a JetStream context on a real cluster that answers as a member which has not
// applied a create of the bucket yet, for its first misses reads of the bucket's stream, and
// reaches the cluster for everything else:
//   - a bucket lookup (KeyValue) answers ErrBucketNotFound, the answer such a member gives a read
//     of a stream it has no assignment for, and which a start cannot tell from a bucket that is
//     not there;
//   - a read of the stream (StreamInfo), which a create the cluster answers "stream name already
//     in use" makes (createBucketStream), answers ErrStreamNotFound, as the same member does.
//
// Each such answer takes one of misses, which is atomic because a read a start abandons at its
// read limit runs on beside the read sent after it. A create of the stream (AddStream) goes to the
// cluster's metadata leader, as it does from any member. creates records the error from each
// try. The bus sends a create again if it gets no answer, so the test does not count that try.
//
// A clustered create is answered once the metadata group has committed it, not once every member
// has applied it: a probe over 25 fresh three-member clusters asked every member for a bucket's
// stream the instant CreateKeyValue answered, and 67 of the 75 member reads still said "stream not
// found", the slowest 206 ms later, including the member the create was sent through.
type behindMember struct {
	nats.JetStreamContext
	misses  atomic.Int32
	mu      sync.Mutex
	creates []error
}

// behind takes one of b's misses and reports whether there was one.
func (b *behindMember) behind() bool {
	for {
		left := b.misses.Load()
		if left <= 0 {
			return false
		}
		if b.misses.CompareAndSwap(left, left-1) {
			return true
		}
	}
}

func (b *behindMember) KeyValue(bucket string) (nats.KeyValue, error) {
	if b.behind() {
		return nil, nats.ErrBucketNotFound
	}
	return b.JetStreamContext.KeyValue(bucket)
}

func (b *behindMember) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if b.behind() {
		return nil, nats.ErrStreamNotFound
	}
	return b.JetStreamContext.StreamInfo(stream, opts...)
}

func (b *behindMember) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := b.JetStreamContext.AddStream(cfg, opts...)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.creates = append(b.creates, err)
	return info, err
}

// answeredCreates returns the errors from creates that got an answer, in order.
// The bus sends a create again if it gets no answer, so that try does not count.
func (b *behindMember) answeredCreates() []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.creates), unanswered)
}

// TestABucketStartOnAClusterOfThreeMembers shares one cluster across the rows in this file.
// Each cluster start can wait for nats-server's metadata election, so the file starts it once.
func TestABucketStartOnAClusterOfThreeMembers(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	for _, row := range []struct {
		name  string
		check func(*testing.T, *testnats.Cluster)
	}{
		{"a second start opens a bucket a member has not applied yet", checkSecondStartOpensBucketNotAppliedYet},
		{"a refused create fails at once rather than waiting out the deadline", checkRefusedCreateFailsAtOnce},
		{"a dropped create is sent again after its own wait", checkDroppedCreateIsSentAgain},
		{"a dropped raise is sent again after its own wait", checkDroppedRaiseIsSentAgain},
		{"a raise answers only once the copies are current", checkRaiseAnswersOnceCopiesAreCurrent},
		{"a raised bucket serves its keys at once", checkRaisedBucketServesKeysAtOnce},
		{"a start that raises nothing waits for nothing", checkStartThatRaisesNothingWaitsForNothing},
		{"a raise whose copies never catch up fails the start", checkRaiseWhoseCopiesNeverCatchUpFailsTheStart},
		{"a raise that never settles ends at the hang guard", checkRaiseThatNeverSettlesEndsAtHangGuard},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.check(t, cluster)
		})
	}
}

// A second program that ensures a bucket the first has just created on a three-member cluster
// opens it, even when the member answering has not applied the create yet. Its lookup misses, as
// that member's answer makes it, so it sends a create of its own (createBucketStream), which goes
// to the metadata leader. Whatever the leader answers, the member is still behind when the start
// looks the bucket up again for its handle, so that lookup misses too. Without the wait
// (awaitBucketApplied) the second program fails there, and on a real hub a program that ensures
// its bucket at start exits; with it, the lookup is taken again until the member has the bucket,
// and both programs hold a handle on it.
//
// The leader answers in one of two ways, and each row holds one:
//   - a second program with the first's configuration sends a create equal to the first, and the
//     leader answers it as made;
//   - a second program with a configuration of its own, as a newer build's can be, is answered
//     "stream name already in use", and its read of the stream (nats.go's own step, kv.go:534-543)
//     misses on the same member, so that answer reaches the start.
//
// Everything but the member's misses is the cluster's own: each program's create, the leader's
// answers and the handle each program opens. A row whose misses were not all taken would hold
// nothing: the start never met the member behind.
//
// Each row requires one answered create with the row's answer. The bus sends a create again
// if it gets no answer, so the row does not count that try.
func checkSecondStartOpensBucketNotAppliedYet(t *testing.T, cluster *testnats.Cluster) {
	for _, row := range []struct {
		name, bucket string
		history      uint8
		misses       int32
		answer       error
		// firstCreateUnanswered has the second start's first create draw no answer, as a member in
		// one of the states sentAgain lists leaves one, so the start sends it again. The resend is
		// a try, and no verdict reads how many tries a request took.
		firstCreateUnanswered bool
	}{
		// The lookup and the lookup after the create.
		{"a second create equal to the first", catchupBucket + "_same", 1, 2, nil, false},
		// The lookup, the create's read of the stream and the lookup after the create.
		{"a second create of another configuration", catchupBucket + "_other", 2, 3, nats.ErrStreamNameAlreadyInUse, false},
		// As the first row, with the second start's first create unanswered and sent again.
		{"a second create whose first send draws no answer", catchupBucket + "_resent", 1, 2, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first, firstJS := memberJetStream(t, cluster, 0)
			second, secondJS := memberJetStream(t, cluster, 1)
			if _, err := EnsureKeyValue(t.Context(), first, firstJS, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
				t.Fatalf("the first start could not create the bucket: %v", err)
			}
			var startJS nats.JetStreamContext = secondJS
			if row.firstCreateUnanswered {
				startJS = &firstCreateUnanswered{JetStreamContext: secondJS}
			}
			behind := &behindMember{JetStreamContext: startJS}
			behind.misses.Store(row.misses)
			kv, err := EnsureKeyValue(t.Context(), second, behind, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3, History: row.history})
			if err != nil {
				t.Fatalf("the second start could not open the bucket its member had not applied yet: %v", err)
			}
			if answered := behind.answeredCreates(); len(answered) != 1 || !errors.Is(answered[0], row.answer) {
				t.Fatalf("the second start's answered creates were %v, want one answered %v", answered, row.answer)
			}
			if left := behind.misses.Load(); left != 0 {
				t.Fatalf("the member was behind for %d reads the start never made, so this row holds nothing", left)
			}
			if kv.Bucket() != row.bucket {
				t.Fatalf("the second start's handle is on bucket %q, want %q", kv.Bucket(), row.bucket)
			}
			if _, err := kv.ReadStreamState(context.Background()); err != nil {
				t.Fatalf("the second start could not read the bucket's stream: %v", err)
			}
		})
	}
}

// firstCreateUnanswered is js whose first stream create draws no answer: it is never sent, and the
// start reads its nats.ErrTimeout as a send whose wait ended with no answer, as it reads a create
// that a member in one of the states sentAgain lists leaves unanswered, and sends it again.
type firstCreateUnanswered struct {
	nats.JetStreamContext
	dropped atomic.Bool
}

func (j *firstCreateUnanswered) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.dropped.CompareAndSwap(false, true) {
		return nil, nats.ErrTimeout
	}
	return j.JetStreamContext.AddStream(cfg, opts...)
}

// A create the server refuses is an answer, not a member that has not caught up, so the start
// returns it and waits nothing out: a bucket asking for more copies than the cluster has members
// is refused ("replicas > clusters size"), named with the setting that asked for them
// (refusedSettings). The start's hang guard and read limits run on the client's clock, a fake held
// until the test's give-up (movedAtTheGiveUp), so a start that waited the refusal out as a member
// not caught up would not return before the give-up, and the row's wait for its answer (testwait)
// fails there. The start ends then too: its context (t.Context) ends as the row ends, the row's
// cleanup closes the client, and movedAtTheGiveUp, unless that cleanup stops it first, fails the
// test and moves the client's clock past the start's hang guard. The row also requires one
// answered create, and that answer must be a refusal. No verdict reads how long the answer took.
func checkRefusedCreateFailsAtOnce(t *testing.T, cluster *testnats.Cluster) {
	const bucket = catchupBucket + "_refused"
	fake := movedAtTheGiveUp(t, clocktest.New(time.Unix(0, 0)))
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	member := &behindMember{JetStreamContext: js}
	ended := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, member, &nats.KeyValueConfig{
			Bucket:   bucket,
			Storage:  nats.FileStorage,
			Replicas: 5,
		})
	})
	_, err := ended.await(t, "the start to return the create refusal")
	if err == nil {
		t.Fatalf("ensure a bucket with 5 copies on a 3-member cluster succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("the refusal = %v, want it to name %s", err, ReplicasEnvVar)
	}
	if errors.Is(err, errHangGuard) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the error = %v, want a create refusal, not a deadline", err)
	}
	if answered := member.answeredCreates(); len(answered) != 1 || answered[0] == nil {
		t.Fatalf("the start's answered creates were %v, want one answered with a refusal", answered)
	}
}

// The start resends a dropped create after its own wait and returns a usable bucket on both a
// moved fake clock and a held clock. The relay drops the first create, so the server never sees it.
// The client is one a row needs answered (answered): a create on its request wait would wait to
// the test's give-up.
// After the relay drops the create, the fake-clock row moves the start's clock to the earliest
// pending deadline, the create's own RequestTimeout. If the create waits on the JetStream context
// instead, the earliest deadline is the start's hang guard. The row moves its fake only after the
// relay has seen the dropped create, so it takes the real-clock bound off the create's sends
// (WithoutRealClockBound): a stall of the wall clock past the create's wait cannot end the dropped
// try before the row moves its fake. Then the row waits for the stream to serve. It advances fake
// once before the guard to retry any pending reads the group may have left unanswered during its
// election (retryReadsOnceServing). No verdict reads how long anything took.
// The move fires every wait pending before the guard, including the second create's wait if
// it is still pending when the stream first serves. Firing it makes a third create, which is
// allowed by the verdict below. If a later change of leader loses a read, the start does not
// resend it and the row fails at the test's give-up.
//
// The held-clock row sets WithResentWriteWait to 100 ms and keeps the real-clock bound, so that
// bound alone sends the dropped create again while the clock is held. The stream exists only
// after that resend, and the row moves its clock only once the stream serves. The start's read
// limits run on the held clock too, so the row then advances it once before the guard to retry
// any pending reads the group may have left unanswered during its election
// (retryReadsOnceServing). If the test gives up, movedAtTheGiveUp fails the row before moving
// the held clock.
//
// The relay must see the dropped create and at least one more. It cannot tell which sends got an
// answer.
func checkDroppedCreateIsSentAgain(t *testing.T, cluster *testnats.Cluster) {
	t.Run("on a fake clock", func(t *testing.T) {
		t.Parallel()
		const bucket = catchupBucket + "_dropped"
		relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), createSubject(bucket))
		start := time.Unix(0, 0)
		fake := clocktest.New(start)
		client := relayedClient(t, relay, WithClock(fake))
		relay.Arm(1)

		cfg := &nats.KeyValueConfig{
			Bucket:   bucket,
			Storage:  nats.FileStorage,
			Replicas: 3,
		}
		ctx := WithoutRealClockBound(t.Context())
		ensured := runCall(func() (KeyValue, error) {
			return EnsureKeyValue(ctx, client.Conn, client.JS(), cfg)
		})
		awaitSent(t, relay, 1, "the start's first create, which the relay drops")
		moveToEarliest(t, fake, "the start's fake clock has no pending deadline after the relay dropped the first create")
		guard := start.Add(client.ownStartGuard())
		retryReadsOnceServing(t, fake, guard, ensured.ended, cluster, "KV_"+bucket, cfg.Replicas)

		kv, err := ensured.await(t, "the start to return after the dropped create")
		if err != nil {
			t.Fatalf("the start whose first create was dropped could not create the bucket: %v", err)
		}
		if sends := relay.Sent(); sends < 2 {
			t.Fatalf("creates sent = %d, want the dropped create and at least one more", sends)
		}
		if _, err := kv.Put("key", []byte("value")); err != nil {
			t.Fatalf("put after the resend: %v", err)
		}
		entry, err := kv.Get("key")
		if err != nil || string(entry.Value()) != "value" {
			t.Fatalf("get after the resend = %v, %v; want value", entry, err)
		}
	})
	t.Run("on a held clock", func(t *testing.T) {
		t.Parallel()
		const bucket = catchupBucket + "_dropped_held"
		relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), createSubject(bucket))
		held := movedAtTheGiveUp(t, clocktest.Held())
		client := relayedClient(t, relay, WithClock(held), WithPullClock(clocktest.New(time.Now())))
		relay.Arm(1)
		ctx := WithResentWriteWait(t.Context(), 100*time.Millisecond)

		cfg := &nats.KeyValueConfig{
			Bucket:   bucket,
			Storage:  nats.FileStorage,
			Replicas: 3,
		}
		start := held.Now()
		ensured := runCall(func() (KeyValue, error) {
			return EnsureKeyValue(ctx, client.Conn, client.JS(), cfg)
		})
		retryReadsOnceServing(t, held, start.Add(client.ownStartGuard()), ensured.ended, cluster, "KV_"+bucket, cfg.Replicas)

		kv, err := ensured.await(t, "the start to return after the dropped create")
		if err != nil {
			t.Fatalf("the start whose first create was dropped could not create the bucket: %v", err)
		}
		if sends := relay.Sent(); sends < 2 {
			t.Fatalf("creates sent = %d, want the dropped create and at least one more", sends)
		}
		if _, err := kv.Put("key", []byte("value")); err != nil {
			t.Fatalf("put after the resend: %v", err)
		}
		entry, err := kv.Get("key")
		if err != nil || string(entry.Value()) != "value" {
			t.Fatalf("get after the resend = %v, %v; want value", entry, err)
		}
	})
}

// The start resends a dropped raise when its own RequestTimeout ends and returns a usable bucket.
// The relay drops the first update, so the server never sees it. The client uses answered, so an
// update on the client's request wait would wait to the test's give-up.
// After the relay drops the update, the row moves the start's fake clock to the earliest pending
// deadline, the update's own RequestTimeout. If the update waits on the JetStream context instead,
// the earliest deadline is the start's hang guard. The row reads that deadline, so it takes the
// real-clock bound off the raise's sends (WithoutRealClockBound): a stall of the wall clock past
// the update's wait cannot end the dropped try before the row moves its fake.
// Then the row waits for the stream to serve.
// It advances fake once before the guard to retry any pending reads the group may have left
// unanswered during its election (retryReadsOnceServing).
// The move fires every wait pending before the guard, including any resent write's wait.
// If a later change of leader loses a read, the start does not resend it and the row fails at the
// test's give-up.
//
// The relay must see the dropped update and at least one more. It cannot tell which sends got an
// answer. No verdict depends on how long anything took or on an exact count of update tries.
func checkDroppedRaiseIsSentAgain(t *testing.T, cluster *testnats.Cluster) {
	const bucket = catchupBucket + "_dropped_raise"
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{
		Bucket:   bucket,
		Storage:  nats.FileStorage,
		Replicas: 1,
	}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)

	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), updateSubject(bucket))
	start := time.Unix(0, 0)
	fake := clocktest.New(start)
	client := relayedClient(t, relay, WithClock(fake))
	relay.Arm(1)

	cfg := &nats.KeyValueConfig{
		Bucket:   bucket,
		Storage:  nats.FileStorage,
		Replicas: 3,
	}
	ctx := WithoutRealClockBound(t.Context())
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(ctx, client.Conn, client.JS(), cfg)
	})
	awaitSent(t, relay, 1, "the start's first raise, which the relay drops")
	deadline := moveToEarliest(t, fake, "the start's fake clock has no pending deadline after the relay dropped the first raise")
	guard := start.Add(client.ownStartGuard())
	retryReadsOnceServing(t, fake, guard, raised.ended, cluster, "KV_"+bucket, cfg.Replicas)

	kv, err := raised.await(t, "the start to return after the dropped raise")
	if err != nil {
		t.Fatalf("the start whose first raise was dropped could not raise the bucket: %v", err)
	}
	if want := time.Unix(0, 0).Add(RequestTimeout); !deadline.Equal(want) {
		t.Fatalf("the earliest pending deadline was %v, want the update's own wait at %v", deadline, want)
	}
	if sends := relay.Sent(); sends < 2 {
		t.Fatalf("raises sent = %d, want the dropped raise and at least one more", sends)
	}
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the raised stream: %v", err)
	}
	if info.Config.Replicas != 3 {
		t.Fatalf("the raised stream has %d copies, want 3", info.Config.Replicas)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("put after the resend: %v", err)
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("get after the resend = %v, %v; want value", entry, err)
	}
}

// raiseWatcher is a JetStream context on a real cluster that counts the stream reads a start makes
// and can answer the first behind of them, once the raise has been written, as a cluster whose new
// copy has not caught up answers: that copy not current, with a lag. nats-server reports exactly
// that on a copy a raise has just added, and hands it the direct-get queue group at 90% caught up
// anyway (server/jetstream_cluster.go:2622-2641, v2.10.29), so a KV read taken then can miss a key
// the bucket holds. A read that finds the stream with no leader yet, as the reads right after a
// raise do, is answered as it is: a copy is behind its leader only once there is one. With
// laggedThen set, the read after the first lagging answer calls it first, so a row can end the
// caller's context once the start has read a copy as behind, on that fact and not on a clock.
// Its counts are atomic, because a read the start abandons at its read limit runs on beside the
// read sent after it.
type raiseWatcher struct {
	nats.JetStreamContext
	replicas   int
	behind     atomic.Int64
	lagged     atomic.Int64
	laggedThen func()
}

// newRaiseWatcher is a raiseWatcher over js for a stream of replicas copies whose first behind
// reads lag.
func newRaiseWatcher(js nats.JetStreamContext, replicas int, behind int64, laggedThen func()) *raiseWatcher {
	watcher := &raiseWatcher{JetStreamContext: js, replicas: replicas, laggedThen: laggedThen}
	watcher.behind.Store(behind)
	return watcher
}

func (r *raiseWatcher) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if r.lagged.Load() > 0 && r.laggedThen != nil {
		r.laggedThen()
	}
	info, err := r.JetStreamContext.StreamInfo(stream, opts...)
	if err != nil || info.Config.Replicas != r.replicas || info.Cluster == nil || info.Cluster.Leader == "" || len(info.Cluster.Replicas) == 0 {
		return info, err
	}
	if r.behind.Add(-1) < 0 {
		r.behind.Add(1)
		return info, nil
	}
	r.lagged.Add(1)
	lagging := *info
	cluster := *info.Cluster
	peers := make([]*nats.PeerInfo, len(cluster.Replicas))
	for i, peer := range cluster.Replicas {
		copied := *peer
		peers[i] = &copied
	}
	peers[0].Current = false
	peers[0].Lag = 7
	cluster.Replicas = peers
	lagging.Cluster = &cluster
	return &lagging, nil
}

// A start that raises a bucket's copies answers only once the cluster reports every copy current,
// because the caller reads keys the moment it does (the webhook redelivery sweep reads its cursor
// and its index) and a copy the raise added can be handed a direct get while it is still catching
// up, which answers "key not found" for a key the bucket holds. The cluster here is real and so is
// the raise; the stream reads answer as a cluster with a copy still catching up does, for the
// first two reads after the raise. Without the wait the start answers while they are outstanding,
// which is what this row fails on; with it, every one is read and the start answers after them.
func checkRaiseAnswersOnceCopiesAreCurrent(t *testing.T, cluster *testnats.Cluster) {
	bucket := catchupBucket + "_current"
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	watcher := newRaiseWatcher(js, 3, 2, nil)
	kv, err := EnsureKeyValue(t.Context(), conn, watcher, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("raise the bucket to three copies: %v", err)
	}
	if behind := watcher.behind.Load(); behind != 0 {
		t.Fatalf("the raise answered with %d catching-up reads still to come, want it to wait for every copy to be current", behind)
	}
	if _, err := kv.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the raised bucket's stream: %v", err)
	}
}

// The value a raise kept is readable through the handle the raise answered with, on a real
// three-member cluster: checkRaiseAnswersOnceCopiesAreCurrent makes the wait happen, this one
// shows the bucket the wait hands over is the one the caller reads keys from.
func checkRaisedBucketServesKeysAtOnce(t *testing.T, cluster *testnats.Cluster) {
	bucket := catchupBucket + "_keys"
	conn, js := memberJetStream(t, cluster, 0)
	created, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	if _, err := created.Put("key", []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("raise the bucket to three copies: %v", err)
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("get after the raise = %v, %v; want value", entry, err)
	}
}

// A start that raises nothing waits for nothing: the common start, every start after the first,
// comes up at the speed of the bucket it found. The copies here are already the deployment's, so
// the raise leaves the bucket alone, and the stream reads answer as a cluster with a copy that
// never catches up does, for more reads than any run could take. The raise's own read of the
// stream is the one read the start makes through the watcher: a wait for the copies would read it
// again and again, until the context below ended, and this row counts the reads, under a first
// read limit of the caller's whole wait (countedReads), so a read a loaded machine answers late is
// not counted twice.
func checkStartThatRaisesNothingWaitsForNothing(t *testing.T, cluster *testnats.Cluster) {
	const bucket = catchupBucket + "_unraised"
	conn, js := memberJetStream(t, cluster, 0)
	config := &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	const unlimited = 1 << 30
	watcher := newRaiseWatcher(js, 3, unlimited, nil)
	// A hang guard: a start that waited for the copies would wait until this context ended. It has
	// no span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := countedReads(testwait.Context(t))
	if _, err := EnsureKeyValue(ctx, conn, watcher, config); err != nil {
		t.Fatalf("ensure the bucket a start raises nothing on: %v", err)
	}
	if reads := unlimited - watcher.behind.Load(); reads != 1 {
		t.Fatalf("the start that raised nothing read the stream %d times through the watcher, want once: it waits for no copy", reads)
	}
}

// A raise whose copies never report current fails the start when the caller's context ends,
// naming the bucket's stream, the copies it asked for and what the copy that was not current
// reported, with the context's error. It never hands the caller the bucket anyway: a start that
// does not come up is better than one that reads a stale "key not found" off a copy still
// catching up and asks GitHub for a redelivery it made. The caller's context ends, with
// context.DeadlineExceeded as its cause, once the start has read a copy as behind, so the row reads
// no clock and no load can end the context before the raise.
func checkRaiseWhoseCopiesNeverCatchUpFailsTheStart(t *testing.T, cluster *testnats.Cluster) {
	const bucket = catchupBucket + "_never"
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	ctx, end := context.WithCancelCause(t.Context())
	defer end(nil)
	watcher := newRaiseWatcher(js, 3, 1<<30, func() { end(context.DeadlineExceeded) })
	_, err := EnsureKeyValue(ctx, conn, watcher, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err == nil {
		t.Fatal("the raise answered with a copy that never caught up, want it to fail the start")
	}
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errHangGuard) {
		t.Fatalf("the error = %v, want the caller's context.DeadlineExceeded in it, not the start's hang guard", err)
	}
	for _, want := range []string{"KV_" + bucket, "3 copies", "lag 7"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error = %v, want it to name %q", err, want)
		}
	}
}

// A raise whose copies never report current fails at the start's hang guard when the caller's
// context does not end. The error names the bucket's stream and the guard. The start's guard runs
// on the clock its context carries (withWaitClock), the row's fake, which the row moves to the
// guard's deadline only after the start reads a copy as behind. The limits of the start's reads
// run on the same fake, so a read the raised stream's group leaves unanswered during its election
// is never sent again while the fake stays held, and the fake stays held until the start takes
// that read. So the row first waits for the stream to serve and advances fake once before the
// guard, which sends any such read again (retryReadsOnceServing). Beyond the row's own moves, the
// fake is held until the test's give-up (movedAtTheGiveUp): a start that never reads a copy as
// behind runs on context.Background, and at the give-up movedAtTheGiveUp fails the test and moves
// the fake past the start's hang guard, which ends the start with the guard's error, unless the
// row's cleanup stops the move first.
func checkRaiseThatNeverSettlesEndsAtHangGuard(t *testing.T, cluster *testnats.Cluster) {
	const bucket = catchupBucket + "_guard"
	setUp, setUpJS := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), setUp, setUpJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "KV_"+bucket)
	fake := movedAtTheGiveUp(t, clocktest.New(time.Unix(0, 0)))
	conn, js := clockedJetStream(t, cluster.Servers[0].URL(), fake)
	lagged := make(chan struct{})
	signalLagged := sync.OnceFunc(func() { close(lagged) })
	watcher := newRaiseWatcher(js, 3, 1<<30, signalLagged)
	const guard = 5 * time.Second
	start := fake.Now()
	ended := runCall(func() (KeyValue, error) {
		return ensureKeyValue(withWaitClock(context.Background(), fake), slog.Default(), guard, conn, watcher, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	})
	retryReadsOnceServing(t, fake, start.Add(guard), ended.ended, cluster, "KV_"+bucket, 3)
	testwait.Receive(t, "the start to read a copy as behind", lagged)
	moveTo(t, fake, start.Add(guard), "the start's hang guard")
	_, err := ended.await(t, "the raise to end at the hang guard")
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the error = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	for _, want := range []string{"raise KV_" + bucket, "hang guard passed after 5s"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error = %v, want it to name %q", err, want)
		}
	}
}

// A member that never applies a create is waited for until the caller's context ends, and the
// error carries both that end and the member's own answer, "bucket not found".
// The second read ends the caller's context so the test proves the member was read again.
func TestAMemberThatNeverAppliesACreateEndsAtTheCallersContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(testwait.Context(t))
	defer cancel(nil)
	reads := 0
	_, err := awaitBucketApplied(ctx, slog.Default(), catchupBucket, BucketMissing, func() (struct{}, error) {
		reads++
		if reads == 2 {
			cancel(context.DeadlineExceeded)
		}
		return struct{}{}, nats.ErrBucketNotFound
	})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, nats.ErrBucketNotFound) {
		t.Fatalf("the error = %v, want both context.DeadlineExceeded and nats.ErrBucketNotFound", err)
	}
	if reads < 2 {
		t.Fatalf("the member was read %d times, want it read again while the context lasted", reads)
	}
}
