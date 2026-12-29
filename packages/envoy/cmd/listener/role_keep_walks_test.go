package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func beginKeptWalk(t *testing.T, cfg listenerDeliveryHandlerConfig) *keptCopyWalk {
	t.Helper()
	end, leader, err := cfg.client.NewestKeptPosition(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	return cfg.roleKeepDrains.walks.begin(0, end, leader)
}

func finishKeptWalk(t *testing.T, cfg listenerDeliveryHandlerConfig) *keptCopyWalk {
	t.Helper()
	walk := beginKeptWalk(t, cfg)
	if err := walkKeptCopies(testwait.Context(t), cfg, walk, 0); err != nil {
		t.Fatalf("walk the kept messages up to %d: %v", walk.end.Sequence, err)
	}
	cfg.roleKeepDrains.walks.finish(walk)
	return walk
}

func findOnKeptWalk(t *testing.T, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, seq uint64) {
	t.Helper()
	stored, err := cfg.client.StoredMessageAt(testwait.Context(t), bus.KeptTopicPrefix+">", seq)
	if err != nil {
		t.Fatalf("read the kept message at %d: %v", seq, err)
	}
	cfg.roleKeepDrains.walks.found(walk, stored)
}

const unwokenWalkInterval = 24 * time.Hour

func startUntilStopped(t *testing.T, what string, start func(context.Context) <-chan struct{}) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := start(ctx)
	stop = func() {
		t.Helper()
		cancel()
		testwait.Receive(t, "the end of "+what, done)
	}
	t.Cleanup(stop)
	return stop
}

func startWalksThatOnlyClaimsWake(t *testing.T, cfg listenerDeliveryHandlerConfig) {
	t.Helper()
	startUntilStopped(t, "the loop of the walks", func(ctx context.Context) <-chan struct{} {
		return startKeptRoleWalks(ctx, cfg, unwokenWalkInterval, time.Duration(cfg.clk().Now().UnixNano()%int64(unwokenWalkInterval)))
	})
}

func startSweepUntilStopped(t *testing.T, cfg listenerDeliveryHandlerConfig) (stop func()) {
	t.Helper()
	return startUntilStopped(t, "the sweep", func(ctx context.Context) <-chan struct{} { return startKeptRoleSweep(ctx, cfg) })
}

func startSweepThatOnlyClaimsWake(t *testing.T, cfg listenerDeliveryHandlerConfig) {
	t.Helper()
	startWalksThatOnlyClaimsWake(t, cfg)
	startSweepUntilStopped(t, cfg)
}

func awaitKeptWalkFinished(t *testing.T, cfg listenerDeliveryHandlerConfig) {
	t.Helper()
	walks := &cfg.roleKeepDrains.walks
	testwait.Until(t, "the sweep's walk to come to its end", func() (*keptCopyWalk, bool) {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		return walks.finished, walks.finished != nil
	})
}

func awaitClaimsAtTheWalks(t *testing.T, cfg listenerDeliveryHandlerConfig, claims int) {
	t.Helper()
	walks := &cfg.roleKeepDrains.walks
	testwait.Until(t, fmt.Sprintf("%d claims to ask the walks for their copies", claims), func() (int, bool) {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		return len(walks.news), len(walks.news) == claims
	})
}

func keptSearchStarts(reads []nextRead) []uint64 {
	var starts []uint64
	for _, read := range reads {
		if bus.SubjectContains(bus.KeptTopicPrefix+">", read.filter) {
			starts = append(starts, read.seq)
		}
	}
	return starts
}

func searchedTwice(starts []uint64, through uint64) []uint64 {
	seen, twice := map[uint64]bool{}, []uint64(nil)
	for _, start := range starts {
		if start <= through && seen[start] {
			twice = append(twice, start)
		}
		seen[start] = true
	}
	return twice
}

type farKeptRoles struct {
	lane        *keptLaneUnderClaim
	roles       []string
	keys        map[string][]string
	first, last uint64
}

func keptHolderOf(role string) string { return "ses_" + strings.ReplaceAll(role, "-", "_") }

