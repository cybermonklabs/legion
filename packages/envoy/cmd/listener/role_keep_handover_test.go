package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type keptHandover struct {
	holder string
	key    string
	msgID  string
}

type keptLaneUnderClaim struct {
	harness listenerDeliveryHarness
	deps    *listenerDeps

	mu       sync.Mutex
	handed   []keptHandover
	forwards chan keptHandover
}

func newKeptLaneUnderClaim(t *testing.T, harness listenerDeliveryHarness, forward func(attempt int, holder string, item contracts.Envelope) error) *keptLaneUnderClaim {
	t.Helper()
	lane := &keptLaneUnderClaim{harness: harness, forwards: make(chan keptHandover, 64)}
	var attempts atomic.Int32
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(subject string, item contracts.Envelope, msgID string, _ time.Duration) error {
		holder := strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
		if err := forward(int(attempts.Add(1)), holder, item); err != nil {
			return err
		}
		body, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("marshal the forward to %s: %w", holder, err)
		}
		if err := harness.client.Conn.PublishMsg(&natsgo.Msg{
			Subject: subject, Data: body, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}},
		}); err != nil {
			return fmt.Errorf("publish the forward to %s: %w", holder, err)
		}
		handed := keptHandover{holder: holder, key: item.DedupeKey, msgID: msgID}
		lane.mu.Lock()
		lane.handed = append(lane.handed, handed)
		lane.mu.Unlock()
		lane.forwards <- handed
		return nil
	})
	lane.deps = holdRouteBounds(&listenerDeps{
		client:    harness.client,
		registry:  harness.registry,
		sessions:  harness.sessions,
		delivery:  &cfg,
		confirmed: newConfirmedRecord(t),
	})
	return lane
}

func (l *keptLaneUnderClaim) keep(t *testing.T, role, prefix string, count int) []string {
	t.Helper()
	keys := make([]string, 0, count)
	for index := range count {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("%s-%02d", prefix, index))
		if _, err := keepRoleMessage(l.harness.config, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", index, l.harness.logs.String())
		}
		keys = append(keys, roleForwardDedupePrefix+item.DedupeKey)
	}
	return keys
}

func (l *keptLaneUnderClaim) deliver(t *testing.T, item contracts.Envelope) {
	t.Helper()
	coreNATSDeliveryHandler(*l.deps.delivery)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
}

func (l *keptLaneUnderClaim) register(t *testing.T, sessionID string) {
	t.Helper()
	if err := l.harness.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func (l *keptLaneUnderClaim) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	roleSetHandler(l.deps, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"`+sessionID+`","role":"`+role+`"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("claim of %s for %s: status %d, body %s", role, sessionID, recorder.Code, recorder.Body.String())
	}
}

func (l *keptLaneUnderClaim) await(t *testing.T, count int) []keptHandover {
	t.Helper()
	collected := make([]keptHandover, 0, count)
	for len(collected) < count {
		collected = append(collected, testwait.Receive(t,
			fmt.Sprintf("forward %d of the %d copies the drain hands over, after %+v", len(collected)+1, count, collected), l.forwards))
	}
	return collected
}

func awaitHandoverPause(t *testing.T, clk *clocktest.Fake, pause time.Duration) {
	t.Helper()
	clk.AwaitArmedAt(t, fmt.Sprintf("the handover's pause of %s before its next walk", pause), clk.Now().Add(pause))
}

func passHandoverPause(t *testing.T, clk *clocktest.Fake, pause time.Duration) {
	t.Helper()
	awaitHandoverPause(t, clk, pause)
	clk.Advance(pause)
}

func startDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) <-chan error {
	ended := make(chan error, 1)
	go func() {
		if err := drainKeptRole(ctx, cfg, role, now); !testwait.PastGiveUp(ctx) {
			ended <- err
		}
	}()
	return ended
}

type handoverEnd struct {
	paused bool
	err    error
	armed  []time.Time
}

