package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconcileEvery is the period of the rows' reconcile (ReconcilePrivateBucketEvery): short, so a
// row waits for a few runs in a fraction of a second.
const reconcileEvery = 100 * time.Millisecond

// countedPool is a bucket's system pool that counts each transaction it begins. A run of the
// reconcile begins one, and nothing else begins one on the pool of a row's own bucket.
type countedPool struct {
	pool   Beginner
	begins atomic.Int64
}

func (p *countedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	p.begins.Add(1)
	return p.pool.Begin(ctx)
}

// awaitRunsAfter waits until p has begun n transactions past the count it held at from. The
// reconcile's runs follow each other, so every run begun before the last of them has ended.
func (p *countedPool) awaitRunsAfter(t *testing.T, from, n int64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d runs of the reconcile past run %d", n, from), func() bool { return p.begins.Load() >= from+n })
}

// countedBucket is a bucket written through the client connect answers, whose reconcile runs the
// row counts.
func (r *bucketRig) countedBucket(connect func(context.Context) (BusClient, error)) (*Bucket, *countedPool) {
	pool := &countedPool{pool: r.database.Pool}
	return NewBucket(connect, 1, pool), pool
}

// runReconcile runs ReconcilePrivateBucketEvery on bucket every reconcileEvery until the row ends.
func runReconcile(t *testing.T, bucket *Bucket) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReconcilePrivateBucketEvery(ctx, bucket, reconcileEvery)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// lastRevision is the last sequence of the bucket's stream: each write of the bucket moves it.
func (h *bucketHub) lastRevision(t *testing.T) uint64 {
	t.Helper()
	info, err := h.observer.JS().StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream as the observer: %v", err)
	}
	return info.State.LastSeq
}

// requireEmpty fails unless the hub holds the bucket and the bucket holds no key.
func (r *bucketRig) requireEmpty(what string) {
	r.t.Helper()
	kv, ok := r.hub.kv(r.t)
	if !ok {
		r.t.Fatalf("%s: the hub holds no bucket, want an empty one", what)
	}
	keys, err := kv.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		r.t.Fatalf("%s: list the bucket's keys as the observer: %v", what, err)
	}
	if len(keys) != 0 {
		r.t.Fatalf("%s: the bucket holds keys %v, want none", what, keys)
	}
}

// onlyPRIVPrivate leaves PRIV the one closing or private project and nobody limited: OTHER is
// public and every person a full member, as an SQL statement sets them, writing no bucket.
func (r *bucketRig) onlyPRIVPrivate() {
	r.t.Helper()
	r.exec(`update projects set visibility = 'public' where key = 'OTHER'; update people set member_kind = 'full'`)
}

// nothingPrivate leaves no project closing or private and nobody limited: every project public
// and not closing and every person a full member, as an SQL statement sets them, writing no bucket.
func (r *bucketRig) nothingPrivate() {
	r.t.Helper()
	r.exec(`update projects set visibility = 'public', closing_since = null; update people set member_kind = 'full'`)
}

// makePRIVPublic is the owner's switch of PRIV to public, an access write that deletes PRIV's key
// once it commits.
func (r *bucketRig) makePRIVPublic(what string) {
	r.t.Helper()
	if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
		_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by)
		return err
	}); err != nil {
		r.t.Fatalf("switch PRIV to public %s: %v", what, err)
	}
}

// logged is how many of the records lines kept are at level and begin with prefix.
func logged(lines *logtest.Recorder, level slog.Level, prefix string) int {
	n := 0
	for _, record := range lines.Records() {
		if record.Level == level && strings.HasPrefix(record.Message, prefix) {
			n++
		}
	}
	return n
}

