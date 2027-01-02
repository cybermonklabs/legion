package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
	return cfg.roleKeepDrains.walks.begin(newKeptRoleSweep(), end, leader)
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

func endedKeptWalk(t *testing.T, cfg listenerDeliveryHandlerConfig) *keptCopyWalk {
	t.Helper()
	walks := &cfg.roleKeepDrains.walks
	return testwait.Until(t, "the walk to come to its end", func() (*keptCopyWalk, bool) {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		if len(walks.walks) == 0 || walks.serving != 0 || slices.ContainsFunc(walks.walks, func(walk *keptCopyWalk) bool { return walk.running }) {
			return nil, false
		}
		return walks.walks[0], true
	})
}

func alterKeptWalks(cfg listenerDeliveryHandlerConfig, alter func(walk *keptCopyWalk)) {
	walks := &cfg.roleKeepDrains.walks
	walks.mu.Lock()
	defer walks.mu.Unlock()
	for i, walk := range walks.walks {
		altered := *walk
		alter(&altered)
		walks.walks[i] = &altered
	}
}

func awaitClaimsAtTheWalks(t *testing.T, cfg listenerDeliveryHandlerConfig, claims int, from uint64) {
	t.Helper()
	walks := &cfg.roleKeepDrains.walks
	testwait.Until(t, fmt.Sprintf("%d claims to ask the walks for their copies, the lowest from %d", claims, from), func() (string, bool) {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		return fmt.Sprintf("%d claims, asked from %d, served from %d", len(walks.news), walks.wanted, walks.serving),
			len(walks.news) == claims && (walks.wanted == from || walks.serving == from)
	})
}

func keptSweepPassing(cfg listenerDeliveryHandlerConfig) bool {
	walks := &cfg.roleKeepDrains.walks
	walks.mu.Lock()
	defer walks.mu.Unlock()
	return walks.term != nil && walks.term.passing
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
	froms       map[string]uint64
	first, last uint64
}

func keptHolderOf(role string) string { return "ses_" + strings.ReplaceAll(role, "-", "_") }