func endedOrPaused(t *testing.T, clk *clocktest.Fake, pause time.Duration, ended <-chan error) handoverEnd {
	t.Helper()
	if pause == roleHolderReadTimeout {
		t.Fatalf("endedOrPaused cannot tell a pause of %s from a read bounded by roleHolderReadTimeout", pause)
	}
	at := clk.Now().Add(pause)
	return testwait.Until(t, fmt.Sprintf("the handover to end or to arm its pause of %s", pause), func() (handoverEnd, bool) {
		select {
		case err := <-ended:
			return handoverEnd{err: err}, true
		default:
		}
		armed := clk.Armed()
		return handoverEnd{paused: slices.Contains(armed, at), armed: armed}, slices.Contains(armed, at)
	})
}

func endedOrAsleep(t *testing.T, sleeps *clocktest.Fake, ended <-chan error) (wakes time.Time, end handoverEnd) {
	t.Helper()
	testwait.Eventually(t, "the handover to end or to sleep before it looks again", func() bool {
		select {
		case err := <-ended:
			end = handoverEnd{err: err}
			return true
		default:
		}
		armed := sleeps.Armed()
		if end.paused = len(armed) != 0; end.paused {
			wakes = slices.MinFunc(armed, time.Time.Compare)
		}
		return end.paused
	})
	return wakes, end
}

func (l *keptLaneUnderClaim) keys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := make([]string, 0, len(l.handed))
	for _, handed := range l.handed {
		keys = append(keys, handed.key)
	}
	return keys
}

func TestOneClaimHandsOverAKeptLaneLongerThanOneWalkOfIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-budget"
		holder = "ses_kept_handover_budget"
		walk   = 5
		copies = walk + 5
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	lane.deps.delivery.keptDrainMax = walk
	keys := lane.keep(t, role, "kept-handover-budget", copies)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	handed := lane.await(t, copies)

	for _, forwarded := range handed {
		if forwarded.holder != holder {
			t.Fatalf("a copy under %s reached %s, want the role's one holder %s", forwarded.key, forwarded.holder, holder)
		}
	}
	if forwarded := lane.keys(); !slices.Equal(forwarded, keys) {
		t.Fatalf("the claim handed over %v, want every kept copy once and in the order it was kept: %v", forwarded, keys)
	}
}

func TestAKeptCopyWhoseForwardFailedReachesTheHolderWithNoSecondClaim(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-retry"
		holder = "ses_kept_handover_retry"
	)
	failed := make(chan int, 1)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt == 1 {
			failed <- attempt
			return fmt.Errorf("the forward this listener's first walk of the lane ended on")
		}
		return nil
	})
	clk := clocktest.New(time.Now())
	lane.deps.delivery.clock = clk
	keys := lane.keep(t, role, "kept-handover-retry", 1)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	testwait.Receive(t, "the first walk's forward, which fails", failed)
	passHandoverPause(t, clk, roleKeepDrainRetryPause)
	handed := lane.await(t, 1)

	if handed[0].holder != holder || handed[0].key != keys[0] {
		t.Fatalf("the copy that reached a holder is %+v, want %s to %s", handed[0], keys[0], holder)
	}
}

func TestADrainStopsWhenTheRoleChangesHolderUnderIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role    = "kept-handover-moved"
		first   = "ses_kept_handover_first"
		second  = "ses_kept_handover_second"
		copies  = 4
		changed = 2
	)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt == changed {
			if _, _, err := harness.registry.SetRole(second, "test-machine", role, false); err != nil {
				t.Errorf("claim %s for %s: %v", role, second, err)
			}
		}
		return nil
	})
	keys := lane.keep(t, role, "kept-handover-moved", copies)
	lane.register(t, first)
	lane.register(t, second)

	lane.claim(t, first, role)
	handed := lane.await(t, copies)

	for index, forwarded := range handed {
		want := first
		if index >= changed {
			want = second
		}
		if forwarded.holder != want || forwarded.key != keys[index] {
			t.Fatalf("copy %d is %+v, want %s to %s: the copies kept after the role changed holder are the new holder's",
				index, forwarded, keys[index], want)
		}
	}
}