func keepFarFromTheirCursors(t *testing.T, harness listenerDeliveryHarness, name string, keepFor time.Duration, roles int) farKeptRoles {
	t.Helper()
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	lane.deps.delivery.keptSearchMax = 1
	far := farKeptRoles{lane: lane, keys: map[string][]string{}}
	for i := range roles {
		role := fmt.Sprintf("%s-%d", name, i)
		far.roles = append(far.roles, role)
		own := keptLane{role: role, keepFor: keepFor}
		far.first = writeCursorOn(t, harness.client, own, bus.KeptRoleCursor{Kept: keepUnendedOn(t, harness.client, own)}, 0)
	}
	keepEndedOnOtherRoles(t, harness.client, name+"-between", 5)
	for i, role := range far.roles {
		for copied := range 2 {
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("%s-%02d", role, copied))
			if _, err := keepRoleMessage(harness.config, role, item, bus.KeepFor(keepFor, item.DedupeKey)); err != nil {
				t.Fatalf("keep copy %d of role %s: %v", copied, role, err)
			}
			far.keys[keptHolderOf(role)] = append(far.keys[keptHolderOf(role)], roleForwardDedupePrefix+item.DedupeKey)
		}
		last, err := harness.client.LastStoredSequence(testwait.Context(t), keptLane{role: role, keepFor: keepFor}.subject())
		if err != nil {
			t.Fatalf("read the newest copy of role %s: %v", role, err)
		}
		if far.last = last; i == 0 {
			far.first = last - 1
		}
	}
	keepEndedOnOtherRoles(t, harness.client, name+"-after", 2)
	return far
}

func (f farKeptRoles) claimAll(t *testing.T) {
	t.Helper()
	for _, role := range f.roles {
		f.lane.register(t, keptHolderOf(role))
		f.lane.claim(t, keptHolderOf(role), role)
	}
}

func (f farKeptRoles) requireHandedOver(t *testing.T) {
	t.Helper()
	handed := map[string][]string{}
	for _, forwarded := range f.lane.await(t, 2*len(f.roles)) {
		handed[forwarded.holder] = append(handed[forwarded.holder], forwarded.key)
	}
	for holder, keys := range f.keys {
		if !slices.Equal(handed[holder], keys) {
			t.Errorf("%s got %v, want %v", holder, handed[holder], keys)
		}
	}
}

func TestClaimsDuringAWalkTakeTheirCopiesFromItAndSearchNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		claims  int
		keepFor time.Duration
	}{
		{name: "two claims", claims: 2},
		{name: "two claims of messages kept for a minute", claims: 2, keepFor: time.Minute},
		{name: "ten claims", claims: 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			far := keepFarFromTheirCursors(t, harness, "kept-one-walk", row.keepFor, row.claims)
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			walking := *far.lane.deps.delivery
			walking.client = setupPublishTestClientOn(t, reads.URL())
			held, passed := make(chan struct{}), make(chan struct{})
			resume, pass := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(passed) })
			reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.NextRead && read.Seq > far.last {
					pass()
					<-held
				}
			})
			startSweepThatOnlyClaimsWake(t, walking)
			t.Cleanup(resume)
			wire := watchTakeoverWire(t, testnats.URL(t))

			far.claimAll(t)

			far.requireHandedOver(t)
			testwait.Receive(t, "the walk that is held past the claims' copies", passed)
			resume()
			awaitKeptWalkFinished(t, walking)
			starts := keptSearchStarts(wire.count(harness.client).nexts)
			if twice := searchedTwice(starts, far.last); len(starts) == 0 || twice != nil {
				t.Errorf("with %d claims during one walk the server searched the kept messages from %v, from %v more than once; want the walk alone", row.claims, starts, twice)
			}
		})
	}
}

