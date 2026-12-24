package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// testMarkFamilies are the two private mark families spelled out here, not read from bus, so a
// classification that lost one still leaves these tests a filter or row to find it in.
var testMarkFamilies = []string{native.MarkOwnerPrefix + ">", native.OwnerWakePrefix + ">"}

func namesAMarkFamily(subject string) bool {
	return slices.ContainsFunc(testMarkFamilies, func(family string) bool { return bus.SubjectsOverlap(subject, family) })
}

// carryMarkFamilies has the rig's stream capture both families, as INFRA-7052's provisioning has
// ENVOY_NOTIFICATIONS do, so a consumer may filter on them and a message on one is stored.
func carryMarkFamilies(t *testing.T, client *bus.Client) {
	t.Helper()
	js := client.JS()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	info.Config.Subjects = append(info.Config.Subjects, testMarkFamilies...)
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatalf("have the stream capture the mark families: %v", err)
	}
}

type markFamilyRig struct {
	*sessionConsumerRig
	cleanup *markFamilyCleanup
	clock   *clocktest.Fake
	met     *metrics.Registry
	passes  int
}

func newMarkFamilyRig(t *testing.T) *markFamilyRig {
	t.Helper()
	return markFamilyRigOver(t, newSessionConsumerRig(t))
}

func markFamilyRigOver(t *testing.T, rig *sessionConsumerRig) *markFamilyRig {
	t.Helper()
	carryMarkFamilies(t, rig.harness.client)
	met := metrics.New()
	rig.deps.checkCounters = newProductionCheckCounters(met)
	rig.deps.consumers.checkCounters = rig.deps.checkCounters
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	fake := clocktest.New(time.Unix(0, 0))
	cleanup := &markFamilyCleanup{d: rig.deps, owed: &owedRefilters{}, clock: fake, logger: rig.harness.config.logger}
	met.NewGaugeFunc(markFamiliesPrivateMetric, "test", cleanup.private)
	return &markFamilyRig{sessionConsumerRig: rig, cleanup: cleanup, clock: fake, met: met}
}

func (r *markFamilyRig) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := r.cleanup.start(ctx)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the mark-family cleanup to stop", done)
	})
}

// awaitPassEnd waits for the cleanup to arm the timer of its next pass, which it does once a pass
// has ended.
func (r *markFamilyRig) awaitPassEnd(t *testing.T) {
	t.Helper()
	r.passes++
	r.clock.AwaitArmedAt(t, fmt.Sprintf("the mark-family cleanup's timer after its pass %d", r.passes), r.passAt(r.passes))
}

func (r *markFamilyRig) nextPass(t *testing.T) {
	t.Helper()
	r.clock.Set(r.passAt(r.passes))
	r.awaitPassEnd(t)
}

func (r *markFamilyRig) passAt(n int) time.Time {
	return time.Unix(0, 0).Add(time.Duration(n) * markFamilyCleanupEvery)
}

func (r *markFamilyRig) gauge(t *testing.T) float64 {
	t.Helper()
	return seriesValue(t, r.met, markFamiliesPrivateMetric)
}

func (r *markFamilyRig) requireGauge(t *testing.T, want float64, when string) {
	t.Helper()
	if got := r.gauge(t); got != want {
		t.Fatalf("%s reads %v %s, want %v", markFamiliesPrivateMetric, got, when, want)
	}
}

// widenToMarkFamilies writes the filter an older listener's registration writes for sessionID: the
// filter it has, and both mark families.
func (rig *sessionConsumerRig) widenToMarkFamilies(t *testing.T, sessionID string) {
	t.Helper()
	wide := append(rig.filters(t, sessionID), testMarkFamilies...)
	if err := rig.consumers.UpdateFilter(testwait.Context(t), sessionID, wide); err != nil {
		t.Fatalf("write an older listener's filter naming both mark families on %s's consumer: %v", sessionID, err)
	}
	if filters := rig.filters(t, sessionID); !slices.ContainsFunc(filters, namesAMarkFamily) {
		t.Fatalf("UNKNOWN: %s's consumer filters on %v after the older listener's write, want both mark families among them", sessionID, filters)
	}
}

