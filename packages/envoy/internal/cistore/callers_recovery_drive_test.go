package cistore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recoveryDebounce is the summarizer's debounce in these rows: a record is due a second after its
// last event, and a claim that waits for no GitHub read is stale two seconds after it was taken.
const recoveryDebounce = time.Second

// recoveryRig is a listener's CI store on a client that connects through a reply hold
// (testnats.ReplyHold), tied to the client's connection as cmd/listener ties its caches
// (hookListenerKVWatchers: Disconnected at a disconnect, Rewatch at each reconnect), with the
// summarizer of its summary loop, the publisher the passes publish to and the log they write. The
// store stamps its records and claims on fake (stampsOn), and each pass runs at fake's moment, which
// only the row moves. rewatched hears each Rewatch the reconnect hook ends: a Rewatch gives up on
// every KV call still waiting (kvCall), so a pass the row runs once the client is back waits for it.
type recoveryRig struct {
	hold      *testnats.ReplyHold
	conn      *natsgo.Conn
	fake      *clocktest.Fake
	store     *Store
	z         *summarizer
	pub       *recPub
	logs      *logtest.Buffer
	logger    *logging.Logger
	rewatched chan struct{}
}

func newRecoveryRig(t *testing.T, verify bool) *recoveryRig {
	t.Helper()
	return newRecoveryRigOn(t, verify, func(fake *clocktest.Fake) clock.Clock { return stampsOn(t, fake) })
}

// newRecoveryRigOn is newRecoveryRig whose store runs on the clock on builds from the rig's fake.
func newRecoveryRigOn(t *testing.T, verify bool, on func(*clocktest.Fake) clock.Clock) *recoveryRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	fake := verifyFake()
	store := openStore(t, bustest.Fixture(client.Conn), WithVerify(verify), WithClock(on(fake)))
	client.AddDisconnectHook(store.Disconnected)
	rewatched := make(chan struct{}, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		err := store.Rewatch(ctx, conn)
		select {
		case rewatched <- struct{}{}:
		default:
		}
		return err
	})
	logs := &logtest.Buffer{}
	return &recoveryRig{
		hold: hold, conn: client.Connection(), fake: fake, store: store,
		z: testSummarizer(store, recoveryDebounce), pub: &recPub{},
		logs: logs, logger: logging.NewWithWriter("test", logs), rewatched: rewatched,
	}
}

