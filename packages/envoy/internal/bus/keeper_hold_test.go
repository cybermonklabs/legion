package bus

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptOnFake is the keep clock of a keeper a test starts (WithKeepClock): a clocktest.Fake of that
// keeper's own, which nothing but the test moves. The keeper keeps the default period
// (defaultKeepInterval) and runs a pass only when the test moves its clock to the period it armed
// (keeperPasses, awaitKeptBy, startNextPass), so no pass comes on a span of the wall clock. Each
// call is a fake of its own: two keepers on one fake would arm their periods on it side by side,
// and a move to the earliest would drive one of them only.
func keptOnFake() ConnectOption {
	return WithKeepClock(clocktest.New(time.Now()))
}

// keepClockOf is the clocktest.Fake keeper keeps its period on (keptOnFake), failing the test by
// name when its period runs on another clock: nothing the test moves would ever bring its pass.
func keepClockOf(t *testing.T, keeper *Client) *clocktest.Fake {
	t.Helper()
	keeps, ok := keeper.keepClock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the keeper of client %q keeps its period on %T, want a clocktest.Fake of its own (keptOnFake)", keeper.name, keeper.keepClock)
	}
	return keeps
}

// toArmedPeriod moves keeps, a keeper's keep clock, to the period the keeper armed on it, when one
// is armed, and reports whether it moved. The keeper arms each period only once the pass before it
// has ended (keep), so the move never lands while a pass runs, and the keeper begins its next pass
// at once. It waits for nothing: the period is a channel timer, which the move fires with one send,
// and the question and the move are one hold of the fake's lock (SetWhen), so a read func of a
// testwait wait may call it.
func toArmedPeriod(keeps *clocktest.Fake) bool {
	_, moved := keeps.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
	return moved
}

// startNextPass waits until keeper has armed its next period, so the pass before it has ended, and
// moves its keep clock there, so the keeper begins its next pass; it does not wait for that pass.
func startNextPass(t *testing.T, keeper *Client) {
	t.Helper()
	keeps := keepClockOf(t, keeper)
	keeps.AwaitArmed(t, "the keeper's next period, armed once its pass before has ended", 1)
	toArmedPeriod(keeps)
}

// keeperPasses waits until the keeper of each of keepers has ended n passes begun after the call
// (Client.keepPasses): the counted event a test reads an absence after, since a pass that finds
// nothing to restore sends nothing and logs nothing. A keeper whose period runs on a clocktest.Fake
// (keptOnFake) runs a pass only when the test moves that clock, and arms each period only once the
// pass before it has ended (keep): the wait first waits until such a keeper has armed its next
// period, so a pass in flight at the call has ended, reads its count there, and then, at each ask
// its count has not grown by n yet, moves its clock to the period it armed (toArmedPeriod). Every
// pass so counted began after the count was read. A keeper that never counts a pass, as one that
// is not connected and skips each period, ends the test where the wait gives up, naming what it
// waited for. A keeper on another clock, as the wall clock with WithKeepInterval the keepers of
// stream_max_consumers_live_test.go keep, runs its passes by itself, and a pass in flight at the
// call may have read the stream before it, so the wait for such a keeper is for one pass more than
// n.
func keeperPasses(t *testing.T, keepers []*Client, n int) {
	t.Helper()
	for _, keeper := range keepers {
		if waiting := keeperHooksOf(keeper).waiting; waiting != nil {
			waiting()
		}
	}
	clocks := make([]*clocktest.Fake, len(keepers))
	from := make([]uint64, len(keepers))
	want := make([]uint64, len(keepers))
	for i, keeper := range keepers {
		want[i] = uint64(n) + 1
		if keeps, ok := keeper.keepClock.(*clocktest.Fake); ok {
			keeps.AwaitArmed(t, fmt.Sprintf("the next period of keeper %d of %d, armed once its pass in flight has ended", i+1, len(keepers)), 1)
			clocks[i], want[i] = keeps, uint64(n)
		}
		from[i] = keeper.keepPasses.Load()
	}
	testwait.Until(t, fmt.Sprintf("each of %d keepers to end %d passes begun after %v had ended", len(keepers), n, from), func() ([]uint64, bool) {
		ended := make([]uint64, len(keepers))
		all := true
		for i, keeper := range keepers {
			ended[i] = keeper.keepPasses.Load()
			if ended[i] >= from[i]+want[i] {
				continue
			}
			all = false
			if clocks[i] != nil {
				toArmedPeriod(clocks[i])
			}
		}
		return ended, all
	})
}