func (rig *sessionConsumerRig) requireFilterPrivate(t *testing.T, sessionID string) {
	t.Helper()
	if filters := rig.filters(t, sessionID); slices.ContainsFunc(filters, namesAMarkFamily) {
		t.Fatalf("%s's consumer filters on %v, want no subject of a mark family", sessionID, filters)
	}
}

// writeRawInterest stores row under its session's key as an older listener writes it, past every
// rule of this build's registry.
func writeRawInterest(t *testing.T, client *bus.Client, row store.Interest) uint64 {
	t.Helper()
	kv, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", row.SessionID, err)
	}
	revision, err := kv.Put(row.SessionID, value)
	if err != nil {
		t.Fatalf("store %s's row %s: %v", row.SessionID, value, err)
	}
	return revision
}

func awaitCachedRow(t *testing.T, registry *store.Registry, row store.Interest) {
	t.Helper()
	waitFor(t, "the listener's interest copy to hold "+row.SessionID+"'s written row", func() bool {
		cached, ok := registry.Cached(row.SessionID)
		return ok && slices.Equal(cached.Topics, row.Topics) && cached.Stopped == row.Stopped
	})
}

func putRawInterest(t *testing.T, rig *sessionConsumerRig, row store.Interest) uint64 {
	t.Helper()
	revision := writeRawInterest(t, rig.harness.client, row)
	awaitCachedRow(t, rig.harness.registry, row)
	return revision
}

func storedRow(t *testing.T, registry *store.Registry, sessionID string) (store.Interest, uint64) {
	t.Helper()
	row, revision, err := registry.RefreshAt(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row from the bucket: %v", sessionID, err)
	}
	return row, revision
}

func requireRowTopics(t *testing.T, registry *store.Registry, sessionID string, want ...string) store.Interest {
	t.Helper()
	row, _ := storedRow(t, registry, sessionID)
	got := slices.Sorted(slices.Values(row.Topics))
	if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("%s's interest row holds %v, want %v", sessionID, got, want)
	}
	return row
}

func TestTheListenerDropsStoredMarkFamilyInterestsAtStart(t *testing.T) {
	t.Parallel()
	rig := newMarkFamilyRig(t)
	const public = "notifications.team.mark-family-start"
	forms := map[string]string{
		"ownerwake": native.OwnerWakePrefix + ">",
		"mark":      native.MarkOwnerPrefix + ">",
		"literal":   native.MarkOwnerPrefix + "owner-a.ses_marked_literal",
	}
	now := time.Now().UnixMilli()
	var local, other []string
	for _, form := range slices.Sorted(maps.Keys(forms)) {
		mine := "ses_family_local_" + form
		rig.subscribe(t, consumerRegistration(mine, "epoch-1", public))
		rig.widenToMarkFamilies(t, mine)
		putRawInterest(t, rig.sessionConsumerRig, store.Interest{SessionID: mine, MachineID: rig.harness.config.machineID, Topics: []string{public, forms[form]}, UpdatedAt: now})
		local = append(local, mine)
		elsewhere := "ses_family_other_" + form
		putRawInterest(t, rig.sessionConsumerRig, store.Interest{SessionID: elsewhere, MachineID: "other-machine", Topics: []string{public, forms[form]}, UpdatedAt: now})
		other = append(other, elsewhere)
	}
	const stopped, clean = "ses_family_stopped", "ses_family_clean"
	stoppedAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	putRawInterest(t, rig.sessionConsumerRig, store.Interest{SessionID: stopped, Topics: []string{public, forms["ownerwake"]}, UpdatedAt: stoppedAt, Stopped: true})
	rig.subscribe(t, consumerRegistration(clean, "epoch-1", public))
	_, cleanRevision := storedRow(t, rig.harness.registry, clean)

	rig.requireGauge(t, 0, "before the first pass, over rows that follow the mark families")
	held, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	var first sync.Once
	rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
		first.Do(func() {
			close(held)
			<-release
		})
		return nil
	})
	rig.start(t)
	testwait.Receive(t, "the first pass's first consumer repair", held)
	rig.requireGauge(t, 0, "while the first pass still repairs a consumer")
	releaseOnce()
	rig.awaitPassEnd(t)

	for _, sessionID := range slices.Concat(local, other) {
		requireRowTopics(t, rig.harness.registry, sessionID, public)
	}
	for _, sessionID := range local {
		rig.requireFilterPrivate(t, sessionID)
	}
	row := requireRowTopics(t, rig.harness.registry, stopped, public)
	if !row.Stopped || row.UpdatedAt != stoppedAt {
		t.Errorf("the stopped row reads stopped %t, updated at %d after the pass, want it stopped still at %d", row.Stopped, row.UpdatedAt, stoppedAt)
	}
	if _, revision := storedRow(t, rig.harness.registry, clean); revision != cleanRevision {
		t.Errorf("the clean row moved from revision %d to %d, want it untouched", cleanRevision, revision)
	}
	rig.requireGauge(t, 1, "once the first pass has cleaned every row and repaired every consumer")
	if writes := seriesValue(t, rig.met, `envoy_listener_record_writes_total{term="mark_family_prune"}`); writes < float64(len(local)+len(other)+1) {
		t.Errorf("the pass counted %v interest writes under the mark_family_prune term, want at least one for each of the %d rows it cleaned", writes, len(local)+len(other)+1)
	}
}

func TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent(t *testing.T) {
	t.Parallel()
	relay := newRelayRig(t)
	rig := markFamilyRigOver(t, relay.sessionConsumerRig)
	const public = "notifications.team.mark-family-later"
	const recorded, unrecorded = "ses_old_registration_recorded", "ses_old_registration_unrecorded"
	for _, sessionID := range []string{recorded, unrecorded} {
		standIn := startSessionStandIn(t, relay.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", public))
		relay.noneThroughMarker(t, standIn, sessionID)
	}
	rig.start(t)
	rig.awaitPassEnd(t)
	rig.requireGauge(t, 1, "after a pass over clean rows")

	for _, sessionID := range []string{recorded, unrecorded} {
		rig.widenToMarkFamilies(t, sessionID)
		putRawInterest(t, rig.sessionConsumerRig, store.Interest{SessionID: sessionID, MachineID: rig.harness.config.machineID, Topics: append([]string{public}, testMarkFamilies...), UpdatedAt: time.Now().UnixMilli()})
	}
	if err := rig.harness.sessions.Put(recorded, rig.entry(t, recorded)); err != nil {
		t.Fatalf("write the older listener's same-epoch entry of %s: %v", recorded, err)
	}
	rig.requireGauge(t, 0, "once the listener's copy holds the older listener's rows, before the next pass")

	rig.nextPass(t)
	for _, sessionID := range []string{recorded, unrecorded} {
		requireRowTopics(t, rig.harness.registry, sessionID, public)
		rig.requireFilterPrivate(t, sessionID)
	}
	rig.requireGauge(t, 1, "once the next pass has cleaned both rows and repaired both consumers")
}

func TestAnOwedRefilterOutlivesItsCleanRow(t *testing.T) {
	t.Parallel()
	rig := newMarkFamilyRig(t)
	const sessionID, public = "ses_owed_refilter", "notifications.team.owed-refilter"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", public))
	rig.widenToMarkFamilies(t, sessionID)
	putRawInterest(t, rig.sessionConsumerRig, store.Interest{SessionID: sessionID, MachineID: rig.harness.config.machineID, Topics: append([]string{public}, testMarkFamilies...), UpdatedAt: time.Now().UnixMilli()})

	delivery := rig.deps.consumers.consumers
	var updates atomic.Int32
	var readFails atomic.Bool
	delivery.SetUpdateFault(func(string) error {
		switch updates.Add(1) {
		case 1:
			return &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeBadRequest, Description: "the server refused the filter update"}
		case 2:
			return fmt.Errorf("%w: the filter update's answer was lost", bus.ErrConsumerWriteUnconfirmed)
		case 3:
			readFails.Store(true)
		}
		return nil
	})
	delivery.SetInfoFault(func(string) error {
		if readFails.CompareAndSwap(true, false) {
			return errors.New("the read of the consumer failed")
		}
		return nil
	})

	rig.start(t)
	for pass, refilter := range []string{"refused by the server", "left unconfirmed", "followed by a failed consumer read"} {
		if pass == 0 {
			rig.awaitPassEnd(t)
		} else {
			rig.nextPass(t)
		}
		if got := updates.Load(); got != int32(pass+1) {
			t.Fatalf("pass %d sent %d filter updates in all, want %d: one for each pass", pass+1, got, pass+1)
		}
		requireRowTopics(t, rig.harness.registry, sessionID, public)
		rig.requireGauge(t, 0, "after a refilter "+refilter+", over a clean row")
	}
	rig.nextPass(t)
	rig.requireFilterPrivate(t, sessionID)
	rig.requireGauge(t, 1, "once a later pass, with no heartbeat or registration, confirmed the filter")

	rig.cleanup.owed.owe(sessionID)
	rig.requireGauge(t, 0, "while a refilter is owed")
	var raced atomic.Bool
	delivery.SetInfoFault(func(string) error {
		if raced.CompareAndSwap(false, true) {
			rig.cleanup.owed.owe(sessionID)
		}
		return nil
	})
	rig.nextPass(t)
	if !raced.Load() {
		t.Fatal("UNKNOWN: the pass read no consumer, so nothing owed the refilter during its repair")
	}
	rig.requireGauge(t, 0, "after a pass whose repair a new obligation raced")
	rig.nextPass(t)
	rig.requireGauge(t, 1, "once the next pass repaid the obligation that raced the last repair")
}