func TestADrainSearchesForItselfOnlyWhereNoWalkDoesItForIt(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	lane := keptLane{role: "kept-near-or-far"}
	keepEndedOnOtherRoles(t, harness.client, lane.role+"-before", 3)
	cursor := keepEnded(t, harness.client, lane.role, 0)
	keepEndedOnOtherRoles(t, harness.client, lane.role+"-between", 2)
	ended, waiting := cursor-1, keepUnendedOn(t, harness.client, lane)
	newest := keepUnendedOn(t, harness.client, lane)
	for _, row := range []struct {
		name     string
		after    uint64
		unswept  bool
		sweeping bool
		walk     func(t *testing.T, cfg listenerDeliveryHandlerConfig)
		want     uint64
		searches bool
	}{
		{name: "no walk yet, a short stretch", after: cursor, want: waiting, searches: true},
		{name: "no walk yet, a long stretch"},
		{name: "no sweep to walk, a long stretch", unswept: true, want: ended, searches: true},
		{name: "a walk that has not come to the short stretch", after: cursor, want: waiting, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) { beginKeptWalk(t, cfg) }},
		{name: "a walk inside the short stretch", after: cursor,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				findOnKeptWalk(t, cfg, beginKeptWalk(t, cfg), cursor+1)
			}},
		{name: "a walk that found the next copy", want: ended,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				findOnKeptWalk(t, cfg, beginKeptWalk(t, cfg), ended)
			}},
		{name: "a walk that failed, a long stretch", want: ended, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				beginKeptWalk(t, cfg)
				cfg.roleKeepDrains.walks.fail(false)
			}},
		{name: "a walk that failed, the long stretch of a sweep's own handover", sweeping: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				beginKeptWalk(t, cfg)
				cfg.roleKeepDrains.walks.fail(false)
			}},
		{name: "a walk under a leader that has changed, the next copy found", after: cursor, want: waiting, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				walk := finishKeptWalk(t, cfg)
				walk.leader.Name = "another"
			}},
		{name: "a walk of a leader that gives no name, a long stretch", want: ended, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				walk := beginKeptWalk(t, cfg)
				cfg.roleKeepDrains.walks.begin(0, walk.end, bus.StreamLeader{})
			}},
	} {
		cfg := harness.config
		cfg.roleKeepDrains = newRoleKeepGuards()
		cfg.keptSearchMax, cfg.sweeping = newest-cursor, row.sweeping
		if !row.unswept {
			cfg.roleKeepDrains.walks.wakes()
		}
		if row.walk != nil {
			row.walk(t, cfg)
		}
		before := len(reads.Reads())

		stored, _, err := nextKeptCopyOn(testwait.Context(t), cfg, lane, row.after, bus.KeptSearch{})

		var awaited *keptWalkAwaited
		if row.want == 0 && !errors.As(err, &awaited) {
			t.Errorf("%s: the read past %d answered the copy at %d (%v), want it to await a walk", row.name, row.after, stored.Sequence, err)
		}
		if row.want != 0 && (err != nil || stored.Sequence != row.want) {
			t.Errorf("%s: the read past %d answered the copy at %d (%v), want the one at %d", row.name, row.after, stored.Sequence, err, row.want)
		}
		searched := slices.ContainsFunc(reads.Reads()[before:], func(read bustest.StoredRead) bool { return read.Kind == bustest.NextRead })
		if searched != row.searches {
			t.Errorf("%s: the drain searched the kept messages itself: %t, want %t", row.name, searched, row.searches)
		}
	}
}

func TestAClaimNearItsCopiesTakesItsTurnBetweenTwoSearchesOfAWalk(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream)
	client := setupPublishTestClientOn(t, relay.URL(), append(listenerStreamOptions(listenerSettings(t, nil, nil)), bus.WithClock(clocktest.New(time.Now())))...)
	harness := newListenerDeliveryHarnessOn(t, client)
	lane := keptLane{role: "kept-in-turn"}
	keepEndedOnOtherRoles(t, client, lane.role+"-before", 5)
	cursor := keepEnded(t, client, lane.role, 0)
	first := keepUnendedOn(t, client, lane)
	keepUnendedOn(t, client, lane)
	walk := beginKeptWalk(t, harness.config)
	wire := watchTakeoverWire(t, testnats.URL(t))
	ctx := testwait.Context(t)
	held := make(chan struct{})
	answer := sync.OnceFunc(func() { close(held) })
	defer answer()
	relay.HoldNext(held)
	walked, claimed := make(chan error, 1), make(chan error, 1)
	go func() { walked <- walkKeptCopies(ctx, harness.config, walk, 0) }()
	testwait.Until(t, "the walk's first search to reach the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	go func() {
		stored, _, err := nextKeptCopyOn(ctx, harness.config, lane, cursor, bus.KeptSearch{})
		if err == nil && stored.Sequence != first {
			err = fmt.Errorf("the copy at %d, want the first, at %d", stored.Sequence, first)
		}
		claimed <- err
	}()
	testwait.Until(t, "the claim to read its lane's newest copy", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 2
	})
	answer()

	if err := testwait.Receive(t, "the claim to find its copy", claimed); err != nil {
		t.Errorf("beside a walk the claim found %v", err)
	}
	if err := testwait.Receive(t, "the walk to end", walked); err != nil {
		t.Errorf("the walk ended with %v", err)
	}
	starts := keptSearchStarts(wire.count(client).nexts)
	if at := slices.Index(starts, cursor+1); at < 0 || at > len(starts)-3 {
		t.Errorf("the searches went out from %v, want the claim's, from %d, among the first ones of the walk", starts, cursor+1)
	}
}