// ready records one finished check of h, so h's record is ready to settle once it is quiet for the
// debounce, and waits until the store's copy holds it. It answers the record as stored.
func (r *recoveryRig) ready(t *testing.T, h head) State {
	t.Helper()
	if err := record(r.store, h.check("ci-ok", 901, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("record the head: %v", err)
	}
	return cachedAsStored(t, r.store, h)
}

// pass runs one pass of the summarizer at the fake's moment, to pub, and answers whether it asks
// the loop for a next pass and the moment it asks for (StartSummaryLoop arms it).
func (r *recoveryRig) pass(pub Publisher) (int64, bool) {
	_, next, ok := r.z.pass(context.Background(), pub, r.logger, r.fake.Now().UnixMilli())
	return next, ok
}

// holding holds the replies to the requests whose subject starts with prefix from now on.
func (r *recoveryRig) holding(prefix string) <-chan *testnats.HeldReplies {
	held := make(chan *testnats.HeldReplies, 1)
	held <- r.hold.Hold(prefix)
	return held
}

// lose runs run while a hold the row armed (held) withholds the reply of a call run makes, cuts the
// connection once the reply is withheld, and waits for run to end while the cut refuses every
// reconnect: a call that waited for its connection would hold run there, and the row gives up. It
// then restores the hold and waits for the client to reconnect and for the store's Rewatch.
func (r *recoveryRig) lose(t *testing.T, what string, held <-chan *testnats.HeldReplies, run func()) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		run()
	}()
	var withheld <-chan struct{}
	testwait.Until(t, "the hold to withhold the reply of "+what, func() (struct{}, bool) {
		if withheld == nil {
			select {
			case replies := <-held:
				withheld = replies.Withheld()
			case <-ended:
				t.Fatalf("the pass ended before the hold was armed for %s", what)
			default:
				return struct{}{}, false
			}
		}
		select {
		case <-withheld:
			return struct{}{}, true
		case <-ended:
			t.Fatalf("the pass ended before the hold withheld the reply of %s", what)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	testwait.Receive(t, "the end of the pass whose "+what+" the drop lost", ended)
	if r.conn.IsConnected() {
		t.Fatalf("the connection was back before the pass whose %s the drop lost ended", what)
	}
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	testwait.Receive(t, "the reconnect hook's Rewatch of the store", r.rewatched)
}

// requireWarnedLoss fails unless the passes logged msg exactly once, at WARN, naming the loss of a
// request with its connection.
func (r *recoveryRig) requireWarnedLoss(t *testing.T, msg string) {
	t.Helper()
	lines := warnings(r.logs, msg)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || !strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the passes logged %q %d times, want once at WARN naming %q:\n%s", msg, len(lines), bus.ErrRequestLostWithConnection, r.logs)
	}
}

// requirePublished fails unless pub holds n settlements of the head.
func requirePublished(t *testing.T, pub *recPub, n int, when string) {
	t.Helper()
	if got := pub.count(); got != n {
		t.Fatalf("%s the summary loop published %d settlements, want %d", when, got, n)
	}
}

// errPublicationRefusedByTheRow is the failure of the first publication of a row whose
// publication fails (armingOnce).
var errPublicationRefusedByTheRow = errors.New("the row's publisher failed this publication")

// armingOnce is a publisher whose first publication arms the rig's hold on prefix, so the pass's
// next call on prefix is the call whose reply the hold withholds: where that publication fails
// (fails) or published refuses it as NATS refuses a settlement, the release of the claim it held;
// where it lands, the mark of its settlement. Every publication that does not fail goes to
// published.
type armingOnce struct {
	mu        sync.Mutex
	r         *recoveryRig
	prefix    string
	held      chan *testnats.HeldReplies
	fails     bool
	armed     bool
	published *recPub
}

func (p *armingOnce) Publish(e contracts.Envelope) error {
	p.mu.Lock()
	first := !p.armed
	p.armed = true
	p.mu.Unlock()
	if first {
		p.held <- p.r.hold.Hold(p.prefix)
		if p.fails {
			return errPublicationRefusedByTheRow
		}
	}
	return p.published.Publish(e)
}

// A compare-and-swap of a head's record that a pass of the summary loop makes (Store.casState),
// whose record read (Store.casRecord's bus.KeyValue.Get) or whose update (bus.KeyValue.Update) the
// drop of its connection lost, is answered by its caller in the pass, which logs it at WARN and
// leaves the record as the loss left it; a later pass looks at the record again and reads it
// afresh, so the head settles. The row's hold withholds that call's reply, cuts the connection
// and refuses every reconnect until the pass has ended, so a pass that waited for its connection
// never ends and the row gives up; each pass after it runs at a moment the row sets on the store's
// fake, as the loop's next pass would.
//
//   - The claim (settle, Store.ClaimSettlement): "checks claim failed". A lost read wrote nothing,
//     and the next pass claims and publishes. A lost update landed: the next pass, within the
//     claim's window, writes no claim over it, and once the window has passed the loop reclaims the
//     claim (Store.ReclaimSettlement) and a pass after that publishes.
//   - The reclaim of a stale claim (settle): "checks reclaim failed". A lost read left the claim,
//     which the next pass reclaims, and the pass after it publishes. A lost update landed, and the
//     next pass claims the record it left and publishes.
//   - The release of the claim after a failed publication (publish, Store.ReleaseClaim): "checks
//     release failed". A lost read left the claim, which the loop reclaims once its window has
//     passed, and a pass after that publishes. A lost update landed, and the next pass claims the
//     record it left and publishes.
//   - The mark of a settlement the pass published (publish, Store.MarkSettled): "checks
//     mark-settled failed". A lost read left the claim and marked no settlement: the loop reclaims
//     the claim once its window has passed, and a pass after that publishes the head again and
//     marks it settled. A lost update landed, and no pass publishes the settled head again.
//   - The release of the claim of a settlement NATS refuses at every attempt (publish,
//     Store.ReleaseClaim): "checks release failed", the record not marked overflowed. A lost read
//     left the claim, which the loop reclaims once its window has passed; a lost update landed.
//     Either way a pass after that is refused again, lets the claim go and marks the record
//     overflowed.
//   - The overflow mark of that settlement, after its release (publish, Store.markOverflowed):
//     "checks overflow not recorded". A lost read left the record released and unmarked, and the
//     next pass is refused again, lets the claim go and marks it. A lost update landed, and no pass
//     tries the overflowed record again.
//   - The give-up's stop of an episode whose request Dispatch deleted unanswered (giveUp,
//     Store.stopVerify): "checks verify give-up not written", the wait kept due again a second on.
//     A lost read left the claim, and that look gives the episode up and logs its ERROR. A lost
//     update landed the stop, and that look finds it landed, drops the wait and logs the give-up's
//     ERROR. Either way the ERROR is logged once.
//   - The refresh of a verify claim at its request's timeout (checkVerify, Store.refreshClaim):
//     "checks verify claim not refreshed", the wait kept. A lost read left the claim as it was,
//     which has run out its life by the wait's next timeout, and that look takes the claim again.
//     A lost update landed: the next look finds the claim no longer as the wait last wrote it and
//     drops the wait, and once the landed claim's window has passed the loop takes it over
//     (Store.TakeOverClaim) and waits on the episode's same request.
//   - The take of a verify claim that has run out its life, at a look the loop came to late
//     (checkVerify, Store.refreshClaim): "checks verify claim not refreshed", the wait kept due
//     again a second on. A lost read left the claim as it was, and that look takes it again. A
//     lost update landed: that look finds the claim no longer as the wait last wrote it and drops
//     the wait, and once the landed claim's window has passed the loop takes it over and waits on
//     the episode's same request.
//   - The takeover of a verify claim whose summary loop stopped, by a loop started on the store
//     once the claim has run out its life (settle, Store.TakeOverClaim): "checks claim takeover
//     failed". A lost read left the claim as the stopped loop wrote it, and the next pass takes it
//     over and waits on the episode's same request. A lost update landed: the passes within the
//     landed claim's window hold no wait, and once it has passed the loop takes the claim over
//     again and waits on the episode's same request.
//   - The release of a verify claim whose record overflowed under it (checkVerify,
//     Store.ReleaseClaim): "checks release failed", the wait kept due again a second on. A lost
//     read left the claim, which that look releases; a lost update landed, and that look finds no
//     claim and drops the wait. Either way the claim ends released, and the held line names no
//     claim.
//
// The controls are a summary loop that looks no more at a record whose claim, reclaim, release,
// mark, overflow mark or takeover failed (the key left out of the pass's requeue and of every later
// filing), under which each claim, reclaim and release row publishes nothing, the mark row's lost
// read publishes no second settlement, the refused settlement's release rows and its overflow mark
// row's lost read never mark the record overflowed and the takeover rows take no claim over; a
// summary loop whose every reader ignores a record's settlement mark (schedule's, due's and
// ClaimStillHeld's), under which the mark row's lost update publishes the head again; a
// SettlementReady that ignores an overflow, under which the overflow mark row's lost update is
// refused again; a settle that takes no claim over (settle's TakeOverClaim arm taken out), under
// which the take row's lost update reclaims the claim and asks a new request; a look whose failed
// release of an overflowed record's claim forgets its wait (checkVerify's retry taken out), under
// which neither release row keeps the wait; a look that logs no give-up whose stop it finds
// landed (checkVerify's stopLanded arm taken out), under which the give-up's lost update logs no
// ERROR; a give-up whose failed stop forgets its wait, under which the give-up's lost read never
// gives the episode up; a look whose failed refresh at the timeout forgets its wait, under which
// the refresh's lost read never takes the claim again; a look whose failed take of a run-out claim
// forgets its wait, under which the take's lost read never takes the claim again; and a look that
// keeps a wait whose claim the record no longer carries as the wait wrote it (checkVerify's
// claimHeldFor drop taken out), under which the refresh's lost update keeps the wait.
func TestASummaryPassWhoseRecordCompareAndSwapLostItsConnectionWarnsAndALaterPassSettlesTheHead(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "47", "4747474747474747474747474747474747474747"}
	type loss struct {
		name   string
		prefix string
		read   bool
	}
	losses := []loss{
		{name: "its record read", prefix: ciGet(h.key()), read: true},
		{name: "its update", prefix: ciWrites + h.key()},
	}
	window := 2 * recoveryDebounce
	// refusedSettles runs the passes after a loss in a settlement NATS refuses: a millisecond on,
	// past the window of the claim taken at claimedAt, and a millisecond after that. It fails unless
	// the passes logged refusals refusals in all and the record ends overflowed with no claim.
	refusedSettles := func(t *testing.T, r *recoveryRig, claimedAt time.Time, refusals int) {
		t.Helper()
		r.fake.Advance(time.Millisecond)
		r.pass(r.pub)
		r.fake.Set(claimedAt.Add(window + time.Millisecond))
		r.pass(r.pub)
		r.fake.Advance(time.Millisecond)
		r.pass(r.pub)
		settled := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if lines := warnings(r.logs, "checks settlement refused"); len(lines) != refusals || !settled.Overflowed || settled.Claim != nil {
			t.Fatalf("once the claim's window had passed the loop logged %d refusals and left the record overflowed %v with the claim %+v, want %d refusals, overflowed and no claim:\n%s",
				len(lines), settled.Overflowed, settled.Claim, refusals, r.logs)
		}
		requirePublished(t, r.pub, 0, "of a settlement NATS refuses")
	}
	for _, caller := range []struct {
		name   string
		verify bool
		run    func(t *testing.T, r *recoveryRig, lost loss)
	}{
		{"the claim (Store.ClaimSettlement)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.lose(t, "the claim's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks claim failed")
			requirePublished(t, r.pub, 0, "in the pass whose claim the drop lost")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim != nil {
					t.Fatalf("a claim whose read the drop lost wrote %+v", stored.Claim)
				}
				r.fake.Advance(time.Millisecond)
				r.pass(r.pub)
				requirePublished(t, r.pub, 1, "in the pass after the lost read")
				return
			}
			if stored.Claim == nil {
				t.Fatal("the claim whose reply the drop lost did not land")
			}
			waitCached(t, r.store, h.key(), func(st State) bool { return st.Claim != nil })
			r.fake.Advance(time.Millisecond)
			r.pass(r.pub)
			requirePublished(t, r.pub, 0, "within the landed claim's window")
			if again := getState(t, r.store, h.owner, h.repo, h.number, h.sha); again.Claim == nil || *again.Claim != *stored.Claim {
				t.Fatalf("the pass within the landed claim's window left the claim %+v, want the landed one, %+v", again.Claim, stored.Claim)
			}
			r.fake.Set(time.UnixMilli(stored.Claim.ClaimedAt).Add(window + time.Millisecond))
			r.pass(r.pub)
			r.fake.Advance(time.Millisecond)
			r.pass(r.pub)
			requirePublished(t, r.pub, 1, "once the landed claim's window had passed")
		}},
		{"the reclaim of a stale claim (Store.ReclaimSettlement)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			st := r.ready(t, h)
			setClaim(t, r.store, h.owner, h.repo, h.number, h.sha, &SettlementClaim{Hash: st.Hash(), Generation: st.Generation, ClaimedAt: r.fake.Now().UnixMilli()})
			r.fake.Advance(window + time.Millisecond)
			r.lose(t, "the reclaim's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks reclaim failed")
			requirePublished(t, r.pub, 0, "in the pass whose reclaim the drop lost")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim == nil {
					t.Fatal("a reclaim whose read the drop lost let the claim go")
				}
				r.fake.Advance(time.Millisecond)
				r.pass(r.pub)
				r.fake.Advance(time.Millisecond)
				r.pass(r.pub)
				requirePublished(t, r.pub, 1, "in the two passes after the lost read")
				return
			}
			if stored.Claim != nil || stored.Generation != st.Generation+1 {
				t.Fatalf("the reclaim whose reply the drop lost left the claim %+v at generation %d, want it landed: no claim, generation %d", stored.Claim, stored.Generation, st.Generation+1)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim == nil && cached.Generation == stored.Generation })
			r.fake.Advance(time.Millisecond)
			r.pass(r.pub)
			requirePublished(t, r.pub, 1, "in the pass after the landed reclaim")
		}},
		{"the release after a failed publication (Store.ReleaseClaim)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			st := r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			failing := &armingOnce{r: r, prefix: lost.prefix, held: make(chan *testnats.HeldReplies, 1), fails: true, published: r.pub}
			r.lose(t, "the release's "+lost.name, failing.held, func() { r.pass(failing) })
			if lines := warnings(r.logs, "checks publish failed"); len(lines) != 1 {
				t.Fatalf("the pass logged %d failed publications, want the row's one:\n%s", len(lines), r.logs)
			}
			r.requireWarnedLoss(t, "checks release failed")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim == nil {
					t.Fatal("a release whose read the drop lost let the claim go")
				}
				r.fake.Advance(time.Millisecond)
				r.pass(failing)
				requirePublished(t, r.pub, 0, "within the claim's window")
				r.fake.Set(time.UnixMilli(stored.Claim.ClaimedAt).Add(window + time.Millisecond))
				r.pass(failing)
				r.fake.Advance(time.Millisecond)
				r.pass(failing)
				requirePublished(t, r.pub, 1, "once the claim's window had passed")
				return
			}
			if stored.Claim != nil || stored.Generation != st.Generation+1 {
				t.Fatalf("the release whose reply the drop lost left the claim %+v at generation %d, want it landed: no claim, generation %d", stored.Claim, stored.Generation, st.Generation+1)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim == nil && cached.Generation == stored.Generation })
			r.fake.Advance(time.Millisecond)
			r.pass(failing)
			requirePublished(t, r.pub, 1, "in the pass after the landed release")
		}},
		{"the mark of a published settlement (Store.MarkSettled)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			claimedAt := r.fake.Now()
			marking := &armingOnce{r: r, prefix: lost.prefix, held: make(chan *testnats.HeldReplies, 1), published: r.pub}
			r.lose(t, "the mark's "+lost.name, marking.held, func() { r.pass(marking) })
			r.requireWarnedLoss(t, "checks mark-settled failed")
			requirePublished(t, r.pub, 1, "in the pass whose mark the drop lost")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			published := 2
			if lost.read {
				if stored.Claim == nil || stored.SettledEmitted {
					t.Fatalf("a mark whose read the drop lost left the claim %+v and settled %v, want the claim and no settlement marked", stored.Claim, stored.SettledEmitted)
				}
			} else {
				if stored.Claim != nil || !stored.SettledEmitted {
					t.Fatalf("the mark whose reply the drop lost left the claim %+v and settled %v, want it landed: no claim, settled", stored.Claim, stored.SettledEmitted)
				}
				waitCached(t, r.store, h.key(), func(cached State) bool { return cached.SettledEmitted })
				published = 1
			}
			r.fake.Advance(time.Millisecond)
			r.pass(marking)
			requirePublished(t, r.pub, 1, "within the claim's window")
			r.fake.Set(claimedAt.Add(window + time.Millisecond))
			r.pass(marking)
			r.fake.Advance(time.Millisecond)
			r.pass(marking)
			requirePublished(t, r.pub, published, "once the claim's window had passed")
			if settled := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !settled.SettledEmitted || settled.Claim != nil {
				t.Fatalf("the passes after the lost mark left the record settled %v with the claim %+v, want it marked settled", settled.SettledEmitted, settled.Claim)
			}
		}},
		{"the release of a claim whose settlement NATS refuses (Store.ReleaseClaim)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			claimedAt := r.fake.Now()
			r.pub.setErr(bus.ErrTooLarge)
			refusing := &armingOnce{r: r, prefix: lost.prefix, held: make(chan *testnats.HeldReplies, 1), published: r.pub}
			r.lose(t, "the release's "+lost.name, refusing.held, func() { r.pass(refusing) })
			r.requireWarnedLoss(t, "checks release failed")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if (stored.Claim != nil) != lost.read || stored.Overflowed {
				t.Fatalf("a release whose %s the drop lost left the claim %+v and overflowed %v, want the claim held only where the read was lost, and the record not marked", lost.name, stored.Claim, stored.Overflowed)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return (cached.Claim != nil) == lost.read })
			refusedSettles(t, r, claimedAt, 2)
		}},
		{"the overflow mark of a settlement NATS refuses (Store.markOverflowed)", false, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			claimedAt := r.fake.Now()
			r.pub.setErr(bus.ErrTooLarge)
			// The pass's claim, release and overflow mark swap the record in turn: a lost read of the
			// mark is armed at the release's swap, after the release's read, and a lost update at the
			// mark's own.
			arm := 3
			if lost.read {
				arm = 2
			}
			held := make(chan *testnats.HeldReplies, 1)
			swaps := 0
			r.store.casHook = func(string) {
				if swaps++; swaps == arm {
					held <- r.hold.Hold(lost.prefix)
				}
			}
			r.lose(t, "the overflow mark's "+lost.name, held, func() { r.pass(r.pub) })
			r.store.casHook = nil
			r.requireWarnedLoss(t, "checks overflow not recorded")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if stored.Claim != nil || stored.Overflowed == lost.read {
				t.Fatalf("an overflow mark whose %s the drop lost left the claim %+v and overflowed %v, want the claim let go and the record overflowed only where the mark landed", lost.name, stored.Claim, stored.Overflowed)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim == nil && cached.Overflowed == stored.Overflowed })
			refusals := 1
			if lost.read {
				refusals = 2
			}
			refusedSettles(t, r, claimedAt, refusals)
		}},
		{"the give-up's stop (Store.stopVerify)", true, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.pass(r.pub)
			wait, waiting := r.z.waitOf(h.key())
			if !waiting || wait.requested == 0 {
				t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", wait, waiting)
			}
			if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), verifyKey(h.owner, h.repo, h.number, h.sha)); err != nil {
				t.Fatalf("delete the verify request as Dispatch deletes one it gave up: %v", err)
			}
			r.fake.Advance(verifyTimeout)
			r.lose(t, "the give-up's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks verify give-up not written")
			const gaveUp = "checks verify gave up; the head is not announced until Dispatch answers a later episode"
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim == nil || stored.VerifyStops != 0 {
					t.Fatalf("a stop whose read the drop lost left the claim %+v and %d stops, want the claim and none", stored.Claim, stored.VerifyStops)
				}
			} else {
				if stored.Claim != nil || stored.VerifyStops != 1 {
					t.Fatalf("the stop whose reply the drop lost left the claim %+v and %d stops, want it landed: no claim and one stop", stored.Claim, stored.VerifyStops)
				}
				waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim == nil })
			}
			if lines := warnings(r.logs, gaveUp); len(lines) != 0 {
				t.Fatalf("the pass whose stop the drop lost logged %d give-ups, want none yet", len(lines))
			}
			r.fake.Advance(authorizationRetry)
			r.pass(r.pub)
			r.fake.Advance(authorizationRetry)
			r.pass(r.pub)
			stopped := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lines := warnings(r.logs, gaveUp); len(lines) != 1 || stopped.Claim != nil || stopped.VerifyStops != 1 {
				t.Fatalf("the looks after a stop that lost %s with its connection logged %d give-ups and left the claim %+v and %d stops, want one give-up, no claim and one stop:\n%s",
					lost.name, len(lines), stopped.Claim, stopped.VerifyStops, r.logs)
			}
		}},
		{"the refresh at a request's timeout (Store.refreshClaim)", true, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.pass(r.pub)
			asked, waiting := r.z.waitOf(h.key())
			if !waiting || asked.requested == 0 {
				t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", asked, waiting)
			}
			r.fake.Advance(verifyTimeout)
			r.lose(t, "the refresh's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks verify claim not refreshed")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim == nil || stored.Claim.ClaimedAt != asked.claimedAt {
					t.Fatalf("a refresh whose read the drop lost left the claim %+v, want it as the wait wrote it at %d", stored.Claim, asked.claimedAt)
				}
				r.fake.Advance(verifyTimeout)
				r.pass(r.pub)
				taken := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				wait, waiting := r.z.waitOf(h.key())
				if now := r.fake.Now().UnixMilli(); taken.Claim == nil || taken.Claim.ClaimedAt != now || !waiting || wait.claimedAt != now || wait.requested != asked.requested {
					t.Fatalf("the look at the next timeout left the claim %+v and the wait %+v (%v), want the claim taken again at %d and the wait on request %d",
						taken.Claim, wait, waiting, now, asked.requested)
				}
				return
			}
			if stored.Claim == nil || stored.Claim.ClaimedAt == asked.claimedAt {
				t.Fatalf("the refresh whose reply the drop lost left the claim %+v, want it landed past %d", stored.Claim, asked.claimedAt)
			}
			landed := *stored.Claim
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim != nil && cached.Claim.ClaimedAt == landed.ClaimedAt })
			r.fake.Advance(time.Millisecond)
			r.pass(r.pub)
			if wait, waiting := r.z.waitOf(h.key()); waiting {
				t.Fatalf("the look after the landed refresh kept the wait %+v, which no longer names the claim the record carries", wait)
			}
			r.fake.Set(time.UnixMilli(landed.ClaimedAt).Add(verifyClaimWindow + time.Millisecond))
			r.pass(r.pub)
			taken := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			wait, waiting := r.z.waitOf(h.key())
			if taken.Claim == nil || taken.Claim.ID != landed.ID || taken.Claim.ClaimedAt <= landed.ClaimedAt || !waiting || wait.requested != asked.requested {
				t.Fatalf("once the landed claim's window had passed the loop left the claim %+v and the wait %+v (%v), want the claim taken over and the wait on request %d:\n%s",
					taken.Claim, wait, waiting, asked.requested, r.logs)
			}
		}},
		{"the take of a run-out claim (Store.refreshClaim)", true, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.pass(r.pub)
			asked, waiting := r.z.waitOf(h.key())
			if !waiting || asked.requested == 0 {
				t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", asked, waiting)
			}
			r.fake.Set(time.UnixMilli(asked.claimedAt).Add(verifyClaimWindow - claimMargin + 15*time.Second))
			r.lose(t, "the take's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks verify claim not refreshed")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if lost.read {
				if stored.Claim == nil || stored.Claim.ClaimedAt != asked.claimedAt {
					t.Fatalf("a take whose read the drop lost left the claim %+v, want it as the wait wrote it at %d", stored.Claim, asked.claimedAt)
				}
				r.fake.Advance(authorizationRetry)
				r.pass(r.pub)
				taken := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				wait, waiting := r.z.waitOf(h.key())
				if now := r.fake.Now().UnixMilli(); taken.Claim == nil || taken.Claim.ClaimedAt != now || !waiting || wait.claimedAt != now || wait.requested != asked.requested {
					t.Fatalf("the look a second after the lost read left the claim %+v and the wait %+v (%v), want the claim taken again at %d and the wait on request %d",
						taken.Claim, wait, waiting, now, asked.requested)
				}
				return
			}
			if stored.Claim == nil || stored.Claim.ClaimedAt == asked.claimedAt {
				t.Fatalf("the take whose reply the drop lost left the claim %+v, want it landed past %d", stored.Claim, asked.claimedAt)
			}
			landed := *stored.Claim
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim != nil && cached.Claim.ClaimedAt == landed.ClaimedAt })
			r.fake.Advance(authorizationRetry)
			r.pass(r.pub)
			if wait, waiting := r.z.waitOf(h.key()); waiting {
				t.Fatalf("the look a second after the landed take kept the wait %+v, which no longer names the claim the record carries", wait)
			}
			r.fake.Set(time.UnixMilli(landed.ClaimedAt).Add(verifyClaimWindow + time.Millisecond))
			r.pass(r.pub)
			taken := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			wait, waiting := r.z.waitOf(h.key())
			if taken.Claim == nil || taken.Claim.ID != landed.ID || taken.Claim.ClaimedAt <= landed.ClaimedAt || !waiting || wait.requested != asked.requested {
				t.Fatalf("once the landed take's window had passed the loop left the claim %+v and the wait %+v (%v), want the claim taken over and the wait on request %d:\n%s",
					taken.Claim, wait, waiting, asked.requested, r.logs)
			}
		}},
		{"the takeover of a verify claim a stopped loop left (Store.TakeOverClaim)", true, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.pass(r.pub)
			asked, waiting := r.z.waitOf(h.key())
			if !waiting || asked.requested == 0 {
				t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", asked, waiting)
			}
			r.store.detachSummary()
			r.z = newSummarizer(r.store, recoveryDebounce)
			r.store.attachSummary()
			r.fake.Set(time.UnixMilli(asked.claimedAt).Add(verifyClaimWindow + time.Millisecond))
			r.lose(t, "the takeover's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks claim takeover failed")
			stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			takenAt := r.fake.Now().Add(time.Millisecond)
			if lost.read {
				if stored.Claim == nil || stored.Claim.ClaimedAt != asked.claimedAt {
					t.Fatalf("a takeover whose read the drop lost left the claim %+v, want it as the stopped loop wrote it at %d", stored.Claim, asked.claimedAt)
				}
			} else {
				if stored.Claim == nil || stored.Claim.ID != asked.claimID || stored.Claim.ClaimedAt == asked.claimedAt {
					t.Fatalf("the takeover whose reply the drop lost left the claim %+v, want it landed past %d", stored.Claim, asked.claimedAt)
				}
				landed := *stored.Claim
				waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Claim != nil && cached.Claim.ClaimedAt == landed.ClaimedAt })
				r.fake.Advance(time.Millisecond)
				r.pass(r.pub)
				if wait, waiting := r.z.waitOf(h.key()); waiting {
					t.Fatalf("within the landed takeover's window the loop holds the wait %+v, want none until the claim runs out", wait)
				}
				takenAt = time.UnixMilli(landed.ClaimedAt).Add(verifyClaimWindow + time.Millisecond)
			}
			r.fake.Set(takenAt)
			r.pass(r.pub)
			taken := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			wait, waiting := r.z.waitOf(h.key())
			if now := r.fake.Now().UnixMilli(); taken.Claim == nil || taken.Claim.ID != asked.claimID || taken.Claim.ClaimedAt != now || !waiting || wait.claimedAt != now || wait.requested != asked.requested {
				t.Fatalf("the pass after the lost takeover left the claim %+v and the wait %+v (%v), want the claim taken over at %d and the wait on request %d",
					taken.Claim, wait, waiting, now, asked.requested)
			}
		}},
		{"the release of a verify claim its record overflowed under (Store.ReleaseClaim)", true, func(t *testing.T, r *recoveryRig, lost loss) {
			r.ready(t, h)
			r.fake.Advance(recoveryDebounce)
			r.pass(r.pub)
			if wait, waiting := r.z.waitOf(h.key()); !waiting || wait.requested == 0 {
				t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", wait, waiting)
			}
			if err := r.store.markOverflowed(h.key()); err != nil {
				t.Fatalf("mark the record overflowed under its claim: %v", err)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return cached.Overflowed })
			r.fake.Advance(time.Millisecond)
			lostAt := r.fake.Now()
			r.lose(t, "the release's "+lost.name, r.holding(lost.prefix), func() { r.pass(r.pub) })
			r.requireWarnedLoss(t, "checks release failed")
			if wait, waiting := r.z.waitOf(h.key()); !waiting || wait.retryAt != lostAt.Add(authorizationRetry).UnixMilli() {
				t.Fatalf("the look whose release the drop lost left the wait %+v (%v), want it kept due again a second on", wait, waiting)
			}
			if stored := getState(t, r.store, h.owner, h.repo, h.number, h.sha); (stored.Claim != nil) != lost.read {
				t.Fatalf("a release whose %s the drop lost left the claim %+v, want it held only where the read was lost", lost.name, stored.Claim)
			}
			waitCached(t, r.store, h.key(), func(cached State) bool { return (cached.Claim != nil) == lost.read })
			r.fake.Advance(authorizationRetry)
			r.pass(r.pub)
			released := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if wait, waiting := r.z.waitOf(h.key()); released.Claim != nil || waiting {
				t.Fatalf("the look a second after the lost release left the claim %+v and the wait %+v (%v), want the claim released and the wait dropped", released.Claim, wait, waiting)
			}
			r.fake.Set(time.UnixMilli(released.LastEventAt).Add(heldBound))
			r.pass(r.pub)
			if lines := warnings(r.logs, heldLine); len(lines) != 1 || lines[0]["claimed"] != false {
				t.Fatalf("at the held line's bound the loop logged the held lines %v, want one naming no claim:\n%s", lines, r.logs)
			}
		}},
	} {
		for _, lost := range losses {
			t.Run(caller.name+", "+lost.name, func(t *testing.T) {
				t.Parallel()
				caller.run(t, newRecoveryRig(t, caller.verify), lost)
			})
		}
	}
}