func TestADispatchGrantListenerOnlyObserves(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	connect := func(url string) *bus.Client {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	listenerClient, dispatchClient := connect(listenerURL), connect(dispatchURL)
	granted := markFamilyRigOver(t, newSessionConsumerRigOn(t, listenerClient, listenerURL))
	const sessionID, public = "ses_family_dispatch_grant", "notifications.team.dispatch-grant"
	granted.subscribe(t, consumerRegistration(sessionID, "epoch-1", public))
	granted.widenToMarkFamilies(t, sessionID)
	dirty := store.Interest{SessionID: sessionID, MachineID: granted.harness.config.machineID, Topics: append([]string{public}, testMarkFamilies...), UpdatedAt: time.Now().UnixMilli()}
	dirtyRevision := putRawInterest(t, granted.sessionConsumerRig, dirty)

	registry, err := store.Open(t.Context(), dispatchClient.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interests of the listener beside Dispatch: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), dispatchClient.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the sessions of the listener beside Dispatch: %v", err)
	}
	waitForSessions(t, sessions)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs)
	delivery, err := connectSessionDelivery([]string{dispatchURL}, 0, dispatchClient, logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("open the session delivery of the listener beside Dispatch: %v", err)
	}
	t.Cleanup(delivery.close)
	met := metrics.New()
	deps := &listenerDeps{client: dispatchClient, registry: registry, sessions: sessions, consumers: delivery,
		known: openKnownSessionsOn(t, dispatchClient.Conn, time.Now), checkCounters: newProductionCheckCounters(met)}
	delivery.checkCounters = deps.checkCounters
	observerClock := clocktest.New(time.Unix(0, 0))
	observer := &markFamilyRig{cleanup: &markFamilyCleanup{d: deps, owed: &owedRefilters{}, clock: observerClock, logger: logger}, clock: observerClock, met: met}
	met.NewGaugeFunc(markFamiliesPrivateMetric, "test", observer.cleanup.private)
	awaitCachedRow(t, registry, dirty)

	observer.start(t)
	observer.awaitPassEnd(t)
	observer.nextPass(t)
	if _, revision := storedRow(t, granted.harness.registry, sessionID); revision != dirtyRevision {
		t.Fatalf("the row of %s moved from revision %d to %d under the listener beside Dispatch, want it untouched", sessionID, dirtyRevision, revision)
	}
	if filters := granted.filters(t, sessionID); !slices.ContainsFunc(filters, namesAMarkFamily) {
		t.Fatalf("%s's consumer filters on %v after the passes of the listener beside Dispatch, want the older listener's filter untouched", sessionID, filters)
	}
	if refused := refusedProbes(server); refused == 0 {
		t.Fatalf("the server refused no consumer list of the listener beside Dispatch, so no pass asked it for the grant:\n%s", server.Log())
	}
	for line := range strings.SplitSeq(server.Log(), "\n") {
		if strings.Contains(line, "Publish Violation") && strings.Contains(line, "$JS.API.CONSUMER.") && !strings.Contains(line, "$JS.API.CONSUMER.LIST.") {
			t.Errorf("the listener beside Dispatch made a consumer call other than its grant probe: %s", line)
		}
	}
	observer.requireGauge(t, 0, "on the listener beside Dispatch, over the dirty row")

	granted.start(t)
	granted.awaitPassEnd(t)
	requireRowTopics(t, granted.harness.registry, sessionID, public)
	testwait.Eventually(t, "the listener beside Dispatch to read the row the granted listener cleaned and report 1", func() bool {
		return observer.gauge(t) == 1
	})
}