func TestClaimsGoOnFromWhereAFailedWalkStopped(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	far := keepFarFromTheirCursors(t, harness, "kept-walk-failed", 0, 2)
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	walking := *far.lane.deps.delivery
	walking.client = setupPublishTestClientOn(t, reads.URL())
	stopped := far.first - 3
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Seq == stopped {
			reads.Fail(bustest.NextRead, read.Subject, -1)
		}
	})
	startSweepThatOnlyClaimsWake(t, walking)
	wire := watchTakeoverWire(t, testnats.URL(t))

	far.claimAll(t)

	far.requireHandedOver(t)
	starts := keptSearchStarts(wire.count(harness.client).nexts)
	if twice := searchedTwice(starts, stopped); twice != nil || !slices.Contains(starts, stopped+1) {
		t.Errorf("after a walk that failed past %d the server searched the kept messages from %v, from %v more than once; want each claim to go on from %d", stopped, starts, twice, stopped+1)
	}
}

func TestClaimsSearchForThemselvesWhereNoWalkCanBegin(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	far := keepFarFromTheirCursors(t, harness, "kept-no-walk", 0, 2)
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	reads.Fail(bustest.LastRead, bus.KeptTopicPrefix+">", -1)
	clk := clocktest.New(time.Now())
	walking := *far.lane.deps.delivery
	walking.client, walking.clock = setupPublishTestClientOn(t, reads.URL()), clk
	startSweepThatOnlyClaimsWake(t, walking)

	far.claimAll(t)
	clk.AwaitArmedAt(t, "the pause after a pass that could not begin its walk", clk.Now().Add(keptWalkRestartPause))
	for _, role := range far.roles {
		if walking.roleKeepDrains.walks.view(keptLane{role: role}, 0).alone {
			t.Errorf("after one pass that could not begin its walk, the claim of %s searches for itself, want it to wait for a second pass", role)
		}
	}
	clk.Advance(keptWalkRestartPause)

	far.requireHandedOver(t)
}

func TestFarClaimsShareOneWalkWhateverBecomesOfTheSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		before, during, again bool
	}{
		{name: "none ever runs"},
		{name: "it ends before the claims", before: true},
		{name: "it ends while the walk runs", during: true},
		{name: "it ends and another starts while the walk runs", during: true, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			far := keepFarFromTheirCursors(t, harness, "kept-unswept", 0, 3)
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			walking := *far.lane.deps.delivery
			walking.client = setupPublishTestClientOn(t, reads.URL())
			begun, begin := make(chan struct{}), make(chan struct{})
			passed, end := make(chan struct{}), make(chan struct{})
			reach, pass := sync.OnceFunc(func() { close(begun) }), sync.OnceFunc(func() { close(passed) })
			resume, finish := sync.OnceFunc(func() { close(begin) }), sync.OnceFunc(func() { close(end) })
			reads.Before(func(read bustest.StoredRead) {
				if read.Kind != bustest.NextRead {
					return
				}
				reach()
				<-begin
				if read.Seq > far.last {
					pass()
					<-end
				}
			})
			startWalksThatOnlyClaimsWake(t, walking)
			stop := func() {}
			if row.before || row.during {
				stop = startSweepUntilStopped(t, walking)
			}
			t.Cleanup(func() { resume(); finish() })
			wire := watchTakeoverWire(t, testnats.URL(t))
			if row.before {
				stop()
			}

			far.claimAll(t)
			testwait.Receive(t, "the walk that is held before its first find", begun)
			awaitClaimsAtTheWalks(t, walking, len(far.roles))
			if row.during {
				stop()
			}
			if row.again {
				startSweepUntilStopped(t, walking)
			}
			resume()

			far.requireHandedOver(t)
			testwait.Receive(t, "the walk that is held past the claims' copies", passed)
			finish()
			awaitKeptWalkFinished(t, walking)
			starts := keptSearchStarts(wire.count(harness.client).nexts)
			if twice := searchedTwice(starts, far.last); len(starts) == 0 || twice != nil {
				t.Errorf("the server searched the kept messages from %v, from %v more than once; want one walk for all %d claims", starts, twice, len(far.roles))
			}
		})
	}
}