func keepFarFromTheirCursors(t *testing.T, harness listenerDeliveryHarness, name string, keepFor time.Duration, roles int) farKeptRoles {
	t.Helper()
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	lane.deps.delivery.keptSearchMax = 1
	far := farKeptRoles{lane: lane, keys: map[string][]string{}, froms: map[string]uint64{}}
	for i := range roles {
		role := fmt.Sprintf("%s-%d", name, i)
		far.roles = append(far.roles, role)
		own := keptLane{role: role, keepFor: keepFor}
		ended := keepUnendedOn(t, harness.client, own)
		writeCursorOn(t, harness.client, own, bus.KeptRoleCursor{Kept: ended}, 0)
		far.froms[role] = ended + 1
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

func (f farKeptRoles) claim(t *testing.T, roles ...string) {
	t.Helper()
	for _, role := range roles {
		f.lane.register(t, keptHolderOf(role))
		f.lane.claim(t, keptHolderOf(role), role)
	}
}

func (f farKeptRoles) awaitAsked(t *testing.T, cfg listenerDeliveryHandlerConfig, claims int) {
	t.Helper()
	awaitClaimsAtTheWalks(t, cfg, claims, f.froms[f.roles[0]])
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

type heldKeptWalk struct {
	begun, passed <-chan struct{}
	begin, end    func()
}

func holdKeptWalk(t *testing.T, reads *bustest.UnreadableReads, last uint64) heldKeptWalk {
	t.Helper()
	begun, begin := make(chan struct{}), make(chan struct{})
	passed, end := make(chan struct{}), make(chan struct{})
	reach, pass := sync.OnceFunc(func() { close(begun) }), sync.OnceFunc(func() { close(passed) })
	held := heldKeptWalk{begun: begun, passed: passed, begin: sync.OnceFunc(func() { close(begin) }), end: sync.OnceFunc(func() { close(end) })}
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.NextRead {
			return
		}
		reach()
		<-begin
		if read.Seq > last {
			pass()
			<-end
		}
	})
	t.Cleanup(func() { held.begin(); held.end() })
	return held
}

func TestClaimsDuringAWalkTakeTheirCopiesFromItAndSearchNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		claims    int
		keepFor   time.Duration
		backwards bool
	}{
		{name: "two claims", claims: 2},
		{name: "two claims of messages kept for a minute", claims: 2, keepFor: time.Minute},
		{name: "two claims, the one from further back during the walk of the other", claims: 2, backwards: true},
		{name: "ten claims", claims: 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			far := keepFarFromTheirCursors(t, harness, "kept-one-walk", row.keepFor, row.claims)
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			walking := *far.lane.deps.delivery
			walking.client = setupPublishTestClientOn(t, reads.URL())
			held := holdKeptWalk(t, reads, far.last)
			wire := watchTakeoverWire(t, testnats.URL(t))
			order := slices.Clone(far.roles)
			if row.backwards {
				slices.Reverse(order)
			}
			far.claim(t, order[0])
			awaitClaimsAtTheWalks(t, walking, 1, far.froms[order[0]])
			startSweepThatOnlyClaimsWake(t, walking)
			testwait.Receive(t, "the walk that is held before its first find", held.begun)

			far.claim(t, order[1:]...)
			far.awaitAsked(t, walking, row.claims)
			held.begin()

			far.requireHandedOver(t)
			testwait.Receive(t, "the walk that is held past the claims' copies", held.passed)
			held.end()
			endedKeptWalk(t, walking)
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
		sweeping bool
		walk     func(t *testing.T, cfg listenerDeliveryHandlerConfig)
		want     uint64
		searches bool
	}{
		{name: "no walk yet, a short stretch", after: cursor, want: waiting, searches: true},
		{name: "no walk yet, a long stretch"},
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
				cfg.roleKeepDrains.walks.fail(beginKeptWalk(t, cfg), false)
			}},
		{name: "a walk that failed, the long stretch of a sweep's own handover", sweeping: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				cfg.roleKeepDrains.walks.fail(beginKeptWalk(t, cfg), false)
			}},
		{name: "a walk under a leader that has changed, the next copy found", after: cursor, want: waiting, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				walk := finishKeptWalk(t, cfg)
				walk.leader.Name = "another"
			}},
		{name: "a walk of a leader that gives no name, a long stretch", want: ended, searches: true,
			walk: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
				walk := beginKeptWalk(t, cfg)
				cfg.roleKeepDrains.walks.begin(newKeptRoleSweep(), walk.end, bus.StreamLeader{})
			}},
	} {
		cfg := harness.config
		cfg.roleKeepDrains = newRoleKeepGuards()
		cfg.keptSearchMax, cfg.sweeping = newest-cursor, row.sweeping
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
		return sent, sent >= 2
	})
	testwait.Quiet(t, "the claim's answer", claimed, 250*time.Millisecond,
		"the claim's search waits for the walk's, which no state shows, and synctest does not reach a NATS connection outside its bubble")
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
	wire := watchTakeoverWire(t, testnats.URL(t))
	far.claim(t, far.roles...)
	far.awaitAsked(t, walking, len(far.roles))

	startSweepThatOnlyClaimsWake(t, walking)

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
	if _, err := harness.client.JS().Publish("notifications.team.filler", []byte("x")); err != nil {
		t.Fatal(err)
	}
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	reads.Fail(bustest.LastRead, bus.KeptTopicPrefix+">", -1)
	reads.Damage(bus.KeptTopicPrefix+">", streamLastSeq(t, harness.client))
	clk := clocktest.New(time.Now())
	walking := *far.lane.deps.delivery
	walking.client, walking.clock = setupPublishTestClientOn(t, reads.URL()), clk
	far.claim(t, far.roles...)
	far.awaitAsked(t, walking, len(far.roles))

	startSweepThatOnlyClaimsWake(t, walking)

	pause := clk.Now().Add(keptWalkRestartPause)
	testwait.UntilBeforeAnswer(t, "the pause after a pass that could not begin its walk", "a claim's search for itself", far.lane.forwards, func() ([]time.Time, bool) {
		armed := clk.Armed()
		return armed, slices.ContainsFunc(armed, pause.Equal)
	})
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
			held := holdKeptWalk(t, reads, far.last)
			stop := func() {}
			if row.before || row.during {
				stop = startSweepUntilStopped(t, walking)
			}
			wire := watchTakeoverWire(t, testnats.URL(t))
			if row.before {
				stop()
			}
			far.claim(t, far.roles...)
			far.awaitAsked(t, walking, len(far.roles))

			startWalksThatOnlyClaimsWake(t, walking)
			testwait.Receive(t, "the walk that is held before its first find", held.begun)
			if row.during {
				stop()
			}
			if row.again {
				startSweepUntilStopped(t, walking)
			}
			held.begin()

			far.requireHandedOver(t)
			testwait.Receive(t, "the walk that is held past the claims' copies", held.passed)
			held.end()
			endedKeptWalk(t, walking)
			starts := keptSearchStarts(wire.count(harness.client).nexts)
			if twice := searchedTwice(starts, far.last); len(starts) == 0 || twice != nil {
				t.Errorf("the server searched the kept messages from %v, from %v more than once; want one walk for all %d claims", starts, twice, len(far.roles))
			}
		})
	}
}