// keeperHooks are the hooks TestHoldKeeperUpdatesWaitsOutAKeeperPassBegunBeforeItsSwap sets for
// the keeper of the one client it starts (setKeeperHooks), each nil when not set. swapping runs in
// holdKeeperUpdates just before it swaps that client's JetStream context: the row holds a keeper
// pass begun there, with the context from before the swap. waiting runs as keeperPasses is about
// to wait for that client's passes, before it waits for the pass in flight to end: the row
// releases the pass it holds there, so that pass ends only while keeperPasses waits for it.
type keeperHooks struct {
	swapping, waiting func()
}

// keeperHooksByClient holds the hooks set for each client, keyed by that client, under
// keeperHooksMu: holdKeeperUpdates and keeperPasses run only the hooks of the clients they were
// handed, so the helpers of every other test, which run in parallel, run none of a row's hooks.
var (
	keeperHooksMu       sync.Mutex
	keeperHooksByClient = map[*Client]keeperHooks{}
)

// setKeeperHooks sets hooks for the keeper of client until the test ends.
func setKeeperHooks(t *testing.T, client *Client, hooks keeperHooks) {
	keeperHooksMu.Lock()
	keeperHooksByClient[client] = hooks
	keeperHooksMu.Unlock()
	t.Cleanup(func() {
		keeperHooksMu.Lock()
		delete(keeperHooksByClient, client)
		keeperHooksMu.Unlock()
	})
}

// keeperHooksOf is the hooks set for the keeper of client, none when no row set any.
func keeperHooksOf(client *Client) keeperHooks {
	keeperHooksMu.Lock()
	defer keeperHooksMu.Unlock()
	return keeperHooksByClient[client]
}

// heldBucketReads holds every read of stream, once armed, until resume closes, and closes entered
// at the first it holds: a keeper pass that reads it then waits there, sending its read again each
// time its read limit passes (readAgain), until the test resumes it.
type heldBucketReads struct {
	nats.JetStreamContext
	stream  string
	armed   atomic.Bool
	entered chan struct{}
	first   sync.Once
	resume  chan struct{}
}

func (js *heldBucketReads) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if stream == js.stream && js.armed.Load() {
		js.first.Do(func() { close(js.entered) })
		<-js.resume
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

// holdKeeperUpdates returns only once every keeper pass begun before its swap has ended: a pass
// takes its client's JetStream context once, as it starts, so one that began before the swap still
// writes through the context with no hold, and it could put back the update the test makes next
// before the test's read of it came back. The row's keeper keeps its period on a fake clock of its
// own (keptOnFake), so a pass begins only when the row moves that clock. At the swap
// (keeperHooks.swapping) the row starts holding the keeper's reads of a bucket, moves the clock to
// the period the keeper armed, and waits until that pass is held in one; it releases the pass only
// from inside a wait for passes that comes after the swap (keeperHooks.waiting). So a
// holdKeeperUpdates with no wait, or with its wait before the swap, returns while that pass is
// still held, and the row fails by name; no span decides it. The hooks are the row's client's
// alone (setKeeperHooks), so the row runs beside every other test that holds a keeper's updates or
// counts its passes.
func TestHoldKeeperUpdatesWaitsOutAKeeperPassBegunBeforeItsSwap(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_keeper_held_pass"
	cluster, _ := startClusterJetStream(t)
	client := startOnCluster(t, cluster, WithReplicas(3), WithKeptBuckets(bucket), keptOnFake(), heldKeeperStepGuard(t))
	if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("open %s at three copies: %v", bucket, err)
	}
	held := &heldBucketReads{stream: "KV_" + bucket, entered: make(chan struct{}), resume: make(chan struct{})}
	release := sync.OnceFunc(func() { close(held.resume) })
	t.Cleanup(release)
	client.mu.Lock()
	held.JetStreamContext = client.js
	client.js = held
	client.mu.Unlock()

	var endedBefore atomic.Uint64
	setKeeperHooks(t, client, keeperHooks{
		swapping: func() {
			held.armed.Store(true)
			startNextPass(t, client)
			testwait.Receive(t, "the keeper pass begun before the swap to begin its read of KV_"+bucket, held.entered)
			endedBefore.Store(client.keepPasses.Load())
		},
		waiting: func() {
			client.mu.Lock()
			swapped := client.js != nats.JetStreamContext(held)
			client.mu.Unlock()
			if held.armed.Load() && swapped {
				release()
			}
		},
	})
	open := holdKeeperUpdates(t, client)
	defer open()
	if ended := client.keepPasses.Load(); ended <= endedBefore.Load() {
		t.Fatalf("holdKeeperUpdates returned while the keeper pass begun before its swap was still running: %d passes ended, as when that pass began", ended)
	}
}