func TestTheMarkFamiliesSeriesWaitsForTheSweep(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	interests := testnats.Connect(t, proxy.URL())
	harness := newListenerDeliveryHarnessOver(t, client, interests, nil, nil)
	rig := markFamilyRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil))
	const sessionID, public = "ses_family_sweep_wait", "notifications.team.sweep-wait"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", public))
	rig.widenToMarkFamilies(t, sessionID)
	dirty := store.Interest{SessionID: sessionID, MachineID: rig.harness.config.machineID, Topics: append([]string{public}, testMarkFamilies...), UpdatedAt: time.Now().UnixMilli()}
	putRawInterest(t, rig.sessionConsumerRig, dirty)

	// Each compare-and-set of the removal is held at the proxy while the row is written again
	// under it, so the server refuses it for its stale revision and stores nothing.
	casSubject := testnats.KVSubject(bus.InterestBucket, sessionID)
	hold := proxy.Withhold(casSubject, "")
	rig.start(t)
	for attempt := 1; attempt <= 3; attempt++ {
		testwait.Receive(t, fmt.Sprintf("compare-and-set %d of the pass's removal of %s's topics", attempt, sessionID), hold.Held())
		writeRawInterest(t, client, dirty)
		held := hold
		if attempt < 3 {
			hold = proxy.Withhold(casSubject, "")
		}
		held.Release()
	}
	rig.awaitPassEnd(t)
	if row, _ := storedRow(t, rig.harness.registry, sessionID); !slices.ContainsFunc(row.Topics, namesAMarkFamily) {
		t.Fatalf("UNKNOWN: %s's row holds %v after a pass whose compare-and-sets were all refused, want the mark families still", sessionID, row.Topics)
	}
	rig.requireGauge(t, 0, "after a pass whose removal was refused")
	awaitCachedRow(t, rig.harness.registry, dirty)
	rig.requireGauge(t, 0, "after the refusals ended, before the next pass")
	rig.nextPass(t)
	requireRowTopics(t, rig.harness.registry, sessionID, public)
	rig.requireGauge(t, 1, "once the next pass removed the topics")

	watchClock := &listenerClock{now: time.Now()}
	replaceWatcher(t, rig.harness.registry, "watcher", "interest registry", unwrappedKV, kvwatch.WithNow(watchClock.Now))
	testwait.Eventually(t, "the interest copy's read after its watcher was replaced", func() bool { return rig.harness.registry.Servable() == nil })
	rig.requireGauge(t, 1, "over a complete healthy clean view")
	rig.harness.registry.Disconnected()
	watchClock.Advance(staleBound + time.Second)
	rig.requireGauge(t, 0, "once the interest watch has lost confidence, before the next pass")

	rig.widenToMarkFamilies(t, sessionID)
	writeRawInterest(t, client, dirty)
	if err := rig.harness.registry.Rewatch(t.Context(), interests); err != nil {
		t.Fatalf("read the interest bucket again: %v", err)
	}
	awaitCachedRow(t, rig.harness.registry, dirty)
	testwait.Eventually(t, "the interest copy to serve again", func() bool { return rig.harness.registry.Servable() == nil })
	rig.requireGauge(t, 0, "over a healthy complete view that holds a row reaching a mark family")
	rig.nextPass(t)
	requireRowTopics(t, rig.harness.registry, sessionID, public)
	rig.requireFilterPrivate(t, sessionID)
	rig.requireGauge(t, 1, "once the pass over the restored view cleaned the row and repaired the consumer")
}
