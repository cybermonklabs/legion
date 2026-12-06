package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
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

// requireEmpty fails unless the bucket holds no project or limited-members key.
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
	keys = slices.DeleteFunc(keys, func(key string) bool { return key == privatebucket.ReconciledKey })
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
// and an unchanged snapshot writes only its reconciled marker. A delete-only write recreates a
// lost bucket even with nothing private. A run of failures is logged once, and its end once.
func TestDispatchRecreatesALostBucket(t *testing.T) {
	hub := startBucketHub(t)
	priv := wantProject(t, "PRIV", []string{"C0PRIV0001"}, carol, dave, olga)
	other := wantProject(t, "OTHER", nil, bob, olga)
	limited := wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}})

	t.Run("recreated_within_one_period", func(t *testing.T) {
		r := hub.rig(t)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil })
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 2)
		r.requireValue("after the start's run", "PRIV", priv)

		kv, _ := hub.kv(t)
		written, err := kv.Get("PRIV")
		if err != nil {
			t.Fatal(err)
		}
		begun := pool.begins.Load()
		pool.awaitRunsAfter(t, begun, 3)
		again, err := kv.Get("PRIV")
		if err != nil || again.Revision() != written.Revision() {
			t.Fatalf("an unchanged project was rewritten: before %v, after %v (%v)", written, again, err)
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
		r.requireCompleteSnapshot()
	})

	t.Run("failures_logged_once", func(t *testing.T) {
		r := hub.rig(t)
		lines := &logtest.Recorder{}
		logtest.SetDefault(t, lines)
		var refused atomic.Bool
		refused.Store(true)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) {
			if refused.Load() {
				return privatebucket.NewClient(hub.refused), nil
			}
			return privatebucket.NewClient(hub.writer), nil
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
		{fmt.Errorf("%w: %w", ErrBucketUnavailable, privatebucket.ErrSeedClient), true},
		{fmt.Errorf("%w: NATS is not connected", ErrBucketUnavailable), false},
		{fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, natsgo.ErrNoResponders), false},
	} {
		if got := absentOrRefused(row.err); got != row.want {
			t.Errorf("absentOrRefused(%v) = %t, want %t", row.err, got, row.want)
		}
	}
}

func TestDispatchKeepsTheBucketWithNoPrivateProject(t *testing.T) {
	hub := startBucketHub(t)
	t.Run("createdAtConnectInANewProcess", func(t *testing.T) {
		r := hub.rig(t)
		r.nothingPrivate()
		r.reconcile()
		r.requireCompleteSnapshot()
	})
	t.Run("deleteOnlyWriteInANewProcessCreatesTheBucket", func(t *testing.T) {
		r := hub.rig(t)
		r.onlyPRIVPrivate()
		r.makePRIVPublic("in a process that has never seen the bucket")
		r.requireEmpty("after the first delete-only access write")
		r.requireIncompleteSnapshot()
		r.reconcile()
		r.requireCompleteSnapshot()
	})
	t.Run("recreatedWithinTheReconcilePeriodAfterLoss", func(t *testing.T) {
		r := hub.rig(t)
		r.nothingPrivate()
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil })
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 2)
		old := r.requireCompleteSnapshot().Generation
		hub.drop(t)
		pool.awaitRunsAfter(t, pool.begins.Load(), 2)
		if next := r.requireCompleteSnapshot().Generation; next.Equal(old) {
			t.Fatal("recreation kept the old stream generation")
		}
	})
	t.Run("completeAndEmptyWithNothingClosingOrPrivate", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		r.nothingPrivate()
		r.reconcile()
		r.requireCompleteSnapshot()
		kv, _ := hub.kv(t)
		keys, err := kv.Keys()
		if err != nil || !slices.Equal(keys, []string{privatebucket.ReconciledKey}) {
			t.Fatalf("all-public keys = %v, %v, want reconciled alone", keys, err)
		}
		before := hub.lastRevision(t)
		r.reconcile()
		if got := hub.lastRevision(t); got != before+1 {
			t.Errorf("unchanged reconcile moved sequence %d to %d, want only one marker write", before, got)
		}
	})
	t.Run("seedClientAsksForNone", func(t *testing.T) {
		r := hub.rig(t)
		r.nothingPrivate()
		counted := &countedBusClient{BusClient: privatebucket.NewClient(hub.bySeed)}
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return counted, nil })
		before := hub.bySeed.Connection().Stats().OutMsgs
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 3)
		if counted.requests.Load() != 0 || hub.bySeed.Connection().Stats().OutMsgs != before || hub.exists(t) {
			t.Fatal("a seed reconcile asked for a handle, sent a request, or created a bucket")
		}
	})
}