func TestAHandoverWalksPastMoreExpiredCopiesThanItsIdleWalksAllow(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role    = "kept-handover-expired"
		holder  = "ses_kept_handover_expired"
		scan    = 4
		expired = (roleKeepDrainIdleRounds + 1) * scan
		fresh   = 3
	)
	cfg := harness.config
	cfg.keptScanMax = scan
	var forwarded []string
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwarded = append(forwarded, item.DedupeKey)
		return nil
	})
	var want []string
	for i := range expired + fresh {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-handover-expired-%04d", i))
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		if i >= expired {
			want = append(want, roleForwardDedupePrefix+item.DedupeKey)
		}
	}
	judged := 0
	now := func() time.Time {
		judged++
		if judged <= expired {
			return time.Now().Add(roleKeepWindow + time.Minute)
		}
		return time.Now()
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	if err := drainKeptRole(testwait.Context(t), cfg, role, now); err != nil {
		t.Fatalf("drain role %s's kept lane: %v", role, err)
	}

	if !slices.Equal(forwarded, want) {
		t.Fatalf("the handover forwarded %v, want the %d copies lying behind %d expired ones: %v", forwarded, fresh, expired, want)
	}
}

func TestAHandoverRetriesMoreFailedWalksThanItsIdleWalksAllow(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role     = "kept-handover-failures"
		holder   = "ses_kept_handover_failures"
		failures = roleKeepDrainIdleRounds + 1
	)
	failed := make(chan int, failures)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt <= failures {
			failed <- attempt
			return fmt.Errorf("forward %d, which this listener's bus did not take", attempt)
		}
		return nil
	})
	clk := clocktest.New(time.Now())
	lane.deps.delivery.clock = clk
	keys := lane.keep(t, role, "kept-handover-failures", 1)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	var pause time.Duration
	for walk := 1; walk <= failures; walk++ {
		testwait.Receive(t, fmt.Sprintf("the forward of failed walk %d of %d", walk, failures), failed)
		pause = roleKeepDrainBackoff(pause)
		passHandoverPause(t, clk, pause)
	}
	handed := lane.await(t, 1)

	if handed[0].holder != holder || handed[0].key != keys[0] {
		t.Fatalf("the copy that reached a holder is %+v, want %s to %s after %d failed walks", handed[0], keys[0], holder, failures)
	}
}

func TestAHandoverResolvesTheHolderOfAWalkAfterThePauseBeforeIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-released"
		holder = "ses_kept_handover_released"
		copies = 2
	)
	ctx := testwait.Context(t)
	var first uint64
	for i := range copies {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-handover-released-%02d", i))
		kept, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
		if err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		if i == 0 {
			first = kept.sequence
		}
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	var attempts []string
	failed := make(chan struct{})
	clk := clocktest.New(time.Now())
	cfg := harness.config
	cfg.clock = clk
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		attempts = append(attempts, item.DedupeKey)
		if len(attempts) > 1 {
			return nil
		}
		close(failed)
		return errors.New("the forward this listener's first walk of the lane ended on")
	})
	ended := startDrain(ctx, cfg, role, time.Now)

	testwait.Receive(t, "the first walk's forward, which fails", failed)
	awaitHandoverPause(t, clk, roleKeepDrainRetryPause)
	if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
	clk.Advance(roleKeepDrainRetryPause)
	err := testwait.Receive(t, "the handover to end after its pause", ended)

	if len(attempts) != 1 {
		t.Fatalf("the handover forwarded %v; only the first was attempted while %s held the role, and the copies behind it belong to whoever claims it next", attempts, holder)
	}
	if err != nil {
		t.Fatalf("the handover of role %s's kept lane reported %v; want none: its last walk had no live holder and stopped at the copy that waits for the next one", role, err)
	}
	stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if want := (bus.KeptRoleCursor{ForwardUnconfirmed: first}); stored.Sequence == 0 || !reflect.DeepEqual(stored.Cursor, want) {
		t.Fatalf("role %s's drain cursor is %+v at %d; want %+v: its first walk's claim released with no copy passed, and the first copy named as one whose forward may have reached the holder, since the forward's error does not say that nothing was stored",
			role, stored.Cursor, stored.Sequence, want)
	}
}