func TestAWalkWithNoSweepOnlyReads(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	far := keepFarFromTheirCursors(t, harness, "kept-only-read", 0, 2)
	claimed, unheld := far.roles[0], far.roles[1]
	clk := clocktest.New(time.Now())
	walking := *far.lane.deps.delivery
	walking.clock = clk
	wire := watchTakeoverWire(t, testnats.URL(t))
	first := clk.Now().Add(unwokenWalkInterval)
	second := first.Add(unwokenWalkInterval)
	startWalksThatOnlyClaimsWake(t, walking)
	clk.AwaitArmedAt(t, "the loop's first pass", first)
	clk.Set(first)
	clk.AwaitArmedAt(t, "the loop's second pass", second)
	if starts := keptSearchStarts(wire.count(harness.client).nexts); len(starts) != 0 {
		t.Errorf("with no sweep and no claim, a pass that came due searched the kept messages from %v, want no search", starts)
	}

	far.lane.register(t, keptHolderOf(claimed))
	far.lane.claim(t, keptHolderOf(claimed), claimed)
	far.lane.await(t, 2)
	awaitKeptWalkFinished(t, walking)
	clk.AwaitArmedAt(t, "the loop's second pass, after the one that the claim woke", second)
	if wakes := sweptRoleWakes(t, harness.client, unheld); len(wakes) != 0 {
		t.Errorf("a walk with no sweep raised %v for role %s, whose copies it only read", wakes, unheld)
	}

	startSweepUntilStopped(t, walking)
	clk.Set(second)
	testwait.Eventually(t, "the sweep's wake report of role "+unheld, func() bool {
		return len(sweptRoleWakes(t, harness.client, unheld)) == 1
	})
}

func TestTheEndOfASweepLeavesTheNextOneInPlace(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	far := keepFarFromTheirCursors(t, harness, "kept-next-sweep", 0, 1)
	clk := clocktest.New(time.Now())
	walking := *far.lane.deps.delivery
	walking.clock = clk
	due := clk.Now().Add(unwokenWalkInterval)
	startWalksThatOnlyClaimsWake(t, walking)
	stopFormer := startSweepUntilStopped(t, walking)
	startSweepUntilStopped(t, walking)

	stopFormer()

	clk.AwaitArmedAt(t, "the loop's first pass", due)
	clk.Set(due)
	testwait.Eventually(t, "the next sweep's wake report of role "+far.roles[0], func() bool {
		return len(sweptRoleWakes(t, harness.client, far.roles[0])) == 1
	})
}

func TestASweepEndsOnlyAfterItsPassHasLeftTheLanes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := listenerDeliveryHandlerConfig{roleKeepDrains: newRoleKeepGuards()}
		walks := &cfg.roleKeepDrains.walks
		ctx, cancel := context.WithCancel(t.Context())
		done := startKeptRoleSweep(ctx, cfg)
		term := walks.currentTerm()
		if !walks.sweepIn(term) {
			t.Fatal("a pass could not sweep while the sweep runs")
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Error("the sweep ended while its pass was still at the lanes")
		default:
		}
		if walks.sweepIn(term) {
			t.Error("a pass began to sweep after the sweep was told to end")
			term.sweeping.Done()
		}
		term.sweeping.Done()
		<-done
	})
}