func awaitSweepsPassOver(t *testing.T, cfg listenerDeliveryHandlerConfig) {
	t.Helper()
	walks := &cfg.roleKeepDrains.walks
	testwait.Eventually(t, "the end of the sweep's pass and of its handovers", func() bool {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		return walks.term == nil || !walks.term.passing && len(walks.term.sweep.slots) == 0
	})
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
	due := clk.Now().Add(unwokenWalkInterval)
	passComesDue := func() {
		t.Helper()
		clk.Set(due)
		due = due.Add(unwokenWalkInterval)
		clk.AwaitArmedAt(t, "the loop's next pass, which it plans once the former one is over", due)
	}
	startWalksThatOnlyClaimsWake(t, walking)
	clk.AwaitArmedAt(t, "the loop's first pass", due)
	passComesDue()
	passComesDue()
	awaitSweepsPassOver(t, walking)
	if starts := keptSearchStarts(wire.count(harness.client).nexts); len(starts) != 0 {
		t.Errorf("with no sweep and no claim, a pass that came due searched the kept messages from %v, want no search", starts)
	}

	far.lane.register(t, keptHolderOf(claimed))
	far.lane.claim(t, keptHolderOf(claimed), claimed)
	far.lane.await(t, 2)
	endedKeptWalk(t, walking)
	passComesDue()
	awaitSweepsPassOver(t, walking)
	if wakes := sweptRoleWakes(t, harness.client, unheld); len(wakes) != 0 {
		t.Fatalf("a walk with no sweep raised %v for role %s, whose copies it only read", wakes, unheld)
	}

	startSweepUntilStopped(t, walking)
	clk.Set(due)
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
	const role = "kept-sweep-end"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	held, released := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error {
		held <- struct{}{}
		<-released
		return nil
	})
	cfg := lane.deps.delivery
	lane.register(t, keptHolderOf(role))
	lane.claim(t, keptHolderOf(role), role)
	awaitKeptHandoversIdle(t, cfg, role)
	lane.keep(t, role, role, 1)
	startWalksThatOnlyClaimsWake(t, *cfg)
	ctx, end := context.WithCancel(context.Background())
	done := startKeptRoleSweep(ctx, *cfg)
	t.Cleanup(func() { end(); release() })
	cfg.roleKeepDrains.walks.sweepAgain()
	testwait.Receive(t, "the sweep's handover at its forward", held)
	testwait.Eventually(t, "the pass to have started its handovers", func() bool { return !keptSweepPassing(*cfg) })

	end()

	testwait.Quiet(t, "the end of the sweep", done, 250*time.Millisecond,
		"the sweep's end waits for the slot of the held handover, which no state shows, and synctest does not reach a handover, whose NATS connection lives outside its bubble")
	release()
	testwait.Receive(t, "the end of the sweep", done)
}

func TestAFarClaimIsServedWhileTheSweepsHandoversHoldEverySlot(t *testing.T) {
	t.Parallel()
	const claimed, beyond, late, keepFor = "kept-far-claim", "zz-kept-beyond", "kept-late", time.Minute
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	held, released := make(chan string, 2*roleKeepSweepHandovers), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	lane := newKeptLaneUnderClaim(t, harness, func(_ int, holder string, _ contracts.Envelope) error {
		if holder != keptHolderOf(claimed) {
			held <- holder
			<-released
		}
		return nil
	})
	cfg := lane.deps.delivery
	cfg.keptSearchMax = 1
	walks := &cfg.roleKeepDrains.walks
	for i := range roleKeepSweepHandovers {
		role := fmt.Sprintf("kept-busy-%02d", i)
		lane.register(t, keptHolderOf(role))
		lane.claim(t, keptHolderOf(role), role)
		awaitKeptHandoversIdle(t, cfg, role)
		lane.keep(t, role, role, 1)
	}
	lane.keep(t, beyond, beyond, 1)
	startSweepThatOnlyClaimsWake(t, *cfg)
	t.Cleanup(release)
	walks.sweepAgain()
	for i := range roleKeepSweepHandovers {
		testwait.Receive(t, fmt.Sprintf("handover %d of the sweep at its forward", i+1), held)
	}
	own := keptLane{role: claimed, keepFor: keepFor}
	writeCursorOn(t, harness.client, own, bus.KeptRoleCursor{Kept: keepUnendedOn(t, harness.client, own)}, 0)
	lane.keep(t, late, late, 1)
	var want []string
	for i := range 2 {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+claimed, fmt.Sprintf("%s-%d", claimed, i))
		if _, err := keepRoleMessage(harness.config, claimed, item, bus.KeepFor(keepFor, item.DedupeKey)); err != nil {
			t.Fatalf("keep copy %d of role %s: %v", i, claimed, err)
		}
		want = append(want, roleForwardDedupePrefix+item.DedupeKey)
	}
	alterKeptWalks(*cfg, func(walk *keptCopyWalk) { walk.leader.Name = "former" })

	lane.register(t, keptHolderOf(claimed))
	lane.claim(t, keptHolderOf(claimed), claimed)

	for i, key := range want {
		if got, handed := testwait.Within(lane.forwards, keepFor); got.key != key {
			t.Fatalf("with every slot of the sweep held, message %d of role %s, kept for %s, came as %+v (%t), want %s", i, claimed, keepFor, got, handed, key)
		}
	}
	if walks.sweepComesDue() {
		t.Error("with every slot of the sweep held, a pass that comes due starts a walk beside the one under way")
	}
	release()
	for _, role := range []string{beyond, late} {
		testwait.Eventually(t, "the wake report of role "+role+" from a pass after the held one", func() bool {
			return len(sweptRoleWakes(t, harness.client, role)) != 0
		})
	}
	testwait.Eventually(t, "the start of the next walk behind what the passes ended", func() bool {
		walks.mu.Lock()
		defer walks.mu.Unlock()
		return !walks.term.passing && walks.term.sweep.from != 0
	})
}