// A read request of a held head (Store.requestRead) whose create the drop of its connection lost is
// answered by the summary loop's askOwedReads, which logs it at WARN and owes the request again
// after readAskRetry, a minute, rather than at the doubled wait of a request written: the pass a
// millisecond before that minute asks nothing, and the pass at the minute asks again, finds the
// create that landed (a conflict) and logs the request pending. The hold withholds the create's
// reply, cuts the connection and refuses every reconnect until the pass has ended.
//
// The control is an askOwedReads whose failed write is owed again at the doubled wait alone
// (read_requests.go's readAskRetry arm taken out), under which the pass at the minute asks nothing.
func TestAReadRequestWhoseCreateLostItsConnectionIsAskedAgainAMinuteOn(t *testing.T) {
	t.Parallel()
	r := newRecoveryRig(t, false)
	h := head{"example-org", "example-repo", "48", "4848484848484848484848484848484848484848"}
	r.record(t, h.check("build", 9801, "completed", "success", "2026-11-30T01:00:00Z"))
	r.record(t, h.check("deploy", 9802, "in_progress", "", "2026-11-30T01:01:00Z"))
	st := cachedAsStored(t, r.store, h)
	r.fake.Set(time.UnixMilli(st.LastEventAt).Add(heldBound))
	lost := r.fake.Now()

	r.lose(t, "the read request's create", r.holding(ciWrites+readKeyPrefix+"."), func() { r.pass(r.pub) })
	r.requireWarnedLoss(t, "checks read request not written")
	if lines := warnings(r.logs, readLine); len(lines) != 0 {
		t.Fatalf("the pass whose create the drop lost logged %d read lines, want none", len(lines))
	}
	landed, held := readRequestOf(t, r.store, h)
	if !held {
		t.Fatal("the read request whose reply the drop lost did not land")
	}

	r.fake.Set(lost.Add(readAskRetry - time.Millisecond))
	r.pass(r.pub)
	if lines := warnings(r.logs, readLine); len(lines) != 0 {
		t.Fatalf("a millisecond before readAskRetry the loop logged %d read lines, want none", len(lines))
	}
	r.fake.Set(lost.Add(readAskRetry))
	r.pass(r.pub)
	lines := warnings(r.logs, readLine)
	if len(lines) != 1 || lines[0]["pending"] != true || lines[0]["asks"] != float64(1) {
		t.Fatalf("at readAskRetry the loop logged the read lines %v, want one asking again, pending, asks 1:\n%s", lines, r.logs)
	}
	if again, held := readRequestOf(t, r.store, h); !held || again.Revision() != landed.Revision() {
		t.Fatalf("the read request after the ask again is %v, want the landed one at revision %d", again, landed.Revision())
	}
}

