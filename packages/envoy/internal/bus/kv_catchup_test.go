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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// catchupBucket is the bucket the rows below create on a cluster, one per row.
const catchupBucket = "envoy_catchup_test"

// memberJetStream is a JetStream context on member i of cluster alone, as a program of the
// deployment that connected to that member holds: every request a start makes goes to that one
// member, so a member that has not applied a create answers for it. Each request ends at the bus's
// ten seconds (RequestTimeout), as the listener's and Dispatch's do. A request a row needs answered
// on its own goes through clusterJetStream.
func memberJetStream(t *testing.T, cluster *testnats.Cluster, i int) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, cluster.Servers[i].URL())
	t.Cleanup(conn.Close)
	// No shared wait: a per-send wait; EnsureKeyValue goes on past a send left unanswered.
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(i), err)
	}
	return conn, js
}

// answeredEnsureKeyValue is EnsureKeyValue on conn, a connection no client owns, for a row that
// needs the start answered: its hang guard ends at the test's give-up in place of the bus's own,
// startHangGuard's 36 s, which a start on a cluster a loaded runner makes slow can pass with nothing
// wrong, and under -timeout 0, whose waits have no end, it has no end either (guardAtGiveUp). A
// start whose server never answers then ends at the give-up, where the row's own wait fails too,
// and a ctx the row ends itself still ends the start first. Its lines and its other waits are
// EnsureKeyValue's (clientOwning, withWaitClock): for a connection no client owns, slog.Default()
// and the real clock.
func answeredEnsureKeyValue(t *testing.T, ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (KeyValue, error) {
	t.Helper()
	owner := clientOwning(conn)
	return ensureKeyValue(withWaitClock(ctx, guardAtGiveUp(t, owner.ownClock())), owner.log(), untilGiveUp(t), conn, js, config)
}

// guardAtGiveUp is c, except that it arms a start's hang guard, the one wait a start arms with
// WithTimeoutCause (hangGuard), at the test's give-up with the guard's cause, and with no deadline
// under -timeout 0. Every other wait the start arms on c, its reads' limits among them
// (limitedRead's WithTimeout), is c's own.
func guardAtGiveUp(t testing.TB, c clock.Clock) clock.Clock {
	return giveUpGuard{Clock: c, t: t}
}

type giveUpGuard struct {
	clock.Clock
	t testing.TB
}

func (c giveUpGuard) WithTimeoutCause(ctx context.Context, _ time.Duration, cause error) (context.Context, context.CancelFunc) {
	end, bounded := testwait.GiveUpAt(c.t)
	if !bounded {
		return context.WithCancel(ctx)
	}
	return context.WithDeadlineCause(ctx, end, cause)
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
// cluster's metadata leader, as it does from any member, and its answer is recorded in creates.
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

// created is the answer each create of the stream got, in order.
func (b *behindMember) created() []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.creates)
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
		// The lookup and the lookup after the create.
		{"a second create equal to the first", catchupBucket + "_same", 1, 2, nil},
		// The lookup, the create's read of the stream and the lookup after the create.
		{"a second create of another configuration", catchupBucket + "_other", 2, 3, nats.ErrStreamNameAlreadyInUse},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			if _, err := answeredEnsureKeyValue(t, ctx, first, firstJS, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
				t.Fatalf("the first start could not create the bucket: %v", err)
			}
			behind := &behindMember{JetStreamContext: secondJS}
			behind.misses.Store(row.misses)
			kv, err := answeredEnsureKeyValue(t, ctx, second, behind, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.FileStorage, Replicas: 3, History: row.history})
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
			if _, err := kv.ReadStreamState(ctx); err != nil {
				t.Fatalf("the second start could not read the bucket's stream: %v", err)
			}
		})
	}
}

// refusalWait is how long a refused create may take before this row calls it a wait rather than an
// answer: a server's refusal is one round trip, so a refusal that took this long waited for
// something.
const refusalWait = 2 * time.Second