func TestAClaimMadeBeforeTheListenerBindsHasTheSweepSearchForIt(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-before-bind", "ses_kept_before_bind"
	uri := testnats.URL(t)
	listener := listenertest.Start(t, listenertest.Options{
		Binary: pacedMoveListenerBinary(t), NATSURL: uri, MachineID: role, Token: listenerTestToken,
		Observe: true, Holds: []string{barrierListenerBeforeBind},
	})
	listener.Control.AwaitReached(t, 0, initialBindHold(t, listener))
	client := connectPublisher(t, uri)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ended := keepUnended(t, client, role)
	writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ended}, 0)
	between := make([]natsgo.PubAckFuture, keptSearchReach)
	for i := range between {
		if between[i], err = js.PublishAsync(contracts.LegacyAgentSubject("ses_not_registered"), []byte("{}"), natsgo.StallWait(time.Minute)); err != nil {
			t.Fatalf("store message %d between the role's copies: %v", i, err)
		}
	}
	burstAcks(t, js, "the stream's acknowledgement of the messages between the role's copies", between)
	keepUnended(t, client, role)
	keepUnended(t, client, role)
	wire := watchTakeoverWire(t, uri)

	registerAsTheClientDoes(t, listener.Port, consumerRegistration(holder, "epoch-1"))
	postAsTheClientDoes(t, listener.Port, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`, "the claim of "+role)

	testwait.Until(t, "the listener's first search of the kept messages", func() ([]uint64, bool) {
		starts := keptSearchStarts(wire.count(client).nexts)
		if len(starts) != 0 && starts[0] > ended {
			t.Errorf("a claim made while the listener's bind waits had the kept messages searched from %d, past the message %d that its cursor names; want a walk of the sweep, from the stream's start", starts[0], ended)
		}
		return starts, len(starts) != 0
	})
}

func TestTenClaimsThroughTwoChangesOfTheLeaderShareOneWalkForEachLeader(t *testing.T) {
	t.Parallel()
	const claims = 10
	cluster := testnats.StartCluster(t, 3)
	connect := func(url string) *bus.Client {
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(3))...)
		if err != nil {
			t.Fatalf("connect the listener to the cluster: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	client := connect(cluster.URLs()[0])
	harness := newListenerDeliveryHarnessAt(t, client, clocktest.New(time.Now()).Now, []store.OpenOption{store.WithReplicas(3)}, session.WithSessionReplicas(3))
	far := keepFarFromTheirCursors(t, harness, "kept-led-anew", 0, claims)
	kept, err := readStoredFrom(testwait.Context(t), client, bus.KeptTopicPrefix+">", 0)
	if err != nil {
		t.Fatalf("read the kept messages: %v", err)
	}
	cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, kept[len(kept)-1].Sequence)
	cluster.MoveStreamLeader(t, bus.Stream, 0)
	reads := bustest.StartUnreadableReads(t, cluster.URLs()[0])
	clk := clocktest.New(time.Now())
	began := clk.Now()
	walking := *far.lane.deps.delivery
	walking.client, walking.clock = connect(reads.URL()), clk
	const inTheFirstWalk, theSecondWalksFirst = 3, 4
	var searches atomic.Int32
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.NextRead {
			return
		}
		// A claim asks for its role's lanes once and gives the answer a minute, and a stream with no
		// leader answers nobody.
		switch searches.Add(1) {
		case inTheFirstWalk:
			awaitClaimsAtTheWalks(t, walking, claims)
			cluster.MoveStreamLeader(t, bus.Stream, 1)
			clk.Advance(keptWalkLeaderRecheck)
		case theSecondWalksFirst:
			awaitClaimsAtTheWalks(t, walking, claims)
			cluster.MoveStreamLeader(t, bus.Stream, 2)
			clk.Advance(keptWalkLeaderRecheck)
		}
	})
	startSweepThatOnlyClaimsWake(t, walking)
	wire := watchTakeoverWire(t, cluster.URL())

	far.claimAll(t)

	clk.AwaitArmedAt(t, "the pause before a third walk", began.Add(2*keptWalkLeaderRecheck+keptWalkRestartPause))
	if sent := searches.Load(); sent != theSecondWalksFirst {
		t.Errorf("the walks sent %d searches before the pause, want %d: the second one ended before its first find", sent, theSecondWalksFirst)
	}
	clk.Advance(keptWalkRestartPause)
	far.requireHandedOver(t)
	awaitKeptWalkFinished(t, walking)
	starts := keptSearchStarts(wire.count(client).nexts)
	if want := theSecondWalksFirst + len(kept); len(starts) != want {
		t.Errorf("with %d claims through two changes of the leader the server got %d searches of the kept messages, from %v; want %d, those of three walks", claims, len(starts), starts, want)
	}
}

func TestALaneThatAwaitsAWalkHoldsNoOtherLaneOfItsRoleBack(t *testing.T) {
	t.Parallel()
	const role = "kept-lane-set-aside"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt == 1 {
			return errors.New("the first forward fails")
		}
		return nil
	})
	clk := clocktest.New(time.Now())
	cfg := lane.deps.delivery
	cfg.keptSearchMax, cfg.clock = 1, clk
	keepEnded(t, harness.client, role, 0)
	keepEndedOnOtherRoles(t, harness.client, role+"-between", 2)
	keys := lane.keep(t, role, role, 2)
	newest, err := harness.client.LastStoredSequence(testwait.Context(t), bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's newest copy: %v", role, err)
	}
	keepUnendedOn(t, harness.client, keptLane{role: role, keepFor: time.Minute})
	walk := beginKeptWalk(t, *cfg)
	lane.register(t, keptHolderOf(role))

	lane.claim(t, keptHolderOf(role), role)
	passHandoverPause(t, clk, roleKeepDrainRetryPause)

	if forwarded := lane.await(t, 1)[0].key; slices.Contains(keys, forwarded) {
		t.Fatalf("the claim forwarded %s first, want the copy on the lane of its own keep time: no walk has found the other lane's", forwarded)
	}
	for i, key := range keys {
		findOnKeptWalk(t, *cfg, walk, newest-1+uint64(i))
		if forwarded := lane.await(t, 1)[0].key; forwarded != key {
			t.Fatalf("once the walk found copy %d of the waiting lane the claim forwarded %s, want %s", i+1, forwarded, key)
		}
	}
}

func TestALaneWhoseCopyIsFoundWhileAnotherLaneLooksGoesOnAtOnce(t *testing.T) {
	t.Parallel()
	const role = "kept-found-meanwhile"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	cfg := lane.deps.delivery
	cfg.keptSearchMax = 1
	keepEnded(t, harness.client, role, 0)
	keepEndedOnOtherRoles(t, harness.client, role+"-between", 2)
	keys := lane.keep(t, role, role, 2)
	newest, err := harness.client.LastStoredSequence(testwait.Context(t), bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's newest copy: %v", role, err)
	}
	first, err := harness.client.StoredMessageAt(testwait.Context(t), bus.KeptTopicPrefix+">", newest-1)
	if err != nil {
		t.Fatalf("read role %s's first waiting copy: %v", role, err)
	}
	timed := keptLane{role: role, keepFor: time.Minute}
	rest := []uint64{newest, keepUnendedOn(t, harness.client, timed), keepUnendedOn(t, harness.client, timed)}
	walk := beginKeptWalk(t, *cfg)
	find := sync.OnceFunc(func() { cfg.roleKeepDrains.walks.found(walk, first) })
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.LastRead && read.Subject == timed.subject() {
			find()
		}
	})
	lane.register(t, keptHolderOf(role))

	lane.claim(t, keptHolderOf(role), role)

	if forwarded := lane.await(t, 1)[0].key; forwarded != keys[0] {
		t.Errorf("the claim forwarded %s first, want %s, which the walk found while the other lane looked", forwarded, keys[0])
	}
	for _, seq := range rest {
		findOnKeptWalk(t, *cfg, walk, seq)
	}
	lane.await(t, len(rest))
}

func TestAHandoverThatAwaitsAWalkEndsWithItsWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		end     func(clk *clocktest.Fake, stop context.CancelFunc)
		reports bool
	}{
		{name: "its window ends", end: func(clk *clocktest.Fake, _ context.CancelFunc) { clk.Advance(roleKeepHandoverWindow) }, reports: true},
		{name: "the listener stops", end: func(_ *clocktest.Fake, stop context.CancelFunc) { stop() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role = "kept-walk-never-comes"
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			cfg := harness.config
			cfg.keptSearchMax = 1
			keepEnded(t, harness.client, role, 0)
			keepEndedOnOtherRoles(t, harness.client, role+"-between", 2)
			keepUnended(t, harness.client, role)
			keepUnended(t, harness.client, role)
			beginKeptWalk(t, cfg)
			clk := clocktest.New(time.Now())
			parent, stop := context.WithCancel(testwait.Context(t))
			defer stop()
			ctx, cancel := clk.WithTimeout(parent, roleKeepHandoverWindow)
			defer cancel()
			guard := heldKeptRoleGuard(t, cfg.roleKeepDrains, role)
			ended := make(chan error, 1)
			go func() {
				_, err := handOverKeptLanes(ctx, cfg, []keptLane{{role: role}}, time.Now, guard)
				ended <- err
			}()
			walks := &cfg.roleKeepDrains.walks
			testwait.Until(t, "the handover to look for its copies on the walk", func() (int, bool) {
				walks.mu.Lock()
				defer walks.mu.Unlock()
				return len(walks.news), len(walks.news) == 1
			})

			row.end(clk, stop)

			err := testwait.Receive(t, "the handover to end", ended)
			var failure *keptRoleDrainError
			if reports := errors.As(err, &failure) && failure.windowEnded; reports != row.reports {
				t.Errorf("the handover that no walk served ended with %v; reported as one whose window ended: %t, want %t", err, reports, row.reports)
			}
		})
	}
}