func keepManyOnAnotherRole(t *testing.T, client *bus.Client, role string, copies int) {
	t.Helper()
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kept := make([]natsgo.PubAckFuture, copies)
	for i := range kept {
		if kept[i], err = js.PublishAsync(bus.KeptRoleSubject(role), []byte("{}"), natsgo.StallWait(time.Minute)); err != nil {
			t.Fatalf("keep copy %d of role %s: %v", i, role, err)
		}
	}
	burstAcks(t, js, "the stream's acknowledgement of the copies of role "+role, kept)
}

func keptSearchesSent(reads *bustest.UnreadableReads) int {
	sent := 0
	for _, read := range reads.Reads() {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" {
			sent++
		}
	}
	return sent
}

func TestThreeClaimsBehindADenseStretchShareItsSearches(t *testing.T) {
	t.Parallel()
	const keptBetweenSweepsAtTenTimesTheTraffic, keepFor = 4560, time.Minute
	for _, row := range []struct {
		name   string
		before func(t *testing.T, cfg listenerDeliveryHandlerConfig)
	}{
		{name: "before the first walk", before: func(*testing.T, listenerDeliveryHandlerConfig) {}},
		{name: "after a walk under a former leader", before: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
			finishKeptWalk(t, cfg)
			alterKeptWalks(cfg, func(walk *keptCopyWalk) { walk.leader.Name = "former" })
		}},
		{name: "after a walk that failed", before: func(t *testing.T, cfg listenerDeliveryHandlerConfig) {
			cfg.roleKeepDrains.walks.fail(beginKeptWalk(t, cfg), false)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			own := bustest.StartUnreadableReads(t, testnats.URL(t))
			harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, own.URL()))
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			keepUnended(t, harness.client, "dense-first")
			row.before(t, *lane.deps.delivery)
			keepManyOnAnotherRole(t, harness.client, "dense-other", keptBetweenSweepsAtTenTimesTheTraffic)
			roles := []string{"dense-a", "dense-b", "dense-c"}
			want := map[string][]string{}
			for _, role := range roles {
				for i := range 2 {
					item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("%s-%d", role, i))
					if _, err := keepRoleMessage(harness.config, role, item, bus.KeepFor(keepFor, item.DedupeKey)); err != nil {
						t.Fatalf("keep copy %d of role %s: %v", i, role, err)
					}
					want[keptHolderOf(role)] = append(want[keptHolderOf(role)], roleForwardDedupePrefix+item.DedupeKey)
				}
			}
			shared := bustest.StartUnreadableReads(t, testnats.URL(t))
			walking := *lane.deps.delivery
			walking.client = setupPublishTestClientOn(t, shared.URL())
			before, most := keptSearchesSent(own), len(roles)*200

			for _, role := range roles {
				lane.register(t, keptHolderOf(role))
				lane.claim(t, keptHolderOf(role), role)
			}
			testwait.Until(t, "each of the three claims to ask for a walk, or to search on past its share", func() (int, bool) {
				sent, walks := keptSearchesSent(own)-before, &walking.roleKeepDrains.walks
				walks.mu.Lock()
				defer walks.mu.Unlock()
				return sent, sent > most || sent == most && walks.wanted == 1
			})
			startWalksThatOnlyClaimsWake(t, walking)

			got := map[string][]string{}
			for _, forwarded := range lane.await(t, 2*len(roles)) {
				got[forwarded.holder] = append(got[forwarded.holder], forwarded.key)
			}
			for holder, keys := range want {
				if !slices.Equal(got[holder], keys) {
					t.Errorf("%s got %v, want its two messages kept for %s, %v", holder, got[holder], keepFor, keys)
				}
			}
			if sent := keptSearchesSent(own) - before; sent > most {
				t.Errorf("the three claims sent %d searches of their own, want at most %d, 200 for each", sent, most)
			}
			if sent, one := keptSearchesSent(shared), 1+keptBetweenSweepsAtTenTimesTheTraffic+2*len(roles); sent != one {
				t.Errorf("the walks for the three claims sent %d searches, want %d, one for each kept message", sent, one)
			}
		})
	}
}