func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	pass := *sweep
	if walk, walked := walkKeptRoles(ctx, cfg, &pass); walk != nil {
		sweepWalkedRoles(ctx, cfg, &pass, walk, walked)
		*sweep = pass
	}
}

func startSweepingWalks(ctx context.Context, cfg listenerDeliveryHandlerConfig, interval, phase time.Duration) <-chan struct{} {
	startKeptRoleSweep(ctx, cfg)
	return startKeptRoleWalks(ctx, cfg, interval, phase)
}

func sweepOnce(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	sweepPassEnded(ctx, cfg, newKeptRoleSweep())
}

func sweepAgain(t *testing.T, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	t.Helper()
	sweepPassEnded(testwait.Context(t), cfg, sweep)
}

func sweepUntil(t *testing.T, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep, what string, done func() bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		sweepAgain(t, cfg, sweep)
		return done()
	})
}

func sweepPassEnded(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	sweepKeptRoleLanes(ctx, cfg, sweep)
	for range roleKeepSweepHandovers {
		sweep.slots <- struct{}{}
	}
	for range roleKeepSweepHandovers {
		<-sweep.slots
	}
}

func sweptRoleWakes(t *testing.T, client *bus.Client, role string) []contracts.Envelope {
	t.Helper()
	reports, err := readStored(testwait.Context(t), client, bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("read the wake reports: %v", err)
	}
	var found []contracts.Envelope
	for _, stored := range reports {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode the wake report stored at %d: %v", stored.Sequence, err)
		}
		var report wakeReport
		if err := json.Unmarshal([]byte(item.Payload), &report); err != nil {
			t.Fatalf("decode the payload of the wake report stored at %d: %v", stored.Sequence, err)
		}
		if report.Role == role && item.DedupeKey == wakeKey(role, time.UnixMilli(report.At)) {
			found = append(found, item)
		}
	}
	return found
}

func TestTheSweepHandsOverALaneNoHandoverIsDraining(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-sweep-stranded"
		unheld = "kept-sweep-unheld"
		holder = "ses_kept_sweep_stranded"
		copies = 3
	)
	cfg := harness.config
	forwards := make(chan string, 16)
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- item.DedupeKey
		return nil
	})
	var keys []string
	for i := range copies {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-sweep-%02d", i))
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		keys = append(keys, roleForwardDedupePrefix+item.DedupeKey)
	}
	unheldItem := listenerTestEnvelope(contracts.RoleTopicPrefix+unheld, "kept-sweep-unheld-00")
	if _, err := keepRoleMessage(cfg, unheld, unheldItem, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy of the role no session claims; the listener log says why:\n%s", harness.logs.String())
	}
	ctx := testwait.Context(t)
	first, err := harness.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	cursor := []byte(fmt.Sprintf(`{"kept":%d,"claiming":0}`, first.Sequence))
	if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatalf("write the cursor role %s's ended handover left: %v", role, err)
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	sweepOnce(ctx, cfg)

	left := map[string]bool{keys[1]: true, keys[2]: true}
	for len(left) > 0 {
		key := testwait.Receive(t, fmt.Sprintf("the sweep's forwards of the %d copies left behind role %s's cursor", len(left), role), forwards)
		if key == keys[0] {
			t.Fatalf("the sweep's handover forwarded %s, the copy the cursor was already finished with", key)
		}
		delete(left, key)
	}
	select {
	case key := <-forwards:
		t.Fatalf("the sweep forwarded %s as well, want only the two copies behind role %s's cursor:\n%s", key, role, harness.logs.String())
	default:
	}
	if wakes := sweptRoleWakes(t, harness.client, unheld); len(wakes) != 1 {
		t.Fatalf("the sweep raised %d wake reports for role %s, which no session claims and whose copy is young, want one: the sweep passed its lane over:\n%s",
			len(wakes), unheld, harness.logs.String())
	}
	if wakes := sweptRoleWakes(t, harness.client, role); len(wakes) != 0 {
		t.Fatalf("the sweep raised %d wake reports for role %s, whose holder is live, want none", len(wakes), role)
	}
}