func TestTheReconciledKeyMarksACompleteSnapshot(t *testing.T) {
	hub := startBucketHub(t)
	setup := func(t *testing.T) *bucketRig {
		r := hub.rig(t)
		r.exec(`update projects set visibility = 'public', closing_since = now() where key = 'OTHER'`)
		return r
	}
	t.Run("writtenAfterEveryKey", func(t *testing.T) {
		r := setup(t)
		stamp := &snapshotTransactionPool{Beginner: r.database.Pool}
		r.bucket.pool = stamp
		r.reconcile()
		marker := r.requireCompleteSnapshot()
		if !marker.ReconciledAt.Equal(stamp.at) {
			t.Errorf("reconciled_at = %s, want transaction time %s", marker.ReconciledAt, stamp.at)
		}
		kv, _ := hub.kv(t)
		last, err := kv.Get(privatebucket.ReconciledKey)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(last.Value(), &fields); err != nil || len(fields) != 2 || fields["reconciled_at"] == nil || fields["generation"] == nil {
			t.Fatalf("marker must have exactly reconciled_at and generation: %s (%v)", last.Value(), err)
		}
		for _, key := range []string{"PRIV", "OTHER", privatebucket.LimitedMembersKey} {
			entry, err := kv.Get(key)
			if err != nil || entry.Revision() >= last.Revision() {
				t.Fatalf("key %s must precede marker %d: %v, %v", key, last.Revision(), entry, err)
			}
		}
	})
	t.Run("notWrittenAfterAFailedWrite", func(t *testing.T) {
		for _, failed := range []string{"write", "delete", "marker"} {
			t.Run(failed, func(t *testing.T) {
				r := setup(t)
				r.reconcile()
				old := slices.Clone(hub.value(t, privatebucket.ReconciledKey))
				switch failed {
				case "write":
					r.exec(`update projects set slack_channels = '{C0NEW00001}' where key = 'PRIV'`)
				case "delete":
					hub.put(t, "STALE", wantProject(t, "STALE", nil, olga))
				}
				// Seal the real stream: reads still work, but the server refuses its next
				// project write, tombstone publish, or marker publish, respectively.
				info, err := hub.observer.JS().StreamInfo("KV_" + privatebucket.Bucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.Sealed = true
				if _, err := hub.observer.JS().UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
				wantFailure := `write key "PRIV"`
				switch failed {
				case "delete":
					wantFailure = `delete key "STALE"`
				case "marker":
					wantFailure = `write key "reconciled"`
				}
				if err := ReconcilePrivateBucket(r.ctx, r.bucket); err == nil || !strings.Contains(err.Error(), wantFailure) {
					t.Fatalf("the sealed stream's %s refusal = %v, want %s", failed, err, wantFailure)
				}
				r.requireValue("after a failed "+failed, privatebucket.ReconciledKey, old)
			})
		}
	})
	t.Run("coldReaderHoldsWhileRecreationIsPaused", func(t *testing.T) {
		r := setup(t)
		r.reconcile()
		hub.drop(t)
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		once := sync.Once{}
		js := &snapshotFaultJS{JetStreamContext: hub.writer.JS(), put: func(string, []byte) error { once.Do(func() { close(entered); <-release }); return nil }}
		client := privatebucket.NewClient(snapshotFaultClient{Client: hub.writer, js: js})
		bucket := NewBucket(func(context.Context) (BusClient, error) { return client, nil }, 1, r.database.Pool)
		done := make(chan error, 1)
		go func() { done <- ReconcilePrivateBucket(r.ctx, bucket) }()
		testwait.Receive(t, "the first project write after recreation", entered)
		r.requireIncompleteSnapshot()
		for _, key := range []string{"PRIV", "OTHER"} {
			if hub.value(t, key) != nil {
				t.Errorf("%s was written before the held first key", key)
			}
		}
		unblock()
		if err := testwait.Receive(t, "the recreating reconcile", done); err != nil {
			t.Fatal(err)
		}
		r.requireCompleteSnapshot()
	})
	t.Run("coldReaderHoldsWhileAKeyWriteFails", func(t *testing.T) {
		r := setup(t)
		js := &snapshotFaultJS{JetStreamContext: hub.writer.JS(), put: func(key string, _ []byte) error {
			if key == "PRIV" {
				return bus.ErrPublishDenied
			}
			return nil
		}}
		client := privatebucket.NewClient(snapshotFaultClient{Client: hub.writer, js: js})
		bucket := NewBucket(func(context.Context) (BusClient, error) { return client, nil }, 1, r.database.Pool)
		if err := ReconcilePrivateBucket(r.ctx, bucket); err == nil {
			t.Fatal("a failed project write succeeded")
		}
		r.requireIncompleteSnapshot()
		if hub.value(t, "OTHER") == nil {
			t.Fatal("the control's successful project write is absent")
		}
	})
	t.Run("delayedWriteOfAnEarlierGenerationNotCounted", func(t *testing.T) {
		r := setup(t)
		entered, release := make(chan *natsgo.Msg, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		js := &snapshotFaultJS{JetStreamContext: hub.writer.JS(), publish: func(msg *natsgo.Msg) error { entered <- msg; <-release; return nil }}
		client := privatebucket.NewClient(snapshotFaultClient{Client: hub.writer, js: js})
		bucket := NewBucket(func(context.Context) (BusClient, error) { return client, nil }, 1, r.database.Pool)
		done := make(chan error, 1)
		go func() { done <- ReconcilePrivateBucket(r.ctx, bucket) }()
		prepared := testwait.Receive(t, "the prepared marker after its generation recheck", entered)
		expected, err := strconv.ParseUint(prepared.Header.Get(natsgo.ExpectedLastSeqHdr), 10, 64)
		if err != nil || expected == 0 {
			t.Fatalf("marker lacks expected-last-sequence: %v (%v)", prepared.Header, err)
		}
		if old := hub.lastRevision(t); old != expected {
			t.Fatalf("header = %d, stream sequence = %d", expected, old)
		}
		hub.drop(t)
		for range expected {
			hub.put(t, "FILL", []byte("same sequence"))
		}
		unblock()
		if err := testwait.Receive(t, "the delayed old-generation marker's publish", done); err != nil {
			t.Fatal(err)
		}
		if hub.value(t, privatebucket.ReconciledKey) == nil {
			t.Fatal("the delayed write did not actually land")
		}
		r.requireIncompleteSnapshot()
		r.reconcile()
		r.requireCompleteSnapshot()
	})
	t.Run("generationRecheckedBeforeMarker", func(t *testing.T) {
		r := setup(t)
		once := sync.Once{}
		js := &snapshotFaultJS{JetStreamContext: hub.writer.JS(), put: func(string, []byte) error {
			once.Do(func() { hub.drop(t); hub.put(t, "FILL", []byte("new generation")) })
			return nil
		}}
		client := privatebucket.NewClient(snapshotFaultClient{Client: hub.writer, js: js})
		bucket := NewBucket(func(context.Context) (BusClient, error) { return client, nil }, 1, r.database.Pool)
		if err := ReconcilePrivateBucket(r.ctx, bucket); err == nil {
			t.Fatal("a run spanning two generations succeeded")
		}
		if hub.value(t, privatebucket.ReconciledKey) != nil {
			t.Fatal("the run marked another generation complete")
		}
	})
	t.Run("expectedLastSequenceRefusesAnInterveningWrite", func(t *testing.T) {
		r := setup(t)
		js := &snapshotFaultJS{JetStreamContext: hub.writer.JS(), publish: func(msg *natsgo.Msg) error {
			if msg.Header.Get(natsgo.ExpectedLastSeqHdr) == "" {
				t.Error("marker has no expected-last-sequence")
			}
			hub.put(t, "FILL", []byte("intervening write"))
			return nil
		}}
		client := privatebucket.NewClient(snapshotFaultClient{Client: hub.writer, js: js})
		bucket := NewBucket(func(context.Context) (BusClient, error) { return client, nil }, 1, r.database.Pool)
		if err := ReconcilePrivateBucket(r.ctx, bucket); err == nil {
			t.Fatal("an intervening stream write did not refuse the marker")
		}
		if hub.value(t, privatebucket.ReconciledKey) != nil {
			t.Fatal("a conflicted marker landed")
		}
	})
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	info := privatebucket.StreamState{Created: at.Add(-time.Hour)}
	data := wantValue(t, privatebucket.Reconciled{ReconciledAt: at, Generation: info.Created})
	for _, row := range []struct {
		name  string
		info  privatebucket.StreamState
		now   time.Time
		bound time.Duration
		want  bool
	}{
		{"staleReconciledReadsUnknown", info, at.Add(time.Minute + time.Nanosecond), time.Minute, false},
		{"withinTheBoundReadsComplete", info, at.Add(time.Minute - time.Nanosecond), time.Minute, true},
		{"atTheBoundReadsComplete", info, at.Add(time.Minute), time.Minute, true},
		{"missingBucketReadsUnknown", privatebucket.StreamState{}, at, time.Minute, false},
		{"watchHasNoAgeBound", info, at.Add(24 * time.Hour), 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := privatebucket.Complete(row.info, data, row.now, row.bound); got != row.want {
				t.Errorf("Complete = %t, want %t", got, row.want)
			}
		})
	}
}

func (r *bucketRig) snapshotInfo() privatebucket.StreamState {
	r.t.Helper()
	info, err := r.hub.observer.JS().StreamInfo("KV_" + privatebucket.Bucket)
	if errors.Is(err, natsgo.ErrStreamNotFound) {
		return privatebucket.StreamState{}
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return privatebucket.StreamState{Created: info.Created, LastSeq: info.State.LastSeq}
}
func (r *bucketRig) requireCompleteSnapshot() privatebucket.Reconciled {
	r.t.Helper()
	data := r.hub.value(r.t, privatebucket.ReconciledKey)
	if !privatebucket.Complete(r.snapshotInfo(), data, time.Now(), 0) {
		r.t.Fatalf("bucket has no complete snapshot of its generation: %s", data)
	}
	value, err := privatebucket.Decode(privatebucket.ReconciledKey, data)
	if err != nil {
		r.t.Fatal(err)
	}
	return value.(privatebucket.Reconciled)
}
func (r *bucketRig) requireIncompleteSnapshot() {
	r.t.Helper()
	if privatebucket.Complete(r.snapshotInfo(), r.hub.value(r.t, privatebucket.ReconciledKey), time.Now(), 0) {
		r.t.Fatal("a cold reader accepted an incomplete or old-generation snapshot")
	}
}

type snapshotTransactionPool struct {
	Beginner
	at time.Time
}

func (p *snapshotTransactionPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.Beginner.Begin(ctx)
	if err == nil {
		err = tx.QueryRow(ctx, `select transaction_timestamp()`).Scan(&p.at)
	}
	return tx, err
}

type snapshotFaultClient struct {
	*bus.Client
	js natsgo.JetStreamContext
}

func (c snapshotFaultClient) JS() natsgo.JetStreamContext { return c.js }

type snapshotFaultJS struct {
	natsgo.JetStreamContext
	put     func(string, []byte) error
	publish func(*natsgo.Msg) error
}

func (js *snapshotFaultJS) KeyValue(bucket string) (natsgo.KeyValue, error) {
	kv, err := js.JetStreamContext.KeyValue(bucket)
	if err != nil {
		return nil, err
	}
	return snapshotFaultKV{KeyValue: kv, js: js}, nil
}
func (js *snapshotFaultJS) PublishMsg(msg *natsgo.Msg, opts ...natsgo.PubOpt) (*natsgo.PubAck, error) {
	if js.publish != nil {
		if err := js.publish(msg); err != nil {
			return nil, err
		}
	}
	return js.JetStreamContext.PublishMsg(msg, opts...)
}

type snapshotFaultKV struct {
	natsgo.KeyValue
	js *snapshotFaultJS
}

func (kv snapshotFaultKV) Put(key string, data []byte) (uint64, error) {
	if kv.js.put != nil {
		if err := kv.js.put(key, data); err != nil {
			return 0, err
		}
	}
	return kv.KeyValue.Put(key, data)
}