func TestAFarClaimIsServedBetweenTwoReadsOfASweepsWalk(t *testing.T) {
	t.Parallel()
	const ahead = "kept-ahead"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	// #13421's first pass walks the kept messages from the stream's start, as #15424's first pass
	// did, and records where it read through; the sweep below takes that record and walks the
	// stretch past it, so its first read is at start.
	keepEndedOnOtherRoles(t, harness.client, ahead+"-before", 1)
	listed := newKeptRoleSweep()
	sweepAgain(t, harness.config, listed)
	start := listed.mark.Sequence + 1
	head := keepUnended(t, harness.client, ahead)
	keepEndedOnOtherRoles(t, harness.client, ahead+"-after", 2)
	far := keepFarFromTheirCursors(t, harness, "kept-served-between", 0, 1)
	claimed := far.roles[0]
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	walking := *far.lane.deps.delivery
	walking.client = setupPublishTestClientOn(t, reads.URL())
	// The test holds two reads of the walk for as long as the claim and its handover take; with
	// roleKeepSlowRead as its bound, a hold over 1 s on a slow runner would end the walk at that read.
	// No read of this walk is slow for its bound, so the walk reads the whole stretch it is held in.
	walking.keptWalkSlowRead = time.Hour
	begun, asked, served := make(chan struct{}), make(chan struct{}), make(chan struct{})
	begin := sync.OnceFunc(func() { close(begun) })
	ask, serve := sync.OnceFunc(func() { close(asked) }), sync.OnceFunc(func() { close(served) })
	reads.Before(func(read bustest.StoredRead) {
		switch {
		case read.Kind != bustest.NextRead:
		case read.Seq == start:
			begin()
			<-asked
		case read.Seq == head+1:
			<-served
		}
	})
	startSweepThatOnlyClaimsWake(t, walking)
	t.Cleanup(func() { ask(); serve() })
	walking.roleKeepDrains.walks.sweepAgain()
	testwait.Receive(t, "the first read of the sweep's walk", begun)

	far.claim(t, claimed)
	far.awaitAsked(t, walking, 1)
	ask()

	far.requireHandedOver(t)
	serve()
	testwait.Eventually(t, "the sweep's wake report of role "+ahead, func() bool {
		return len(sweptRoleWakes(t, harness.client, ahead)) == 1
	})
	if walk := endedKeptWalk(t, walking); walk.through != walk.end.Sequence || len(walk.lanes[ahead][0]) != 1 || len(walk.lanes[claimed][0]) != 3 {
		t.Errorf("the sweep's walk ended at %d of %d with %d copies of role %s and %d of role %s, want the whole stretch with 1 and 3: a claim served in between takes none of them away",
			walk.through, walk.end.Sequence, len(walk.lanes[ahead][0]), ahead, len(walk.lanes[claimed][0]), claimed)
	}
}

func TestAClaimsWalkReadsOnlyWhatNoWalkHasPassed(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	cfg, ctx := harness.config, testwait.Context(t)
	lower, higher := keptLane{role: "kept-walked-lower"}, keptLane{role: "kept-walked-higher"}
	first := keepUnendedOn(t, harness.client, lower)
	between := keepUnended(t, harness.client, "kept-walked-between")
	later := keepUnendedOn(t, harness.client, higher)
	wire := watchTakeoverWire(t, testnats.URL(t))
	requireWalked := func(from uint64, want ...uint64) {
		t.Helper()
		cfg.roleKeepDrains.walks.ask(&keptWalkAwaited{news: make(chan struct{}), from: from})
		walkForClaims(ctx, cfg)
		if starts := keptSearchStarts(wire.count(harness.client).nexts); !slices.Equal(starts, want) {
			t.Fatalf("the walk for a claim from %d searched from %v, want %v", from, starts, want)
		}
	}
	requireWalked(later, later)
	next := keepUnendedOn(t, harness.client, higher)
	requireWalked(later, later+1)
	requireWalked(first, first, between)

	for _, row := range []struct {
		lane        keptLane
		after, want uint64
	}{
		{lower, 0, first},
		{higher, 0, later},
		{higher, later, next},
	} {
		stored, _, err := nextKeptCopyOn(ctx, cfg, row.lane, row.after, bus.KeptSearch{})
		if err != nil || stored.Sequence != row.want {
			t.Errorf("behind the three walks role %s's copy after %d is the one at %d (%v), want the one at %d", row.lane.role, row.after, stored.Sequence, err, row.want)
		}
	}
}

func TestAWalkWhoseEndLeavesServesClaimsOnlyWhereALaterWalkBeganBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		first    bool
		searches bool
	}{
		{name: "its end leaves after a later walk began"},
		{name: "its end leaves before a later walk began", first: true, searches: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			cfg, ctx := harness.config, testwait.Context(t)
			lane := keptLane{role: "kept-end-leaves"}
			waiting := keepUnendedOn(t, harness.client, lane)
			keepUnendedOn(t, harness.client, lane)
			end := keepUnended(t, harness.client, lane.role+"-end")
			walk := func(from uint64) {
				cfg.roleKeepDrains.walks.ask(&keptWalkAwaited{news: make(chan struct{}), from: from})
				walkForClaims(ctx, cfg)
			}
			leave := func() {
				if err := harness.client.JS().DeleteMsg(bus.Stream, end); err != nil {
					t.Fatalf("delete the walk's end at %d: %v", end, err)
				}
			}
			walk(waiting)
			newer := keepUnended(t, harness.client, lane.role+"-newer")
			if row.first {
				leave()
			}
			walk(newer)
			if !row.first {
				leave()
			}
			wire := watchTakeoverWire(t, testnats.URL(t))

			stored, _, err := nextKeptCopyOn(ctx, cfg, lane, waiting-1, bus.KeptSearch{})

			if err != nil || stored.Sequence != waiting {
				t.Errorf("the lane's next copy is the one at %d (%v), want the one at %d", stored.Sequence, err, waiting)
			}
			if starts := keptSearchStarts(wire.count(harness.client).nexts); (len(starts) != 0) != row.searches {
				t.Errorf("the claim searched the kept messages from %v; searched for itself: %t, want %t", starts, len(starts) != 0, row.searches)
			}
		})
	}
}