func TestAHandoverOfAnEmptyKeptLaneResolvesNoHolder(t *testing.T) {
	t.Parallel()
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		empty  = "kept-empty-lane"
		full   = "kept-filled-lane"
		holder = "ses_kept_empty_lane"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	ctx := testwait.Context(t)
	claimRoleBeyondTheSessionCacheOn(t, harness, held.Now, holder, empty, full)
	keys := lane.keep(t, full, "kept-filled", 1)
	reads := countSessionBucketReads(t, nil, harness.sessions)

	if err := drainKeptRole(ctx, *lane.deps.delivery, empty, time.Now); err != nil {
		t.Fatalf("hand over role %s's empty kept lane: %v\n%s", empty, err, harness.logs.String())
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("the handover of role %s, whose kept lane holds nothing, read the session bucket %d times; want no resolution at all:\n%s",
			empty, got, harness.logs.String())
	}

	if err := drainKeptRole(ctx, *lane.deps.delivery, full, time.Now); err != nil {
		t.Fatalf("hand over role %s's kept lane: %v\n%s", full, err, harness.logs.String())
	}
	if got := reads.Load(); got == 0 {
		t.Fatalf("the handover of role %s, whose kept lane holds a copy, read the session bucket %d times; want the holder resolved:\n%s",
			full, got, harness.logs.String())
	}
	if handed := lane.keys(); !slices.Equal(handed, keys) {
		t.Fatalf("the handover forwarded %v, want %v:\n%s", handed, keys, harness.logs.String())
	}
}

func TestADispatchRoleRoutedEventToAnUnheldRoleReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-dispatch-route"
		holder = "ses_kept_dispatch_route"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })

	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-route-1")
	lane.deliver(t, item)
	waitForKeptRoleMessage(t, harness.client, role, item.EventID)

	lane.register(t, holder)
	lane.claim(t, holder, role)

	handed := lane.await(t, 1)
	if handed[0].holder != holder || handed[0].key != roleForwardDedupePrefix+item.DedupeKey {
		t.Fatalf("the Dispatch event reached %+v, want %s to %s", handed[0], roleForwardDedupePrefix+item.DedupeKey, holder)
	}
}