// A create the server refuses is an answer, not a member that has not caught up, so it comes back
// at once and nothing waits it out: a bucket asking for more copies than the cluster has members
// is refused ("replicas > clusters size"), named with the setting that asked for them
// (refusedSettings).
func TestARefusedCreateFailsAtOnceRatherThanWaitingOutTheDeadline(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	start := time.Now()
	_, err := answeredEnsureKeyValue(t, testwait.Context(t), conn, js, &nats.KeyValueConfig{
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
func TestARaiseAnswersOnlyOnceTheCopiesAreCurrent(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	ctx := testwait.Context(t)
	if _, err := answeredEnsureKeyValue(t, ctx, conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	watcher := newRaiseWatcher(js, 3, 2, nil)
	kv, err := answeredEnsureKeyValue(t, ctx, conn, watcher, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("raise the bucket to three copies: %v", err)
	}
	if behind := watcher.behind.Load(); behind != 0 {
		t.Fatalf("the raise answered with %d catching-up reads still to come, want it to wait for every copy to be current", behind)
	}
	if _, err := kv.ReadStreamState(ctx); err != nil {
		t.Fatalf("read the raised bucket's stream: %v", err)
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
func TestAStartThatRaisesNothingWaitsForNothing(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	config := &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3}
	if _, err := answeredEnsureKeyValue(t, testwait.Context(t), conn, js, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	const unlimited = 1 << 30
	watcher := newRaiseWatcher(js, 3, unlimited, nil)
	// A hang guard: a start that waited for the copies would wait until this context ended. It has
	// no span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := countedReads(testwait.Context(t))
	if _, err := answeredEnsureKeyValue(t, ctx, conn, watcher, config); err != nil {
		t.Fatalf("ensure the bucket a start raises nothing on: %v", err)
	}
	if reads := unlimited - watcher.behind.Load(); reads != 1 {
		t.Fatalf("the start that raised nothing read the stream %d times through the watcher, want once: it waits for no copy", reads)
	}
}

// The value a raise kept is readable through the handle the raise answered with, on a real
// three-member cluster: the row above makes the wait happen, this one shows the bucket the wait
// hands over is the one the caller reads keys from.
func TestARaisedBucketServesItsKeysAtOnce(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	ctx := testwait.Context(t)
	if _, err := answeredEnsureKeyValue(t, ctx, conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	// The put is setup the row needs answered, so it goes through a context of its own whose
	// requests each wait the span testnats.MaxWait reads once, to the end of a wait on the server's
	// own fact (clusterJetStream), on the same member.
	seeded, err := clusterJetStream(t, cluster.Servers[0].URL()).KeyValue(catchupBucket)
	if err != nil {
		t.Fatalf("open the one-copy bucket to put its key: %v", err)
	}
	if _, err := seeded.Put("key", []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	kv, err := answeredEnsureKeyValue(t, ctx, conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("raise the bucket to three copies: %v", err)
	}
	// The read goes through the handle the raise answered with, which is this row's subject, and
	// that handle keeps its context's ten seconds per send: a read nobody answered within them is
	// asked again, under the shared wait, and any answer, a stale "key not found" among them, is
	// judged at once.
	testwait.Until(t, "an answered read of key through the handle the raise answered with (the last read is its error)", func() (error, bool) {
		entry, err := kv.Get("key")
		if unanswered(err) {
			return err, false
		}
		if err != nil || string(entry.Value()) != "value" {
			t.Fatalf("get after the raise = %v, %v; want value", entry, err)
		}
		return nil, true
	})
}

// A raise whose copies never report current fails the start when the caller's context ends,
// naming the bucket's stream, the copies it asked for and what the copy that was not current
// reported, with the context's error. It never hands the caller the bucket anyway: a start that
// does not come up is better than one that reads a stale "key not found" off a copy still
// catching up and asks GitHub for a redelivery it made. The caller's context ends, with
// context.DeadlineExceeded as its cause, once the start has read a copy as behind, so the row reads
// no clock and no load can end the context before the raise.
func TestARaiseWhoseCopiesNeverCatchUpFailsTheStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := answeredEnsureKeyValue(t, testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	// No shared wait: the parent of the caller's context, which the row ends itself at a fact; the start's guard is the give-up (answeredEnsureKeyValue).
	ctx, end := context.WithCancelCause(t.Context())
	defer end(nil)
	watcher := newRaiseWatcher(js, 3, 1<<30, func() { end(context.DeadlineExceeded) })
	_, err := answeredEnsureKeyValue(t, ctx, conn, watcher, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 3})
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

// A raise whose copies never report current, under a caller whose context never ends, fails the
// start at the start's hang guard rather than hanging it, and the error says so: the bucket's
// stream and the guard. The guard is shortened here (ensureKeyValue); EnsureKeyValue's is
// startHangGuard. It is long against a raise's answer (2.7 s at the slowest measured under load),
// so the guard passes in the wait for the copies, and the error that names them is held with the
// real guard by the held-election run of the issue's verification.
func TestARaiseThatNeverSettlesEndsAtTheHangGuard(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	if _, err := answeredEnsureKeyValue(t, testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: catchupBucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	watcher := newRaiseWatcher(js, 3, 1<<30, nil)
	// No shared wait: a caller whose context never ends, so the 5 s guard is the subject.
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

// A member that never applies a create is waited for until the caller's context ends, and the
// error carries both that end and the member's own answer, "bucket not found".
func TestAMemberThatNeverAppliesACreateEndsAtTheCallersContext(t *testing.T) {
	t.Parallel()
	// No shared wait: the parent of the row's 200 ms window, whose end is the subject.
	// A window, not a wait: the member never applies the create, and the context must end for the
	// wait to answer context.DeadlineExceeded with the member's own answer.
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