func TestAWalkJoinsAClaimsOwnSearchOnlyWhileTheStreamHoldsItsWitness(t *testing.T) {
	t.Parallel()
	const crossed = 3
	for _, row := range []struct {
		name  string
		found bool
	}{
		{name: "the walk found a later copy", found: true},
		{name: "a later copy stands past the walk"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			client, cfg, ctx := harness.client, harness.config, testwait.Context(t)
			lane := keptLane{role: "kept-tail-lost"}
			cursor := keepUnendedOn(t, client, lane)
			snap, err := testnats.SnapshotStream(ctx, client.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			keepManyOnAnotherRole(t, client, lane.role+"-lost", crossed+1)
			keepUnendedOn(t, client, lane)
			_, searched, err := client.NextKeptMessageWithin(ctx, lane.subject(), cursor, bus.KeptSearch{}, keptSearchReach, crossed)
			if !errors.Is(err, bus.ErrKeptSearchYield) || searched.Through != cursor+crossed {
				t.Fatalf("the claim's own search got through %d (%v), want %d and bus.ErrKeptSearchYield", searched.Through, err, cursor+crossed)
			}
			restoreNotificationStream(t, client, snap)
			waiting := keepUnendedOn(t, client, lane)
			keepManyOnAnotherRole(t, client, lane.role+"-again", crossed)
			if row.found {
				keepUnendedOn(t, client, lane)
			}
			cfg.roleKeepDrains.walks.ask(&keptWalkAwaited{news: make(chan struct{}), from: searched.Through})
			walkForClaims(ctx, cfg)
			if !row.found {
				keepUnendedOn(t, client, lane)
			}

			stored, _, err := nextKeptCopyOn(ctx, cfg, lane, cursor, searched)

			if waiting != cursor+1 || err != nil || stored.Sequence != waiting {
				t.Errorf("after the stream lost its tail the claim's next copy is the one at %d (%v), want the one at %d, right past the cursor at %d: the search that passed it rests on a message that left", stored.Sequence, err, waiting, cursor)
			}
		})
	}
}

func TestAFailedWalkReplacesOnlyTheFormerOnesThatItCovers(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	cfg, ctx := harness.config, testwait.Context(t)
	// #13421's first pass walks the kept messages from the stream's start, as #15424's first pass
	// did, and reads through the newest kept message; each pass after it walks the stretch past that.
	keepEndedOnOtherRoles(t, harness.client, "kept-fails-before", 1)
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	first := keepUnended(t, harness.client, "kept-fails-first")
	second := keepUnended(t, harness.client, "kept-fails-second")
	keepUnended(t, harness.client, "kept-fails-last")
	var last atomic.Uint64
	reads.FailWhere(func(read bustest.StoredRead) bool {
		return read.Kind == bustest.NextRead && read.Seq > last.Load()
	})
	for _, seq := range []uint64{second, first, first} {
		last.Store(seq)
		if walk, walked := walkKeptRoles(ctx, cfg, sweep); walked || walk == nil || walk.through != seq {
			t.Fatalf("the pass whose walk cannot read past %d ended with %+v, came to its end: %t; want it to fail there", seq, walk, walked)
		}
	}

	var reached []uint64
	for _, part := range cfg.roleKeepDrains.walks.view(keptLane{}, 0).parts {
		reached = append(reached, part.through)
	}

	if want := []uint64{second, first}; !slices.Equal(reached, want) {
		t.Errorf("after one walk that failed past %d and two that failed past %d the walks kept reach %v, want %v", second, first, reached, want)
	}
}

// TestFinishedSweepPassesLeaveOneWalk: each pass of #13421's sweep walks from the oldest copy it
// holds, and its finished walk replaces the walks before it, as #15424's does. So the listener keeps
// one walk, and the next claim reads one end (stretchesForClaims), however many passes ran.
func TestFinishedSweepPassesLeaveOneWalk(t *testing.T) {
	t.Parallel()
	_, harness := unreadableHarness(t)
	cfg, ctx := harness.config, testwait.Context(t)
	keepEndedOnOtherRoles(t, harness.client, "kept-one-walk-before", 1)
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	const passes = 4
	for pass := range passes {
		kept := keepUnended(t, harness.client, fmt.Sprintf("kept-one-walk-%d", pass))
		walk, walked := walkKeptRoles(ctx, cfg, sweep)
		if !walked || walk == nil || walk.from > kept || walk.through < kept {
			t.Fatalf("sweep pass %d ended with %+v, came to its end: %t; want it to walk the copy kept at %d", pass, walk, walked, kept)
		}
		sweepWalkedRoles(ctx, cfg, sweep, walk, walked)
	}
	leader, err := cfg.client.StreamLeader(ctx)
	if err != nil {
		t.Fatalf("read the stream's leader: %v", err)
	}
	walks := &cfg.roleKeepDrains.walks
	walks.mu.Lock()
	kept := len(walks.walks)
	walks.mu.Unlock()
	if ends := walks.ends(leader); kept != 1 || len(ends) != 1 {
		t.Errorf("after %d finished sweep passes the listener keeps %d walks with %d ends for a claim to read, want 1 walk and 1 end", passes, kept, len(ends))
	}
}