func TestAHandoverRetriesALaneHeadReadThatFailedOnlyForAClaimedRole(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		claimed        bool
		wantErr        bool
		wantRetried    bool
		wantErrorLines int
		wantLeftLines  int
	}{
		{name: "claimed", claimed: true, wantErr: true, wantRetried: true, wantErrorLines: 1},
		{name: "unclaimed", wantLeftLines: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "kept-head-read-" + test.name
			holder := "ses_kept_head_read_" + test.name
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
			}
			ctx := testwait.Context(t)
			cursorSeq, writeErr := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), []byte("{"), 0)
			if writeErr != nil {
				t.Fatalf("write the cursor no read can decode: %v", writeErr)
			}
			if test.claimed {
				claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			}

			clk := clocktest.New(time.Now())
			cfg := harness.config
			cfg.clock = clk
			window := 2 * roleKeepDrainRetryPause
			handoverCtx, cancelHandover := clk.WithTimeout(ctx, window)
			defer cancelHandover()
			ended := startDrain(handoverCtx, cfg, role, time.Now)

			end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
			err := end.err
			if end.paused {
				clk.Advance(window)
				err = testwait.Receive(t, "the handover to end with its window", ended)
			}

			if (err != nil) != test.wantErr {
				t.Fatalf("the handover of role %s reported %v, want an error reported: %v\n%s",
					role, err, test.wantErr, harness.logs.String())
			}
			if end.paused != test.wantRetried {
				t.Fatalf("the handover of role %s armed its first pause of %s, so it read the lane again: %v (its clock held %v); want %v",
					role, roleKeepDrainRetryPause, end.paused, end.armed, test.wantRetried)
			}
			reportKeptRoleDrain(harness.config, role, err)
			if said := len(errorLine.FindAllString(harness.logs.String(), -1)); said != test.wantErrorLines {
				t.Fatalf("the handover of role %s is reported at Error %d times, want %d:\n%s",
					role, said, test.wantErrorLines, harness.logs.String())
			}
			requireLeftLines(t, harness.logs.String(), role, test.wantLeftLines, map[string]any{
				"read":              "listener kept role message could not read the role's kept lane",
				"bound":             float64(roleKeepDrainWindow),
				"claim_read_failed": false,
			}, "read role "+role+"'s kept-lane cursor stored at")
			stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's drain cursor: %v", role, err)
			}
			if stored.Sequence != cursorSeq {
				t.Fatalf("role %s's drain cursor moved from %d to %d, so a walk ran on a lane no read of which answered:\n%s",
					role, cursorSeq, stored.Sequence, harness.logs.String())
			}
		})
	}
}

func claimRoleBeyondTheSessionCache(t *testing.T, harness listenerDeliveryHarness, holder string, roles ...string) {
	t.Helper()
	claimRoleBeyondTheSessionCacheOn(t, harness, time.Now, holder, roles...)
}

func claimRoleBeyondTheSessionCacheOn(t *testing.T, harness listenerDeliveryHarness, now func() time.Time, holder string, roles ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := harness.sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	harness.sessions.StopWatch()
	writer, err := session.OpenSessionRegistry(t.Context(), harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(now))
	if err != nil {
		t.Fatalf("open the registry that registers the holder: %v", err)
	}
	t.Cleanup(writer.StopWatch)
	if err := writer.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	for _, role := range roles {
		if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
	}
}

func TestAHandoverOfAClaimedRoleRetriesAHolderResolutionThatFailed(t *testing.T) {
	t.Parallel()
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-holder-read-failed"
		holder = "ses_kept_holder_read_failed"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	keys := lane.keep(t, role, "kept-holder-read", 1)
	claimRoleBeyondTheSessionCacheOn(t, harness, held.Now, holder, role)
	failed := failTheNextSessionRead(t, nil, harness.sessions)

	clk := clocktest.New(time.Now())
	cfg := *lane.deps.delivery
	cfg.clock = clk
	ended := startDrain(ctx, cfg, role, time.Now)
	end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)

	if !failed.Load() {
		t.Fatalf("the handover of role %s resolved its holder with no bucket read, so no resolution of it failed:\n%s",
			role, harness.logs.String())
	}
	if !end.paused {
		t.Fatalf("the handover of role %s ended (%v) with no pause armed on its clock, inside the first pause of %s a failed read earns: the read that failed was another reader's, not its own resolution of the holder:\n%s",
			role, end.err, roleKeepDrainRetryPause, harness.logs.String())
	}
	clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end after its pause", ended); err != nil {
		t.Fatalf("hand over role %s's kept lane: %v\n%s", role, err, harness.logs.String())
	}
	if handed := lane.keys(); !slices.Equal(handed, keys) {
		t.Fatalf("the handover forwarded %v, want %v: a resolution that did not answer is retried, not read as a role nobody holds:\n%s",
			handed, keys, harness.logs.String())
	}
}

type sessionBucketThatStalls struct {
	natsgo.KeyValue
	failed  atomic.Bool
	stalled chan<- struct{}
	done    <-chan struct{}
}