// heldFor waits for passes passes of each of keepers, one at a time (keeperPasses, which drives
// each pass of a keeper on a fake keep clock), and fails the test when, after any of them, still
// stops reporting that the stream is as it was left.
func heldFor(t *testing.T, keepers []*Client, js nats.JetStreamContext, stream, what string, passes int, still func(*nats.StreamInfo) bool) {
	t.Helper()
	for range passes {
		keeperPasses(t, keepers, 1)
		if info := readStream(t, js, stream); !still(info) {
			t.Fatalf("%s: %s changed: %+v", stream, what, info.Config)
		}
	}
}

// interleavedJetStream runs another program's write in the middle of one program's read and write
// of the stream: firstRead, when set, answers its first StreamInfo in place of the server, a read
// the test made before that write, and beforeUpdate runs just before its first UpdateStream is
// sent, once and only when set. It counts the stream updates sent through it.
type interleavedJetStream struct {
	nats.JetStreamContext
	firstRead            *nats.StreamInfo
	beforeUpdate         func()
	readOnce, updateOnce sync.Once
	updates              atomic.Int32
	// updateErr is the server's answer to the last update sent through the wrapper: nil when the
	// update was applied, an unanswered wait when nats-server never answered it.
	updateErr atomic.Pointer[error]
}

func (js *interleavedJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	var stale *nats.StreamInfo
	js.readOnce.Do(func() { stale = js.firstRead })
	if stale != nil {
		return stale, nil
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func (js *interleavedJetStream) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.beforeUpdate != nil {
		js.updateOnce.Do(js.beforeUpdate)
	}
	js.updates.Add(1)
	info, err := js.JetStreamContext.UpdateStream(cfg, opts...)
	js.updateErr.Store(&err)
	return info, err
}

// holdKeeperUpdates holds the first stream update the keeper of each of keepers sends until the
// func it returns runs, which a test runs once its own update of what those keepers restore has
// been read back (testnats.UpdateStream): a keeper that put the update back before a read of it
// came back would leave no read that ever shows it, and the read-back would fail the test at its
// deadline. The keeper waits inside a step of its pass for as long as the read-back takes, which a
// loaded machine can make longer than a start's step guard (startHangGuard, 36 s): each keeper
// passed here is started with heldKeeperStepGuard, so its step's guard ends where the test's own
// waits give up, and not at that. A pass takes its client's JetStream context once, as it starts
// (keepPass), so this waits for one whole pass after the swap (keeperPasses, which moves the fake
// keep clock of a keeper started with keptOnFake to bring it): every pass that reads the update
// holds the gated context. The hold ends on every way out of the test, before a client's close
// waits for its keeper.
func holdKeeperUpdates(t *testing.T, keepers ...*Client) func() {
	t.Helper()
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	for _, keeper := range keepers {
		if swapping := keeperHooksOf(keeper).swapping; swapping != nil {
			swapping()
		}
		keeper.mu.Lock()
		keeper.js = &interleavedJetStream{JetStreamContext: keeper.js, beforeUpdate: func() { <-gate }}
		keeper.mu.Unlock()
	}
	keeperPasses(t, keepers, 1)
	return open
}

// heldKeeperStepGuard is the step guard of a keeper whose update holdKeeperUpdates holds
// (withKeeperStepGuard): what is left, as the keeper starts, until the test's own waits give up
// (testwait.GiveUpAt), so no guard ends a step before the test's read-back has given up and named
// what it waited for; a step that outlasts the test is ended by the client's close at the test's
// end. The guard is a duration, and a duration cannot say "none", so under -timeout 0, whose waits
// have no end, it is a day in place of none. Past the give-up it is no span, which the keeper
// takes as startHangGuard's, and the test's next wait fails at once.
func heldKeeperStepGuard(t *testing.T) ConnectOption {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return withKeeperStepGuard(time.Until(end))
	}
	return withKeeperStepGuard(24 * time.Hour)
}