// record records each observation on the rig's store, failing the test on an error.
func (r *recoveryRig) record(t *testing.T, observations ...contracts.CIObservation) {
	t.Helper()
	for _, observation := range observations {
		if err := record(r.store, observation); err != nil {
			t.Fatalf("record %+v: %v", observation, err)
		}
	}
}

// A verify request (Store.requestVerify) whose put the drop of its connection lost is answered by
// the summary loop's ask, which logs it at WARN and keeps the claim's wait with no request; that
// wait is due at the next pass, whose look asks again (checkVerify) and adopts the request the lost
// put landed (episodeRequest), with no second put. The hold withholds the put's reply, cuts the
// connection and refuses every reconnect until the pass has ended.
//
// The control is a look that does not ask again for a wait with no request (verify.go's ask in
// checkVerify taken out), under which the wait never holds the landed request.
func TestAVerifyRequestWhosePutLostItsConnectionIsAdoptedByTheNextLook(t *testing.T) {
	t.Parallel()
	r := newRecoveryRig(t, true)
	h := head{"example-org", "example-repo", "49", "4949494949494949494949494949494949494949"}
	r.ready(t, h)
	r.fake.Advance(recoveryDebounce)

	r.lose(t, "the verify request's put", r.holding(ciWrites+verifyKeyPrefix+"."), func() { r.pass(r.pub) })
	r.requireWarnedLoss(t, "checks verify request not written")
	wait, waiting := r.z.waitOf(h.key())
	if !waiting || wait.requested != 0 {
		t.Fatalf("the pass whose put the drop lost holds the wait %+v (%v), want it kept with no request", wait, waiting)
	}
	landed, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKey(h.owner, h.repo, h.number, h.sha))
	if err != nil {
		t.Fatalf("read the verify request the lost put landed: %v", err)
	}

	r.fake.Advance(time.Millisecond)
	r.pass(r.pub)
	if wait, waiting := r.z.waitOf(h.key()); !waiting || wait.requested != landed.Revision() {
		t.Fatalf("the look after the lost put holds the wait %+v (%v), want it waiting on the landed request at revision %d", wait, waiting, landed.Revision())
	}
	if again, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKey(h.owner, h.repo, h.number, h.sha)); err != nil || again.Revision() != landed.Revision() {
		t.Fatalf("the verify request after the look is %v (%v), want the landed one at revision %d, written once", again, err, landed.Revision())
	}
	requirePublished(t, r.pub, 0, "before any answer")
}