func TestAClaimGetsPastTheCopiesThatAWalkDidNotSee(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	cfg, ctx := harness.config, testwait.Context(t)
	lane := keptLane{role: "kept-unseen"}
	keepManyOnAnotherRole(t, harness.client, lane.role+"-between", 250)
	waiting := keepUnendedOn(t, harness.client, lane)
	keepUnendedOn(t, harness.client, lane)
	walk := beginKeptWalk(t, cfg)
	cfg.roleKeepDrains.walks.reached(walk, walk.end.Sequence)
	cfg.roleKeepDrains.walks.finish(walk)

	stored, searched, err := nextKeptCopyOn(ctx, cfg, lane, 0, bus.KeptSearch{})
	if awaited := new(*keptWalkAwaited); !errors.As(err, awaited) {
		t.Fatalf("the first pass of the claim answered the copy at %d (%v), want it to end after 200 messages", stored.Sequence, err)
	}
	stored, _, err = nextKeptCopyOn(ctx, cfg, lane, 0, searched)

	if err != nil || stored.Sequence != waiting {
		t.Errorf("the second pass answered the copy at %d (%v), want the one at %d: the walk's end, past copies that it did not see, must not send the claim back to its cursor", stored.Sequence, err, waiting)
	}
}

func TestAClaimOnAListenerWithoutTheLeaseHasTheKeptMessagesWalkedForIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		active bool
	}{
		{name: "before its first bind"},
		{name: "beside the listener that holds the lease", active: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, holder, machine = "kept-no-lease", "ses_kept_no_lease", "kept-no-lease"
			uri, binary := testnats.URL(t), pacedMoveListenerBinary(t)
			if row.active {
				startMoveListenerOf(t, binary, uri, machine, false)
			}
			listener := launchMoveListenerOf(t, binary, uri, machine, true)
			if !row.active {
				listener.Control.AwaitReached(t, 0, initialBindHold(t, listener))
			}
			client := connectPublisher(t, uri)
			ended := keepUnended(t, client, role)
			writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ended}, 0)
			keepManyOnAnotherRole(t, client, role+"-between", 200)
			keepUnended(t, client, role)
			keepUnended(t, client, role)
			wire := watchTakeoverWire(t, uri)

			registerAsTheClientDoes(t, listener.Port, consumerRegistration(holder, "epoch-1"))
			postAsTheClientDoes(t, listener.Port, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`, "the claim of "+role)

			for begun := 0; begun < 2; {
				request := testwait.Receive(t, fmt.Sprintf("search %d of 2 from the claim's cursor: its own, which ends after 200 messages, and then the walk's", begun+1), wire.messages)
				if request.Subject != "$JS.API.STREAM.MSG.GET."+bus.Stream {
					continue
				}
				var read struct {
					Seq  uint64 `json:"seq"`
					Next string `json:"next_by_subj"`
				}
				if err := json.Unmarshal(request.Data, &read); err != nil {
					t.Fatalf("decode a stored-message read %q: %v", request.Data, err)
				}
				if read.Seq == ended+1 && bus.SubjectContains(bus.KeptTopicPrefix+">", read.Next) {
					begun++
				}
			}
			if row.active {
				requireStandbyBeforeBind(t, listener)
			}
		})
	}
}

type sweptRole struct {
	copies   []uint64
	cursor   uint64
	claim    uint64
	wakes    []string
	forwards uint64
}

func readSweptRole(t *testing.T, client *bus.Client, role, holder string) sweptRole {
	t.Helper()
	ctx, lane := testwait.Context(t), keptLane{role: role}
	copies, err := readStored(ctx, client, lane.subject())
	if err != nil {
		t.Fatalf("read the kept copies of role %s: %v", role, err)
	}
	cursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		t.Fatalf("read the cursor of role %s: %v", role, err)
	}
	claims, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role claims: %v", err)
	}
	read := sweptRole{cursor: cursor.Sequence, forwards: storedForwards(t, client, contracts.LegacyAgentSubject(holder))}
	for _, stored := range copies {
		read.copies = append(read.copies, stored.Sequence)
	}
	for _, wake := range sweptRoleWakes(t, client, role) {
		read.wakes = append(read.wakes, wake.DedupeKey)
	}
	claim, err := claims.Get(store.RoleClaimKeyOf(role))
	if err == nil {
		read.claim = claim.Revision()
	} else if !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the claim of role %s: %v", role, err)
	}
	return read
}

func passKeptWalks(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	planned := func(after time.Time) time.Time {
		return testwait.Until(t, "the walks' loop to plan the pass after its last one", func() (time.Time, bool) {
			armed := listener.Control.NamedClock(t, observationKeptWalksClockName).Armed
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[len(armed)-1], armed[len(armed)-1].After(after)
		})
	}
	due := planned(time.Time{})
	for range 2 {
		listener.Control.SetNamedClock(t, observationKeptWalksClockName, due)
		due = planned(due)
	}
}

func TestAListenerWithoutTheLeaseMakesNoneOfTheSweepsWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		active bool
	}{
		{name: "before its first bind"},
		{name: "beside the listener that holds the lease", active: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const unheld, held, holder, machine = "no-lease-unheld", "no-lease-held", "ses_no_lease_held", "no-lease"
			uri, binary, ownClock := testnats.URL(t), moveListenerBinary(t), observationKeptWalksSetting+"=1"
			var active *listenertest.Listener
			if row.active {
				active = startMoveListenerOf(t, binary, uri, machine, false, ownClock)
			}
			listener := launchMoveListenerOf(t, binary, uri, machine, true, ownClock)
			if !row.active {
				listener.Control.AwaitReached(t, 0, initialBindHold(t, listener))
			}
			client := connectPublisher(t, uri)
			registerAsTheClientDoes(t, listener.Port, consumerRegistration(holder, "epoch-1"))
			if _, _, err := listenertest.OpenRoleRegistry(t, client.Conn).SetRole(holder, machine, held, false); err != nil {
				t.Fatalf("store the claim of %s by %s: %v", held, holder, err)
			}
			for _, role := range []string{unheld, held} {
				ended := keepUnended(t, client, role)
				writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ended}, 0)
				keepUnended(t, client, role)
				keepUnended(t, client, role)
			}
			read := func() map[string]sweptRole {
				t.Helper()
				return map[string]sweptRole{unheld: readSweptRole(t, client, unheld, holder), held: readSweptRole(t, client, held, holder)}
			}
			before := read()
			walked := func(by *listenertest.Listener) int64 {
				t.Helper()
				return counterValue(t, processMetrics(by.Port)(t), "envoy_role_kept_sweep_walked_total")
			}
			requireNoSweep := func() {
				t.Helper()
				if read := walked(listener); read > 0 {
					t.Errorf("the passes that came due read %d kept copies for a sweep, want none", read)
				}
			}

			passKeptWalks(t, listener)

			requireNoSweep()
			if after := read(); !reflect.DeepEqual(after, before) {
				t.Errorf("the passes that came due took what a sweep writes from %+v to %+v, want no write", before, after)
			}

			sweeping := listener
			if row.active {
				requireStandbyBeforeBind(t, listener)
				sweeping = active
			} else {
				releaseFirstBind(t, listener)
			}
			after := testwait.Until(t, "the writes of the sweep that the listener with the lease makes", func() (map[string]sweptRole, bool) {
				passKeptWalks(t, sweeping)
				if row.active {
					passKeptWalks(t, listener)
				}
				now := read()
				return now, len(now[unheld].wakes) != 0 && now[held].forwards >= 2 && now[held].cursor != before[held].cursor
			})
			if wakes := after[unheld].wakes; after[held].forwards != 2 || len(slices.Compact(slices.Sorted(slices.Values(wakes)))) != len(wakes) {
				t.Errorf("the sweep handed over %d copies of 2 and raised the wakes %v, want each once", after[held].forwards, wakes)
			}
			if read := walked(sweeping); read <= 0 {
				t.Errorf("the listener with the lease counts %d kept copies that its sweep read, want some", read)
			}
			if after[unheld].claim != 0 {
				t.Errorf("the sweep gave role %s, which no session claimed, the claim at revision %d", unheld, after[unheld].claim)
			}
			if row.active {
				requireNoSweep()
			}
		})
	}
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
		switch searches.Add(1) {
		case inTheFirstWalk:
			far.awaitAsked(t, walking, claims)
			cluster.MoveStreamLeader(t, bus.Stream, 1)
			cluster.AwaitLeaderInterest(t, bus.Stream, 0)
			clk.Advance(keptWalkLeaderRecheck)
		case theSecondWalksFirst:
			far.awaitAsked(t, walking, claims)
			cluster.MoveStreamLeader(t, bus.Stream, 2)
			cluster.AwaitLeaderInterest(t, bus.Stream, 0)
			clk.Advance(keptWalkLeaderRecheck)
		}
	})
	wire := watchTakeoverWire(t, cluster.URL())
	far.claim(t, far.roles...)
	far.awaitAsked(t, walking, claims)

	startSweepThatOnlyClaimsWake(t, walking)

	clk.AwaitArmedAt(t, "the pause before a third walk", began.Add(2*keptWalkLeaderRecheck+keptWalkRestartPause))
	if sent := searches.Load(); sent != theSecondWalksFirst {
		t.Errorf("the walks sent %d searches before the pause, want %d: the second one ended before its first find", sent, theSecondWalksFirst)
	}
	clk.Advance(keptWalkRestartPause)
	far.requireHandedOver(t)
	endedKeptWalk(t, walking)
	starts := keptSearchStarts(wire.count(client).nexts)
	past := slices.IndexFunc(kept, func(stored bus.StoredMessage) bool { return stored.Sequence >= far.froms[far.roles[0]] })
	if want := theSecondWalksFirst + len(kept) - past; len(starts) != want {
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