// TestDispatchRecreatesALostBucket: Dispatch makes the bucket envoy_private_projects equal to its
// tables at its start and then every period (ReconcilePrivateBucketEvery), so a bucket the hub lost
// is back, with every key the tables hold, once the first run that began after the loss has ended,
// and a run on a bucket that equals the tables writes nothing; a Dispatch process that has seen the
// bucket creates it again, empty, when the access write that deletes the last key, or its
// reconcile, finds it missing, while one that has never seen it creates nothing; and a run of
// failures of the reconcile is logged once, and its end once (dispatch://INFRA-6179, comments
// a53f082f-52eb-4c97-ba4e-ce205843d5e7 and 476cc48e-c926-4ea9-be32-fa27afd923c3).
func TestDispatchRecreatesALostBucket(t *testing.T) {
	hub := startBucketHub(t)
	priv := wantProject(t, "PRIV", []string{"C0PRIV0001"}, carol, dave, olga)
	other := wantProject(t, "OTHER", nil, bob, olga)
	limited := wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}})

	t.Run("recreated_within_one_period", func(t *testing.T) {
		r := hub.rig(t)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return hub.writer, nil })
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 2)
		r.requireValue("after the start's run", "PRIV", priv)

		written, begun := hub.lastRevision(t), pool.begins.Load()
		pool.awaitRunsAfter(t, begun, 3)
		if again := hub.lastRevision(t); again != written {
			t.Fatalf("runs on a bucket that equals the tables moved its stream from sequence %d to %d, want no write", written, again)
		}

		r.hub.drop(t)
		pool.awaitRunsAfter(t, pool.begins.Load(), 2)
		r.requireValue("once the first run begun after the bucket's loss has ended", "PRIV", priv)
		r.requireValue("once the first run begun after the bucket's loss has ended", "OTHER", other)
		r.requireValue("once the first run begun after the bucket's loss has ended", privatebucket.LimitedMembersKey, limited)
	})

	t.Run("lost_then_public_creates_empty", func(t *testing.T) {
		r := hub.rig(t)
		r.onlyPRIVPrivate()
		r.reconcile()
		r.requireValue("after the start's reconcile", "PRIV", priv)
		r.hub.drop(t)
		r.makePRIVPublic("with the bucket lost")
		r.requireEmpty("after PRIV's switch to public with the bucket lost")
		r.reconcile()
		r.requireEmpty("after the reconcile")
	})

	t.Run("never_seen_creates_nothing", func(t *testing.T) {
		r := hub.rig(t)
		r.onlyPRIVPrivate()
		r.makePRIVPublic("on a hub that has never held the bucket")
		if r.hub.exists(t) {
			t.Fatal("the switch of PRIV to public, by a process that has never seen the bucket, created it")
		}
		r.reconcile()
		if r.hub.exists(t) {
			t.Fatal("the reconcile with nothing closing, private or limited, by a process that has never seen the bucket, created it")
		}
	})

	t.Run("failures_logged_once", func(t *testing.T) {
		r := hub.rig(t)
		lines := &logtest.Recorder{}
		logtest.SetDefault(t, lines)
		var refused atomic.Bool
		refused.Store(true)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) {
			if refused.Load() {
				return hub.refused, nil
			}
			return hub.writer, nil
		})
		const failed, succeeded = "dispatch: reconcile the bucket", "dispatch: the reconcile made the bucket"
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 4)
		if errs, infos := logged(lines, slog.LevelError, failed), logged(lines, slog.LevelInfo, succeeded); errs != 1 || infos != 0 {
			t.Fatalf("three runs the hub refused logged %d ERROR and %d INFO lines, want one ERROR", errs, infos)
		}

		refused.Store(false)
		pool.awaitRunsAfter(t, pool.begins.Load(), 3)
		r.requireValue("once the hub takes the reconcile", "PRIV", priv)
		if errs, infos := logged(lines, slog.LevelError, failed), logged(lines, slog.LevelInfo, succeeded); errs != 1 || infos != 1 {
			t.Fatalf("after runs the hub took, the reconcile has logged %d ERROR and %d INFO lines, want one of each", errs, infos)
		}
	})
}

// TestAReconcileReadsAMissingOrRefusedBucketAsHoldingNoKey: a reconcile's failure to read the
// bucket that says the bucket does not exist, in the words of either nats.go API, bare or wrapped
// as a read of the bucket wraps it, and the hub's refusal of the bucket, read as a bucket holding no
// key (absentOrRefused), so a reconcile with nothing closing, private or limited has nothing to do.
// Controls: a bus that is not connected, and a call nothing answered, are failures.
func TestAReconcileReadsAMissingOrRefusedBucketAsHoldingNoKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		err  error
		want bool
	}{
		{natsgo.ErrBucketNotFound, true},
		{jetstream.ErrBucketNotFound, true},
		{natsgo.ErrStreamNotFound, true},
		{jetstream.ErrStreamNotFound, true},
		{fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, jetstream.ErrStreamNotFound), true},
		{fmt.Errorf("%w: %w", ErrBucketUnavailable, seedRefusal{}), true},
		{fmt.Errorf("%w: NATS is not connected", ErrBucketUnavailable), false},
		{fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, natsgo.ErrNoResponders), false},
	} {
		if got := absentOrRefused(row.err); got != row.want {
			t.Errorf("absentOrRefused(%v) = %t, want %t", row.err, got, row.want)
		}
	}
}