func (kv *sessionBucketThatStalls) Get(string) (natsgo.KeyValueEntry, error) {
	if kv.failed.CompareAndSwap(false, true) {
		return nil, errors.New("the session bucket's read did not answer")
	}
	select {
	case kv.stalled <- struct{}{}:
	default:
	}
	<-kv.done
	return nil, context.DeadlineExceeded
}

func (kv *sessionBucketThatStalls) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return kv.Get("")
}

func TestAHandoverReportsAHolderReadThatFailedAndNotOneItsShutdownCancelled(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		shutdown       bool
		stalled        bool
		wantErr        bool
		wantErrorLines int
	}{
		{name: "failed", wantErr: true, wantErrorLines: 1},
		{name: "cancelled", shutdown: true},
		{name: "stalled", stalled: true, wantErr: true, wantErrorLines: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "kept-shutdown-" + test.name
			holder := "ses_kept_shutdown_" + test.name
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
			}
			claimRoleBeyondTheSessionCache(t, harness, holder, role)

			clk := clocktest.New(time.Now())
			cfg := harness.config
			cfg.clock = clk
			window := 2 * roleKeepDrainRetryPause
			handoverCtx, cancelHandover := clk.WithTimeout(testwait.Context(t), window)
			defer cancelHandover()
			stalls := make(chan struct{}, 1)
			swapSessionBucket(t, nil, harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
				switch {
				case test.shutdown:
					return bucketThatFails{KeyValue: kv, before: cancelHandover, err: context.Canceled}
				case test.stalled:
					return &sessionBucketThatStalls{KeyValue: kv, stalled: stalls, done: handoverCtx.Done()}
				}
				return bucketThatFails{KeyValue: kv, err: errors.New("the session bucket's read did not answer")}
			})

			ended := startDrain(handoverCtx, cfg, role, time.Now)
			switch {
			case test.stalled:
				passHandoverPause(t, clk, roleKeepDrainRetryPause)
				testwait.Receive(t, "the handover's second read of its holder's session, which stalls", stalls)
				clk.Advance(window - roleKeepDrainRetryPause)
			case !test.shutdown:
				awaitHandoverPause(t, clk, roleKeepDrainRetryPause)
				clk.Advance(window)
			}
			err := testwait.Receive(t, "the handover to end", ended)

			if (err != nil) != test.wantErr {
				t.Fatalf("the handover of role %s reported %v, want an error reported: %v\n%s",
					role, err, test.wantErr, harness.logs.String())
			}
			reportKeptRoleDrain(harness.config, role, err)
			if said := len(errorLine.FindAllString(harness.logs.String(), -1)); said != test.wantErrorLines {
				t.Fatalf("the handover of role %s is reported at Error %d times, want %d:\n%s",
					role, said, test.wantErrorLines, harness.logs.String())
			}
		})
	}
}

func TestAKeptLaneGuardStopsWaitingWhenTheHandoversContextEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		guards := newRoleKeepGuards()
		const role = "kept-guard-cancel"

		held, taken := guards.hold(context.Background(), role)
		if !taken {
			t.Fatalf("the first hold of role %s's guard did not take it", role)
		}
		defer held()

		ctx, cancel := context.WithCancel(context.Background())
		waited := make(chan bool, 1)
		go func() {
			release, ok := guards.hold(ctx, role)
			if ok {
				release()
			}
			waited <- ok
		}()

		synctest.Wait()
		select {
		case ok := <-waited:
			t.Fatalf("the second hold answered %v while the first still held the guard, so it never waited", ok)
		default:
		}

		cancel()
		if ok := testwait.Receive(t, "the hold of role "+role+"'s guard to return once its context ended", waited); ok {
			t.Fatalf("the cancelled hold of role %s reported that it took the guard, which the first hold still holds", role)
		}

		if _, free := guards.tryHold(role); free {
			t.Fatalf("role %s's guard is free while its first hold still holds it", role)
		}
	})
}