// The authorization point's read of the bucket's stream (Store.ClaimStillHeld's streamIdentity),
// which a requested publication makes once Dispatch answered, whose reply the drop of its
// connection lost, is answered by publish, which logs it at WARN, and by authorize, which keeps the
// wait due again after authorizationRetry, a second: the pass a millisecond before the second
// publishes nothing, and the pass at the second reads again and publishes. The hold withholds the
// stream read's reply, cuts the connection and refuses every reconnect until the pass has ended.
//
// The control is an authorize that keeps a wait whose read failed with no retry (verify.go's
// authorizationRetry arm taken out), under which the pass at the second publishes nothing.
func TestAnAuthorizationReadLostWithItsConnectionIsReadAgainASecondOn(t *testing.T) {
	t.Parallel()
	r := newRecoveryRig(t, true)
	h := head{"example-org", "example-repo", "50", "5050505050505050505050505050505050505050"}
	r.ready(t, h)
	r.fake.Advance(recoveryDebounce)
	r.pass(r.pub)
	wait, waiting := r.z.waitOf(h.key())
	if !waiting || wait.requested == 0 {
		t.Fatalf("the pass that claimed the head holds the wait %+v (%v), want one with its request written", wait, waiting)
	}
	direct, closeDirect := connectNATS(t)
	t.Cleanup(closeDirect)
	writer := dispatchWriter(t, direct)
	head := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	if marked, err := writer.MarkVerified(context.Background(), head, wait.requested, streamOf(t, writer)); err != nil || !marked {
		t.Fatalf("answer the verify request at %d: %v (%v)", wait.requested, marked, err)
	}
	waitCached(t, r.store, h.key(), func(st State) bool { return st.VerifiedRev >= wait.requested })

	r.fake.Advance(time.Millisecond)
	lost := r.fake.Now()
	r.lose(t, "the authorization's stream read", r.holding(ciStreamRead), func() { r.pass(r.pub) })
	r.requireWarnedLoss(t, "checks claim verification failed")
	requirePublished(t, r.pub, 0, "in the pass whose stream read the drop lost")

	r.fake.Set(lost.Add(authorizationRetry - time.Millisecond))
	r.pass(r.pub)
	requirePublished(t, r.pub, 0, "a millisecond before authorizationRetry")
	r.fake.Set(lost.Add(authorizationRetry))
	r.pass(r.pub)
	requirePublished(t, r.pub, 1, "at authorizationRetry")
}

