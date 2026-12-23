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

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const catchupBucket = "envoy_catchup_test"

func memberJetStream(t *testing.T, cluster *testnats.Cluster, i int) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, cluster.Servers[i].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(i), err)
	}
	return conn, js
}

// deadlineHandleJetStream is js, the context a row hands a start whose handle it then reads or
// writes through, with the start's bucket lookups (KeyValue) sent through deadline, one context of
// js's connection that waits to the test's deadline (testnats.MaxWait). nats.go's legacy handle
// keeps the context it was looked up on and sends each of its reads and writes with that context's
// wait, so the handle the start answers with waits to the test's deadline for the Get or Put a row
// sends once through it. The start still makes the one lookup it makes, each send of it ended at
// the start's read limit (readAgain), and every other request of the start keeps js's wait. A
// lookup the start abandons waits to the test's deadline, and the row's conn.Close cleanup ends it.
// A context that scripts a start's misses wraps this one (missingOnceJetStream), so a scripted miss
// is answered before any lookup is sent.
type deadlineHandleJetStream struct {
	nats.JetStreamContext
	deadline nats.JetStreamContext
}

// deadlineHandles is js, a context on conn, with its bucket lookups sent through a context of conn
// that waits to the test's deadline, made once here (deadlineHandleJetStream).
func deadlineHandles(t *testing.T, conn *nats.Conn, js nats.JetStreamContext) deadlineHandleJetStream {
	t.Helper()
	deadline, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the bucket's handle: %v", err)
	}
	return deadlineHandleJetStream{JetStreamContext: js, deadline: deadline}
}

func (js deadlineHandleJetStream) KeyValue(bucket string) (nats.KeyValue, error) {
	return js.deadline.KeyValue(bucket)
}

type behindMember struct {
	nats.JetStreamContext
	misses  atomic.Int32
	mu      sync.Mutex
	creates []error
}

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

func (b *behindMember) created() []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.creates)
}

func TestASecondStartOpensABucketAMemberHasNotAppliedYet(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	first, firstJS := memberJetStream(t, cluster, 0)
	second, secondJS := memberJetStream(t, cluster, 1)
	for _, row := range []struct {
		name, bucket string
		history      uint8
		misses       int32
		answer       error
	}{
		{"a second create equal to the first", catchupBucket + "_same", 1, 2, nil},
		{"a second create of another configuration", catchupBucket + "_other", 2, 3, nats.ErrStreamNameAlreadyInUse},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := EnsureKeyValue(t.Context(), first, firstJS, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
				t.Fatalf("the first start could not create the bucket: %v", err)
			}
			behind := &behindMember{JetStreamContext: secondJS}
			behind.misses.Store(row.misses)
			kv, err := EnsureKeyValue(t.Context(), second, behind, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3, History: row.history})
			if err != nil {
				t.Fatalf("the second start could not open the bucket its member had not applied yet: %v", err)
			}
			if creates := behind.created(); len(creates) != 1 || !errors.Is(creates[0], row.answer) {
				t.Fatalf("the second start's creates were answered %v, want one answered %v", creates, row.answer)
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

const refusalWait = 2 * time.Second

// If this test fails because it is brittle, delete it.
func TestARefusedCreateFailsAtOnceRatherThanWaitingOutTheDeadline(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	start := time.Now()
	_, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{
		Bucket:   catchupBucket,
		Storage:  nats.FileStorage,
		Replicas: 5,
	})
	waited := time.Since(start)
	if err == nil {
		t.Fatalf("ensure a bucket with 5 copies on a 3-member cluster succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("the refusal = %v, want it to name %s", err, ReplicasEnvVar)
	}
	if waited >= refusalWait {
		t.Fatalf("the refusal took %s, want it answered within %s rather than waited out", waited.Round(time.Millisecond), refusalWait)
	}
}

type raiseWatcher struct {
	nats.JetStreamContext
	replicas   int
	behind     atomic.Int64
	lagged     atomic.Int64
	laggedThen func()
}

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

func TestARaiseAnswersOnlyOnceTheCopiesAreCurrent(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	watcher := newRaiseWatcher(js, 3, 2, nil)
	kv, err := EnsureKeyValue(t.Context(), conn, watcher, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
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

func TestAStartThatRaisesNothingWaitsForNothing(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	config := &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3}
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	const unlimited = 1 << 30
	watcher := newRaiseWatcher(js, 3, unlimited, nil)
	ctx := countedReads(testwait.Context(t))
	if _, err := EnsureKeyValue(ctx, conn, watcher, config); err != nil {
		t.Fatalf("ensure the bucket a start raises nothing on: %v", err)
	}
	if reads := unlimited - watcher.behind.Load(); reads != 1 {
		t.Fatalf("the start that raised nothing read the stream %d times through the watcher, want once: it waits for no copy", reads)
	}
}

func TestARaisedBucketServesItsKeysAtOnce(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	startJS := deadlineHandles(t, conn, js)
	created, err := EnsureKeyValue(t.Context(), conn, startJS, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	if _, err := created.Put("key", []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	raised, err := EnsureKeyValue(t.Context(), conn, startJS, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("raise the bucket to three copies: %v", err)
	}
	entry, err := raised.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("get after the raise = %v, %v; want value", entry, err)
	}
}

func TestARaiseWhoseCopiesNeverCatchUpFailsTheStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	ctx, end := context.WithCancelCause(t.Context())
	defer end(nil)
	watcher := newRaiseWatcher(js, 3, 1<<30, func() { end(context.DeadlineExceeded) })
	_, err := EnsureKeyValue(ctx, conn, watcher, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
	if err == nil {
		t.Fatal("the raise answered with a copy that never caught up, want it to fail the start")
	}
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errHangGuard) {
		t.Fatalf("the error = %v, want the caller's context.DeadlineExceeded in it, not the start's hang guard", err)
	}
	for _, want := range []string{"KV_" + catchupBucket, "3 copies", "lag 7"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error = %v, want it to name %q", err, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARaiseThatNeverSettlesEndsAtTheHangGuard(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	watcher := newRaiseWatcher(js, 3, 1<<30, nil)
	_, err := ensureKeyValue(context.Background(), slog.Default(), 5*time.Second, conn, watcher, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the error = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	for _, want := range []string{"raise KV_" + catchupBucket, "hang guard passed after 5s"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error = %v, want it to name %q", err, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAMemberThatNeverAppliesACreateEndsAtTheCallersContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	reads := 0
	_, err := awaitBucketApplied(ctx, slog.Default(), catchupBucket, BucketMissing, func() (struct{}, error) {
		reads++
		return struct{}{}, nats.ErrBucketNotFound
	})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, nats.ErrBucketNotFound) {
		t.Fatalf("the error = %v, want both context.DeadlineExceeded and nats.ErrBucketNotFound", err)
	}
	if reads < 2 {
		t.Fatalf("the member was read %d times, want it read again while the context lasted", reads)
	}
}