// The expiry sweep's first read of the bucket's MaxAge (Store.learnMaxAge under keepExpiry),
// whose reply the drop of its connection lost, is answered by keepExpiry: it logs the loss at WARN,
// keeps no age, and arms its next read expiryRetry on, on the store's clock, rather than the
// expirySweep a read that answered arms; that read, once the store's clock reaches it, keeps the
// bucket's MaxAge. The store's timers run on the rig's fake (its IO timeouts at the test's
// give-up), which only the row moves. The hold withholds the read's reply, cuts the connection and
// refuses every reconnect until the WARN is logged.
//
// The control is a keepExpiry with its expiryRetry re-arm taken out (loop.go), under which the
// read after the loss is armed an expirySweep on.
func TestAMaxAgeReadLostWithItsConnectionIsReadAgainAnExpiryRetryOn(t *testing.T) {
	t.Parallel()
	r := newRecoveryRigOn(t, false, func(fake *clocktest.Fake) clock.Clock { return clocktest.TimeoutsAtGiveUp(t, fake) })
	r.store.logger = r.logger
	started := r.fake.Now()
	held := r.hold.Hold(ciStreamRead)
	ctx, end := context.WithCancel(context.Background())
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		r.store.keepExpiry(ctx)
	}()
	t.Cleanup(func() {
		end()
		testwait.Receive(t, "the expiry sweep to end with its context", swept)
	})

	testwait.Receive(t, "the hold to withhold the reply of the sweep's first MaxAge read", held.Withheld())
	r.hold.Cut()
	const unread = "cistore did not read the CI bucket's MaxAge; it drops no expired row until a read answers"
	testwait.Until(t, "the sweep's WARN for the read the drop lost", func() ([]map[string]any, bool) {
		lines := warnings(r.logs, unread)
		return lines, len(lines) == 1
	})
	if r.conn.IsConnected() {
		t.Fatal("the connection was back before the sweep answered the lost read")
	}
	r.requireWarnedLoss(t, unread)
	if age := r.store.maxAge.Load(); age != 0 {
		t.Fatalf("after the lost read the store keeps the age %d ms, want none", age)
	}
	next := r.fake.AwaitArmedWhere(t, "the sweep's next read of the MaxAge", func(armed []time.Time) bool {
		return len(armed) > 0 && !armed[len(armed)-1].Before(started.Add(expiryRetry))
	})
	if latest := next[len(next)-1]; !latest.Equal(started.Add(expiryRetry)) {
		t.Fatalf("after the lost read the sweep armed its next read at %s, want expiryRetry, %s, on", latest.Sub(started), expiryRetry)
	}
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	testwait.Receive(t, "the reconnect hook's Rewatch of the store", r.rewatched)

	r.fake.Set(started.Add(expiryRetry))
	testwait.Until(t, "the read the sweep made again at expiryRetry to keep the bucket's MaxAge", func() (int64, bool) {
		age := r.store.maxAge.Load()
		return age, age == time.Hour.Milliseconds()
	})
}
