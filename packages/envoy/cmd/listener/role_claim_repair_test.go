// The role claim copy's repair as the listener reports it and as its session routes show it:
// /healthz and /metrics name when the copy was last shown complete - by the role claim watcher's
// last whole read of the role bucket, or by a check of the copy that found it equal to the bucket -
// and what the last whole read put back and took out; /healthz answers 200 "degraded" once that
// showing is past its bound; and a claim the copy lost is back in GET /v1/sessions and GET
// /v1/registry/<session id> once the copy's check has found the loss and the whole read it asked
// for has run. Every test drives the real handlers over the grant guard's rig (newGrantGuardRig):
// a registry on a clock the test moves, whose role claim watcher keeps its long waits for the test
// and whose check of the copy runs only when a test asks for it, so the copy is shown complete only
// where a test asked.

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
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roleClaimRepairGauges are the three gauges of the role claim copy's repair (registerListGauges).
var roleClaimRepairGauges = []string{
	"envoy_role_claim_repair_completed_timestamp_seconds",
	"envoy_role_claim_repair_put_back",
	"envoy_role_claim_repair_took_out",
}

// newHealthzRepairRig is newGrantGuardRig, with options on its registry, and with what /healthz
// reads beyond the stores: the listener's durable consumer bound to the rig's client, whose lag the
// answer reports, and the caches it pings.
func newHealthzRepairRig(t *testing.T, consumer string, options ...store.OpenOption) *grantGuardRig {
	t.Helper()
	return newHealthzRepairRigOn(t, setupPublishTestClient(t), consumer, options...)
}

// newHealthzRepairRigOn is newHealthzRepairRig over client (newGrantGuardRigOn).
func newHealthzRepairRigOn(t *testing.T, client *bus.Client, consumer string, options ...store.OpenOption) *grantGuardRig {
	t.Helper()
	rig := newGrantGuardRigOn(t, client, options...)
	bindBoundDurable(t, rig.client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	// The durable is the listener's own and outlives its subscription, on a server the package's
	// tests share, so the test deletes it rather than leave it holding the stream's messages.
	t.Cleanup(func() { _ = rig.client.JS().DeleteConsumer(bus.Stream, consumer) })
	rig.deps.caches = listenerCaches(rig.deps.registry, rig.deps.sessions, nil, nil)
	rig.deps.consumer = consumer
	return rig
}

// listenerReports is /healthz and /metrics over one listener's deps as main mounts them: the
// handler and the list gauges (registerListGauges) each read the deps through a published pointer.
type listenerReports struct {
	healthz http.Handler
	metrics http.Handler
}

// reportsOver is listenerReports over d.
func reportsOver(d *listenerDeps) listenerReports {
	var served atomic.Pointer[listenerDeps]
	served.Store(d)
	met := metrics.New()
	registerListGauges(met, &served)
	return listenerReports{healthz: healthzHandler(&served, nil, nil, nil), metrics: met.Handler()}
}

// healthzAnswer is one /healthz answer: its status code and its body's fields.
type healthzAnswer struct {
	code int
	body map[string]any
}

// health is one /healthz answer, logged with when it was asked.
func (r listenerReports) health(t *testing.T, when string) healthzAnswer {
	t.Helper()
	answer, raw := r.ask(t)
	t.Logf("%s: /healthz answered %d %s", when, answer.code, raw)
	return answer
}

// ask is one /healthz answer and its body as it was written, unlogged, for a row that reads the
// answer each fake second and logs only what those answers showed (freshness).
func (r listenerReports) ask(t *testing.T) (healthzAnswer, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.healthz.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the /healthz answer %s: %v", recorder.Body.String(), err)
	}
	return healthzAnswer{code: recorder.Code, body: body}, strings.TrimSpace(recorder.Body.String())
}

// requireHealthy fails the test unless answer is 200 "healthy" with no error.
func requireHealthy(t *testing.T, answer healthzAnswer, why string) {
	t.Helper()
	if _, failed := answer.body["error"]; answer.code != http.StatusOK || answer.body["status"] != "healthy" || failed {
		t.Fatalf("/healthz = %d %v, want 200 healthy with no error: %s", answer.code, answer.body, why)
	}
}

// requireRepairLate fails the test unless answer is 200 "degraded" naming the repair's error,
// repairErr, every other field of the healthy body kept and never 503: a late repair is never
// unhealthy.
func requireRepairLate(t *testing.T, answer healthzAnswer, repairErr error) {
	t.Helper()
	if repairErr == nil {
		t.Fatal("the repair error is nil, want the copy's last showing past its bound")
	}
	if answer.code != http.StatusOK || answer.body["status"] != "degraded" {
		t.Fatalf("/healthz past the repair bound = %d %v, want 200 degraded: a late repair is never unhealthy", answer.code, answer.body)
	}
	if reported, want := answer.body["error"], dependencyUnavailable("role claim repair", repairErr); reported != want ||
		!strings.HasPrefix(want, "role claim repair unavailable: ") {
		t.Fatalf("/healthz past the repair bound reports the error %q, want %q, naming the repair", reported, want)
	}
	for _, field := range []string{"session_cache_ready", "session_cache_size", "session_watch_error", "session_max_age", "ci_cache", "num_pending", "num_ack_pending"} {
		if _, ok := answer.body[field]; !ok {
			t.Errorf("the degraded answer %v has no %s; a reader of that field loses it while the repair is late", answer.body, field)
		}
	}
}

// repairField is the role_claim_repair field a /healthz answer must carry, as a JSON decoder reads
// it. A zero completedAt is a listener that has completed no whole read, whose time and age are
// null.
func repairField(completedAt time.Time, age time.Duration, putBack, tookOut int) map[string]any {
	field := map[string]any{
		"completed_at":  nil,
		"age_seconds":   nil,
		"bound_seconds": float64(120),
		"put_back":      float64(putBack),
		"took_out":      float64(tookOut),
	}
	if !completedAt.IsZero() {
		field["completed_at"] = completedAt.UTC().Format(time.RFC3339Nano)
		field["age_seconds"] = age.Seconds()
	}
	return field
}

// requireRepairField fails the test unless answer's role_claim_repair field is exactly want, and
// its completion time, where it has one, is RFC 3339 in UTC.
func requireRepairField(t *testing.T, answer healthzAnswer, want map[string]any) {
	t.Helper()
	got, ok := answer.body["role_claim_repair"].(map[string]any)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("/healthz's role_claim_repair = %#v, want %#v", answer.body["role_claim_repair"], want)
	}
	if at, ok := got["completed_at"].(string); ok {
		if _, err := time.Parse(time.RFC3339, at); err != nil || !strings.HasSuffix(at, "Z") {
			t.Fatalf("/healthz's role_claim_repair.completed_at %q is not RFC 3339 in UTC (%v)", at, err)
		}
	}
}

// answerAge is the age answer's role_claim_repair field reports, how long before the answer the
// copy was last shown complete.
func answerAge(t *testing.T, answer healthzAnswer) time.Duration {
	t.Helper()
	field, _ := answer.body["role_claim_repair"].(map[string]any)
	age, ok := field["age_seconds"].(float64)
	if !ok {
		t.Fatalf("/healthz's role_claim_repair %v reports no age", answer.body["role_claim_repair"])
	}
	return time.Duration(age * float64(time.Second)).Round(time.Millisecond)
}

// requireRepairSamples fails the test unless /metrics has each repair gauge's sample: completedAt
// as a Unix time, and the two counts. A zero completedAt is a copy nothing has shown complete, a
// whole read that completed uncertified included, whose timestamp gauge has no sample while its
// counts have theirs.
func (r listenerReports) requireRepairSamples(t *testing.T, completedAt time.Time, putBack, tookOut int) {
	t.Helper()
	want := []int64{completedAt.Unix(), int64(putBack), int64(tookOut)}
	for i, gauge := range roleClaimRepairGauges {
		got, ok := gaugeSample(t, r.metrics, gauge)
		if i == 0 && completedAt.IsZero() {
			if ok {
				t.Fatalf("/metrics %s = %d, want no sample while nothing has shown the copy complete", gauge, got)
			}
			t.Logf("/metrics has no %s sample", gauge)
			continue
		}
		if !ok || got != want[i] {
			t.Fatalf("/metrics %s = %d (sample present: %v), want %d", gauge, got, ok, want[i])
		}
		t.Logf("/metrics %s %d", gauge, got)
	}
}

// requireNoRepairSamples fails the test when /metrics has a sample of any repair gauge.
func (r listenerReports) requireNoRepairSamples(t *testing.T) {
	t.Helper()
	for _, gauge := range roleClaimRepairGauges {
		if got, ok := gaugeSample(t, r.metrics, gauge); ok {
			t.Fatalf("/metrics has %s %d before any whole read of the role claims completed, want no sample", gauge, got)
		}
	}
}

// loseRoleFromCopy settles the rig's copy (settle) and then takes role out of it while the bucket
// goes on holding its claim, as a delivery the copy missed leaves it, and leaves the copy's fence
// where it was (kvwatch.Copy.Remove), so the next whole read of the bucket puts the claim back. It
// returns the report of the read that settled the copy, the last whole read before the loss.
// Without the settle the loss could come before the watcher has delivered the claim's own record:
// the claim route's write puts the claim in the copy at once, the watcher delivers the record at
// that same revision a moment later, and the fence lets it in, so that delivery and not the read
// would put the claim back (TestALostRoleClaimIsNotPutBackByARecordTheWatcherStillHeld).
// dropRoleFromCopy's drift is not that one: it fences the role at a revision past any the bucket
// reaches, so no read repairs it, which the acts' tests need and these must not have.
func (r *grantGuardRig) loseRoleFromCopy(t *testing.T, role string) store.RoleClaimRepairReport {
	t.Helper()
	settled := r.settle(t)
	guard, roleCopy, _ := roleClaimCopy(t, r.deps.registry)
	guard.Lock()
	defer guard.Unlock()
	roleCopy.Remove(role)
	return settled
}

// writeRoleRecord stores role's claim naming holder straight into the role bucket, as another
// listener's write lands there, with no write of this registry's own: the copy learns of it only
// through its watcher's delivery or a whole read. It returns the record's revision.
func (r *grantGuardRig) writeRoleRecord(t *testing.T, role, holder string) uint64 {
	t.Helper()
	roles, err := r.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	revision, err := roles.Put(role, storedClaim(t, holder))
	if err != nil {
		t.Fatalf("store %s's claim naming %s: %v", role, holder, err)
	}
	return revision
}

// errRoleRequestRefused is what a request of the role claim watcher's handle a test refuses
// answers (roleHandleHolds).
var errRoleRequestRefused = errors.New("the test refused the role handle's request")

// requestHold is one request a test holds: reached closes once the request waits there, and let
// lets it go on, or fail lets it end refused (errRoleRequestRefused) at the moment the test
// chooses, as a request that took almost its whole bound and then failed. What the request's wait
// returned is kept (waited). The test's cleanup lets it go too, so a row that fails while holding
// it leaves nothing blocked for the rig's stop.
type requestHold struct {
	reached  chan struct{}
	released chan struct{}
	once     sync.Once
	// failed is set by fail before the hold is let go; returned closes once the request's wait
	// has returned, err what it returned.
	failed   atomic.Bool
	returned chan struct{}
	err      error
}

func newRequestHold(t *testing.T) *requestHold {
	hold := &requestHold{reached: make(chan struct{}), released: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(hold.let)
	return hold
}

func (h *requestHold) let() { h.once.Do(func() { close(h.released) }) }

// fail lets the held request go on refused: its wait answers errRoleRequestRefused.
func (h *requestHold) fail() {
	h.failed.Store(true)
	h.let()
}

// waited is what the held request's wait returned, once it has returned: nil for a request let go,
// errRoleRequestRefused for one that failed.
func (h *requestHold) waited(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, "the held request's wait to return", h.returned)
	return h.err
}

// wait closes reached and returns once the hold is let go - errRoleRequestRefused when it was let
// go by fail - or with ctx's error once ctx ends.
func (h *requestHold) wait(ctx context.Context) error {
	close(h.reached)
	select {
	case <-h.released:
		if h.failed.Load() {
			h.err = errRoleRequestRefused
		}
	case <-ctx.Done():
		h.err = ctx.Err()
	}
	close(h.returned)
	return h.err
}

// keptProbe is the probe wait a freshness rig kept (probeArms.keepNext): the delay the watcher
// armed it with and the probe it runs, which the row starts itself once it has moved the registry
// clock by that delay. A wait the watcher stopped never runs its probe.
type keptProbe struct {
	delay   time.Duration
	probe   func()
	stopped atomic.Bool
}

// Stop is kvwatch.Timer's: it reports whether the wait was still armed.
func (p *keptProbe) Stop() bool { return !p.stopped.Swap(true) }

// start runs the kept wait's probe, as its timer would once its delay passed, unless the watcher
// stopped the wait.
func (p *keptProbe) start() {
	if !p.stopped.Swap(true) {
		p.probe()
	}
}

// probeArms is the AfterFunc a freshness rig's role claim watcher arms its waits through
// (kvwatch.WithAfterFunc, after the rig's own): every wait is handed to waits, the rig's
// kvwatchtest.Waits, as the rig's own AfterFunc hands it, except the next probe wait - a delay of
// kvwatch.StreamProbeInterval - once a row asks for it (keepNext). The watcher arms a probe's next
// wait only once that probe's read has returned (kvwatch's probe, after confirmStream), so a row
// that keeps it before letting a held probe go receives the spacing that probe armed, moves the
// registry clock by exactly that much, and starts the next probe itself: no probe is started by a
// wait on the real clock that the row's moves of the registry clock race.
type probeArms struct {
	waits *kvwatchtest.Waits
	mu    sync.Mutex
	keep  chan *keptProbe
}

// option is the registry option that has the role claim watcher arm its waits through a.
func (a *probeArms) option() store.OpenOption {
	return store.WithRoleClaimWatch(kvwatch.WithAfterFunc(a.after))
}

// keepNext keeps the next probe wait the watcher arms, and returns the channel it is handed on.
func (a *probeArms) keepNext() <-chan *keptProbe {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.keep = make(chan *keptProbe, 1)
	return a.keep
}

func (a *probeArms) after(d time.Duration, f func()) kvwatch.Timer {
	a.mu.Lock()
	keep := a.keep
	if d == kvwatch.StreamProbeInterval {
		a.keep = nil
	} else {
		keep = nil
	}
	a.mu.Unlock()
	if keep == nil {
		return a.waits.After(d, f)
	}
	kept := &keptProbe{delay: d, probe: f}
	keep <- kept
	return kept
}

// roleHandleHolds holds or refuses the requests the role claim watcher's handle makes once a test
// arms them (kvwatch.WithHandleWrapper): its stream reads (bus.KeyValue.ReadStreamState), which
// the watcher's setups, its probes, the copy's check and each /healthz ping of the watcher
// (kvwatch.Watcher.Check) make, and its watches' creates, which the watcher's reads and the
// check's scan make, and nothing else does. Each armed fault takes the next request of its kind,
// so a row arms a stream read's hold only while no /healthz read is due. While a row has it
// disqualify watches (disqualifyWatches), each watch's snapshot loses its eligibility for a
// certificate (bus.DisqualifySnapshot), so the watcher's whole reads and the check's scans
// complete uncertified. It records the budget each stream read carries too (budgetedBounds): the
// bound the bus armed for it on the clock of the client that owns the connection. probes is the
// AfterFunc the watcher arms its waits through (probeArms), so a row also keeps the next probe's
// wait and starts that probe itself.
type roleHandleHolds struct {
	mu sync.Mutex
	// read is the next stream read, held before it reaches the server; answer the next, held once
	// the server has answered it, so the answer is of the stream as it was before the hold.
	read   *requestHold
	answer *requestHold
	// watch is the next watch create, held before it is sent; refuseWatches creates are refused
	// next.
	watch         *requestHold
	refuseWatches int
	refuseReads   int
	refusedReads  int
	reads         int
	// disqualify takes the eligibility for a certificate from each watch created while it is set.
	disqualify bool
	// budgets counts the stream reads by the budget each carried, and unbudgeted those that
	// carried none, which only a read on a connection no budgetedBounds client owns does.
	budgets    map[time.Duration]int
	unbudgeted int
	probes     *probeArms
}

// option is the registry option that puts h on the role claim watcher's handles.
func (h *roleHandleHolds) option() store.OpenOption {
	return store.WithRoleClaimWatch(kvwatch.WithHandleWrapper(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), heldRoleWatches{KeyValue: kv.WatchHandle(), holds: h}, heldRoleStreams{JetStream: kv.Streams(), holds: h})
	}))
}

// holdRead holds the next stream read before it reaches the server.
func (h *roleHandleHolds) holdRead(t *testing.T) *requestHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.read = newRequestHold(t)
	return h.read
}

// holdAnswer holds the next stream read once the server has answered it.
func (h *roleHandleHolds) holdAnswer(t *testing.T) *requestHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = newRequestHold(t)
	return h.answer
}

// holdWatch holds the next watch create before it is sent.
func (h *roleHandleHolds) holdWatch(t *testing.T) *requestHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watch = newRequestHold(t)
	return h.watch
}

// refuse refuses the next reads stream reads and the next watches watch creates.
func (h *roleHandleHolds) refuse(reads, watches int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuseReads, h.refuseWatches = reads, watches
}

// disqualifyWatches has each watch created from now on lose its snapshot's eligibility for a
// certificate while on is set, and none after it is cleared.
func (h *roleHandleHolds) disqualifyWatches(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disqualify = on
}

// counts is how many stream reads were made and how many of them were refused.
func (h *roleHandleHolds) counts() (reads, refused int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads, h.refusedReads
}

// streamReadBound is the budget of the handle's stream reads, once the watcher's probes have read
// the stream: the one bound every read carried (budgetedBounds), which the bus arms on its
// client's clock from the client's bucket read bound. A read with no budget, or two reads with
// different ones, fail the test: the handle's budget is then not the one the rig reads.
func (h *roleHandleHolds) streamReadBound(t *testing.T) time.Duration {
	t.Helper()
	testwait.Until(t, "the role claim watcher's probes to read the stream", func() (int, bool) {
		reads, _ := h.counts()
		return reads, reads >= 3
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unbudgeted != 0 || len(h.budgets) != 1 {
		t.Fatalf("the role handle's stream reads carried the budgets %v, and %d carried none; want every read to carry one budget, the bound the bus arms on its client's clock (budgetedBounds)",
			h.budgets, h.unbudgeted)
	}
	for budget := range h.budgets {
		return budget
	}
	return 0
}

type heldRoleStreams struct {
	jetstream.JetStream
	holds *roleHandleHolds
}

func (s heldRoleStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	h := s.holds
	h.mu.Lock()
	h.reads++
	if budget, ok := ctx.Value(streamReadBudget{}).(time.Duration); ok {
		if h.budgets == nil {
			h.budgets = map[time.Duration]int{}
		}
		h.budgets[budget]++
	} else {
		h.unbudgeted++
	}
	refuse := h.refuseReads > 0
	var before, after *requestHold
	if refuse {
		h.refuseReads--
		h.refusedReads++
	} else {
		before, h.read = h.read, nil
		if before == nil {
			after, h.answer = h.answer, nil
		}
	}
	h.mu.Unlock()
	if refuse {
		return nil, errRoleRequestRefused
	}
	if before != nil {
		if err := before.wait(ctx); err != nil {
			return nil, err
		}
	}
	stream, err := s.JetStream.Stream(ctx, name)
	if after != nil {
		if err := after.wait(ctx); err != nil {
			return nil, err
		}
	}
	return stream, err
}

type heldRoleWatches struct {
	jetstream.KeyValue
	holds *roleHandleHolds
}

func (k heldRoleWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	h := k.holds
	h.mu.Lock()
	refuse := h.refuseWatches > 0
	disqualify := h.disqualify
	var hold *requestHold
	if refuse {
		h.refuseWatches--
	} else {
		hold, h.watch = h.watch, nil
	}
	h.mu.Unlock()
	if refuse {
		return nil, errRoleRequestRefused
	}
	if hold != nil {
		if err := hold.wait(ctx); err != nil {
			return nil, err
		}
	}
	if disqualify {
		bus.DisqualifySnapshot(ctx)
	}
	return k.KeyValue.Watch(ctx, keys, opts...)
}

// heldRoleDelivery is the role claim cache (kvwatch.WithCacheWrapper) that holds the apply of the
// next record of a key the test names until the test lets it go: the watcher's delivery, its
// progress through the stream - the revision the copy is complete through - and every hook after
// it wait there, so the copy stays behind its bucket while its watcher follows.
type heldRoleDelivery struct {
	kvwatch.Cache
	mu   sync.Mutex
	key  string
	hold *requestHold
}

// option is the registry option that puts c in front of the role claim cache.
func (c *heldRoleDelivery) option() store.OpenOption {
	return store.WithRoleClaimWatch(kvwatch.WithCacheWrapper(func(inner kvwatch.Cache) kvwatch.Cache {
		c.Cache = inner
		return c
	}))
}

// holdKey holds the next apply of a record of key.
func (c *heldRoleDelivery) holdKey(t *testing.T, key string) *requestHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key, c.hold = key, newRequestHold(t)
	return c.hold
}

func (c *heldRoleDelivery) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.mu.Lock()
	var hold *requestHold
	if c.hold != nil && entry.Key == c.key {
		hold, c.hold = c.hold, nil
	}
	c.mu.Unlock()
	if hold != nil {
		close(hold.reached)
		<-hold.released
	}
	c.Cache.Apply(entry, read)
}

// missedChangeArmed waits until a probe that found the copy behind has armed the role claim
// watcher's missed change, the one long wait the rig keeps then (kvwatchtest.Waits), and returns it.
func (r *grantGuardRig) missedChangeArmed(t *testing.T) *kvwatchtest.Wait {
	t.Helper()
	return testwait.Until(t, "a probe that found the copy behind to arm the missed change", func() (*kvwatchtest.Wait, bool) {
		wait := r.reads.Armed()
		return wait, wait != nil
	})
}

// freshness is what the /healthz answers of a timeline showed: how many there were, the oldest
// age they reported and how many were degraded.
type freshness struct {
	answers  int
	oldest   time.Duration
	degraded int
}

// stepReading moves the registry's clock to until one fake second at a time, reads /healthz at
// each step and records each answer in f. An answer that is not healthy must be the repair's
// late one (requireRepairLate) for the copy's showing as the registry reports it at that very
// moment, since nothing moves the registry's clock between the two reads: a row that counts
// degraded answers counts the copy's stale showing, and no other cause.
func (r *grantGuardRig) stepReading(t *testing.T, reports listenerReports, until time.Time, f *freshness) {
	t.Helper()
	for r.clock.Now().Before(until) {
		r.clock.Advance(min(time.Second, until.Sub(r.clock.Now())))
		answer, raw := reports.ask(t)
		f.answers++
		f.oldest = max(f.oldest, answerAge(t, answer))
		if answer.code != http.StatusOK {
			t.Fatalf("/healthz at %s answered %d %s, want 200: a stale copy is never unhealthy", r.clock.Now().Format(time.RFC3339Nano), answer.code, raw)
		}
		if answer.body["status"] != "healthy" {
			requireRepairLate(t, answer, r.deps.registry.RoleClaimRepair().Err())
			f.degraded++
		}
	}
}

// requireFresh fails the test unless every answer f records was healthy, with an age below limit.
func (f *freshness) requireFresh(t *testing.T, limit time.Duration, why string) {
	t.Helper()
	t.Logf("%d /healthz answers, one each fake second: the oldest age %s, %d degraded (limit %s)", f.answers, f.oldest, f.degraded, limit)
	if f.degraded != 0 || f.oldest >= limit {
		t.Fatalf("across %d answers /healthz reported an age of %s and was degraded %d times, want every answer healthy below %s: %s",
			f.answers, f.oldest, f.degraded, limit, why)
	}
}

// awaitShownAt waits until the copy is shown complete at at, and returns the report then.
func (r *grantGuardRig) awaitShownAt(t *testing.T, what string, at time.Time) store.RoleClaimRepairReport {
	t.Helper()
	return testwait.Until(t, what, func() (store.RoleClaimRepairReport, bool) {
		report := r.deps.registry.RoleClaimRepair()
		return report, report.CompletedAt.Equal(at)
	})
}

// awaitProbeAt waits until a probe sent at the registry clock's present has shown the copy complete
// there (kvwatch.ReadPoint.ShownAt), so the probe the row arms a hold for next is sent at that same
// moment.
func (r *grantGuardRig) awaitProbeAt(t *testing.T) time.Time {
	t.Helper()
	_, _, watcher := roleClaimCopy(t, r.deps.registry)
	now := r.clock.Now()
	testwait.Until(t, "a probe sent at the clock's present to show the copy complete", func() (time.Time, bool) {
		shown := watcher.ReadPoint().ShownAt
		return shown, shown.Equal(now)
	})
	return now
}

// A delayed start spends the interval from the copy's last showing, not from the end of a
// durable bind. Checks keep health and the grant guard fresh while the listener finishes starting.
func TestARoleCopyCheckStartedAfterWarmUpKeepsHealthAndTheGrantGuardFresh(t *testing.T) {
	t.Parallel()
	const holder, role = "ses_slow_role_check_start", "slow-role-check-start"
	for _, delay := range []time.Duration{60 * time.Second, 70 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			holds := &roleHandleHolds{}
			rig := newHealthzRepairRig(t, "slow_role_check_start", holds.option())
			rig.seed(t, holder, role)
			rig.ageClaim(t, role, 2*rig.liveWindow())
			rig.caughtUp(t)
			before := rig.deps.registry.RoleClaimRepair()
			reports := reportsOver(rig.deps)
			requireHealthy(t, reports.health(t, "after role warm-up"), "the role copy's first read completed")

			rig.clock.Advance(delay)
			hold := holds.holdWatch(t)
			checks := rig.startChecks(t)
			armed := checks.AwaitArmed(t, "the delayed check loop's first wait or attempt deadline", 1)
			if delay < 65*time.Second {
				firstWait := 65*time.Second - delay
				if got := armed[0].Sub(checks.Now()); got != firstWait {
					t.Fatalf("after a %s start delay the first check waits %s, want %s from the copy's last showing", delay, got, firstWait)
				}
				rig.clock.Advance(firstWait)
				checks.Advance(firstWait)
			} else if got := armed[0].Sub(checks.Now()); got > 10*time.Second {
				t.Fatalf("after a %s start delay the loop armed a %s wait, want an immediate attempt with its 10s deadline", delay, got)
			}
			testwait.Receive(t, "the first check's metadata scan", hold.reached)
			hold.let()
			at := rig.clock.Now()
			after := rig.awaitShownAt(t, "the first check to show the copy complete", at)
			if after.Completed != before.Completed {
				t.Fatalf("the first check completed %d whole reads, want a comparison alone", after.Completed-before.Completed)
			}
			// A real probe must certify the aged revision inside the 100s window before the jump.
			rig.awaitProbeAt(t)

			// At this point a full interval after the delayed start would still be waiting,
			// while the start's showing has passed the health and grant guard's 120s bound.
			rig.clock.Advance(before.CompletedAt.Add(store.RoleClaimRepairBound + time.Second).Sub(rig.clock.Now()))
			requireHealthy(t, reports.health(t, "while the durable bind finishes"), "the first comparison renewed freshness before the bound")
			if verdict, err := roleOwnSessionVerdict(rig.deps.registry, role, rig.storedClaim(t, role), secondProcess, rig.liveWindow()); verdict != roleTakenFromHolder || err != nil {
				t.Fatalf("the own-session grant verdict after the delayed start is %v (%v), want the guard open", verdict, err)
			}
			rig.requireHeldBy(t, role, holdingProcess, "a comparison and verdict alone write no claim")
		})
	}
}

// c-repair-bound, the listener's half. /healthz carries when the role claim copy was last shown
// complete - how long ago on the registry's clock, the bound, and what the last whole read put back
// and took out - and /metrics carries the same as three gauges with no sample before a read has
// completed. Over 10 fake minutes the copy's checks find it equal, and each shows it complete at
// its send with no whole read: the answer stays healthy. With the clock moved past the bound and no
// showing since, /healthz answers 200 "degraded" naming the repair, every other field kept and
// never 503; the check that finds the drift asks for a whole read, which makes it healthy again and
// counts the claim the copy lost as put back and the two it held for no claim as taken out. Past
// the bound after a disconnect with no rewatch it is degraded again, and the rewatch that resumes
// runs a check at once, which makes it healthy with no whole read.
func TestHealthzReportsWhenTheRoleCopyWasLastShownCompleteAndIsDegradedPast120s(t *testing.T) {
	t.Parallel()
	const (
		consumer = "listener-healthz-role-claim-repair"
		holder   = "ses_healthz_role_claim_repair"
		lost     = "healthz-repair-lost"
	)
	surplus := []string{"healthz-repair-surplus-a", "healthz-repair-surplus-b"}
	rig := newHealthzRepairRig(t, consumer)

	// A listener whose copy has completed no whole read: the view refuses, which /healthz names,
	// and the repair's field names no read.
	restarted := unreadRegistry(t, rig.client, rig.clock)
	unread := reportsOver(&listenerDeps{client: rig.client, registry: restarted, sessions: rig.deps.sessions,
		caches: listenerCaches(restarted, rig.deps.sessions, nil, nil), consumer: consumer})
	answer := unread.health(t, "no whole read of the role claims completed")
	if reported, _ := answer.body["error"].(string); answer.code != http.StatusOK || answer.body["status"] != "degraded" ||
		!strings.HasPrefix(reported, "role claim view unavailable: ") {
		t.Fatalf("/healthz of a listener that completed no whole read = %d %v, want 200 degraded naming the role claim view", answer.code, answer.body)
	}
	requireRepairField(t, answer, repairField(time.Time{}, 0, 0, 0))
	unread.requireNoRepairSamples(t)

	reports := reportsOver(rig.deps)
	rig.seed(t, holder, lost)
	started := rig.deps.registry.RoleClaimRepair()
	answer = reports.health(t, "after the start's whole read")
	requireHealthy(t, answer, "the start's read completed and nothing is late")
	requireRepairField(t, answer, repairField(started.CompletedAt, rig.clock.Now().Sub(started.CompletedAt), 0, 0))
	reports.requireRepairSamples(t, started.CompletedAt, 0, 0)

	// 10 fake minutes of checks that find the copy equal: each shows it complete at its send, no
	// whole read runs, and the answer a second before each check is healthy too.
	interval := rig.checkDue(t)
	equalFrom := rig.clock.Now()
	shown := started.CompletedAt
	for checks := 1; rig.clock.Now().Sub(equalFrom) < 10*time.Minute; checks++ {
		rig.clock.Advance(interval - time.Second)
		answer = reports.health(t, fmt.Sprintf("a second before equal check %d", checks))
		requireHealthy(t, answer, "the copy was shown complete less than the bound ago")
		requireRepairField(t, answer, repairField(shown, rig.clock.Now().Sub(shown), 0, 0))
		rig.clock.Advance(time.Second)
		report := rig.check(t)
		if report.Completed != started.Completed || !report.CompletedAt.Equal(rig.clock.Now()) {
			t.Fatalf("equal check %d left the report %+v, want it shown complete at its send %s with no whole read since the start's %d",
				checks, report, rig.clock.Now(), started.Completed)
		}
		shown = report.CompletedAt
		answer = reports.health(t, fmt.Sprintf("after equal check %d", checks))
		requireHealthy(t, answer, "the check showed the copy complete just now")
		requireRepairField(t, answer, repairField(shown, 0, 0, 0))
		reports.requireRepairSamples(t, shown, 0, 0)
		if checks == 1 {
			// Certify the seeded revision by a real probe inside the 100s window.
			rig.awaitProbeAt(t)
		}
	}

	// The copy, settled by a whole read, drifts both ways, and the clock moves past the bound with
	// no showing since.
	settled := rig.loseRoleFromCopy(t, lost)
	requireDrift(t, rig.deps.registry, lost, "", holder)
	for _, role := range surplus {
		holdRoleInCopy(t, rig.deps.registry, role, holder)
		requireDrift(t, rig.deps.registry, role, holder, "")
	}
	late := store.RoleClaimRepairBound + time.Second
	rig.clock.Advance(settled.CompletedAt.Add(late).Sub(rig.clock.Now()))
	answer = reports.health(t, "past the bound with no showing since")
	requireRepairLate(t, answer, rig.deps.registry.RoleClaimRepair().Err())
	requireRepairField(t, answer, repairField(settled.CompletedAt, late, 0, 0))
	reports.requireRepairSamples(t, settled.CompletedAt, 0, 0)

	repaired := rig.check(t)
	if !repaired.CompletedAt.Equal(rig.clock.Now()) || repaired.PutBack != 1 || repaired.TookOut != len(surplus) {
		t.Fatalf("the report of the whole read the check asked for = %+v, want it completed at %s with 1 claim put back and %d taken out",
			repaired, rig.clock.Now(), len(surplus))
	}
	answer = reports.health(t, "after the whole read the check asked for")
	requireHealthy(t, answer, "the whole read completed on the registry's clock just now")
	requireRepairField(t, answer, repairField(repaired.CompletedAt, 0, 1, len(surplus)))
	reports.requireRepairSamples(t, repaired.CompletedAt, 1, len(surplus))

	// A disconnect with no rewatch: nothing shows the copy complete, and past the bound the answer
	// is degraded while the view still serves, the copy being stale for less than its stale bound.
	_, _, watcher := roleClaimCopy(t, rig.deps.registry)
	rig.clock.Advance(time.Minute)
	rig.awaitProbeAt(t)
	watcher.Disconnected()
	rig.clock.Advance(repaired.CompletedAt.Add(late).Sub(rig.clock.Now()))
	if err := rig.deps.registry.RoleViewErr(); err != nil {
		t.Fatalf("61 s after the disconnect the role claim view refuses (%v), want it serving: the row is about the repair", err)
	}
	answer = reports.health(t, "past the bound after a disconnect with no rewatch")
	requireRepairLate(t, answer, rig.deps.registry.RoleClaimRepair().Err())
	requireRepairField(t, answer, repairField(repaired.CompletedAt, late, 1, len(surplus)))

	// The rewatch resumes, and its completion has the check loop run a check at once, which shows
	// the copy complete at its send: healthy again with no whole read.
	if err := watcher.Rewatch(testwait.Context(t), rig.client.Conn); err != nil {
		t.Fatalf("the rewatch after the disconnect: %v", err)
	}
	recovered := rig.awaitShownAt(t, "the check the resumed read asked for to show the copy complete", rig.clock.Now())
	if recovered.Completed != repaired.Completed {
		t.Fatalf("across the disconnect %d whole reads completed, want none: the rewatch resumed", recovered.Completed-repaired.Completed)
	}
	answer = reports.health(t, "after the check the resumed read asked for")
	requireHealthy(t, answer, "the check showed the copy complete just now")
	requireRepairField(t, answer, repairField(recovered.CompletedAt, 0, 1, len(surplus)))
}

// c-repair-bound's gauges. /metrics carries the role claim copy's repair as its three gauges, under
// the names they have always had: the Unix time the copy was last shown complete, and the claims
// the last whole read put back and took out. A check that finds the copy equal moves the time and
// leaves the counts; a check that finds a claim lost and two kept for no claim asks for a whole
// read, whose counts the gauges carry - one restored, two removed - and a later equal check moves
// the time again and keeps those counts.
func TestMetricsReportLastShownCompleteAndTheRolesRepairsRestoredAndRemoved(t *testing.T) {
	t.Parallel()
	const (
		consumer = "listener-metrics-role-claim-repair"
		holder   = "ses_metrics_role_claim_repair"
		lost     = "metrics-repair-lost"
	)
	surplus := []string{"metrics-repair-surplus-a", "metrics-repair-surplus-b"}
	rig := newHealthzRepairRig(t, consumer)
	reports := reportsOver(rig.deps)
	rig.seed(t, holder, lost)
	started := rig.deps.registry.RoleClaimRepair()
	reports.requireRepairSamples(t, started.CompletedAt, 0, 0)

	interval := rig.checkDue(t)
	rig.clock.Advance(interval)
	equal := rig.check(t)
	if equal.Completed != started.Completed || !equal.CompletedAt.Equal(rig.clock.Now()) {
		t.Fatalf("the equal check left the report %+v, want it shown complete at %s with no whole read", equal, rig.clock.Now())
	}
	reports.requireRepairSamples(t, equal.CompletedAt, 0, 0)

	rig.loseRoleFromCopy(t, lost)
	for _, role := range surplus {
		holdRoleInCopy(t, rig.deps.registry, role, holder)
	}
	rig.clock.Advance(interval)
	repaired := rig.check(t)
	if repaired.Completed <= equal.Completed || repaired.PutBack != 1 || repaired.TookOut != len(surplus) {
		t.Fatalf("the check of the drifted copy left the report %+v, want a whole read that put back 1 and took out %d", repaired, len(surplus))
	}
	reports.requireRepairSamples(t, repaired.CompletedAt, 1, len(surplus))

	rig.clock.Advance(interval)
	again := rig.check(t)
	if again.Completed != repaired.Completed || !again.CompletedAt.Equal(rig.clock.Now()) {
		t.Fatalf("the equal check after the repair left the report %+v, want it shown complete at %s with no whole read", again, rig.clock.Now())
	}
	reports.requireRepairSamples(t, again.CompletedAt, 1, len(surplus))
}

// An uncertified first read, the listener's half. The start's whole read of a role bucket whose
// every watch loses its snapshot's certificate completes: the copy it filled answers, and it counts
// as a whole read that repaired nothing, yet nothing has shown the copy complete. /healthz answers
// 200 "degraded" naming the repair, with role_claim_repair's time and age null and its counts 0;
// /metrics has the two count samples and no timestamp sample; and the grant guard refuses to give
// an own-session claim nobody renewed away. Once watches may be certified again, the check loop
// started then compares at once rather than after an interval, and its certified comparison shows
// the copy complete at its send with no further whole read: /healthz is healthy with that time and
// an age counted from it, /metrics carries the time, and the route gives the role away.
func TestAnUncertifiedFirstRoleReadReportsNoFreshnessUntilACheckShowsTheCopyComplete(t *testing.T) {
	t.Parallel()
	const (
		consumer = "listener-uncertified-first-role-read"
		holder   = "ses_uncertified_first_role_read"
		role     = "uncertified-first-role-read"
	)
	holds := &roleHandleHolds{}
	holds.disqualifyWatches(true)
	rig := newHealthzRepairRig(t, consumer, holds.option())
	reports := reportsOver(rig.deps)
	rig.seed(t, holder, role)
	rig.ageClaim(t, role, 2*rig.liveWindow())
	rig.caughtUp(t)
	started := rig.deps.registry.RoleClaimRepair()
	if started.Completed == 0 || !started.CompletedAt.IsZero() || started.Age != 0 || started.Err() == nil {
		t.Fatalf("after the uncertified start's read the report is %+v with the error %v, want a whole read completed, no time, no age and an error",
			started, started.Err())
	}
	answer := reports.health(t, "after the uncertified start's read")
	requireRepairLate(t, answer, started.Err())
	requireRepairField(t, answer, repairField(time.Time{}, 0, 0, 0))
	reports.requireRepairSamples(t, time.Time{}, 0, 0)
	recorder := rig.claim(t, holder, role, secondProcess)
	requireGuardRefusal(t, recorder, role, holder, "role claim repair: ")
	rig.requireHeldBy(t, role, holdingProcess, "a claim refused writes nothing")

	rig.caughtUp(t)
	holds.disqualifyWatches(false)
	hold := holds.holdWatch(t)
	checks := rig.startChecks(t)
	if armed := checks.AwaitArmed(t, "the check loop's first attempt deadline, or its first wait", 1); armed[0].Sub(checks.Now()) > 10*time.Second {
		t.Fatalf("the check loop of a copy nothing has shown complete armed %v first at %s, want its first attempt at once, with its 10s deadline",
			armed, checks.Now())
	}
	testwait.Receive(t, "the first check's metadata scan", hold.reached)
	hold.let()
	shown := rig.clock.Now()
	recovered := rig.awaitShownAt(t, "the first check to show the copy complete", shown)
	if recovered.Completed != started.Completed || recovered.PutBack != 0 || recovered.TookOut != 0 {
		t.Fatalf("the first check left the report %+v, want the copy shown complete with no whole read since the start's %d", recovered, started.Completed)
	}
	answer = reports.health(t, "after the certified check")
	requireHealthy(t, answer, "the check showed the copy complete just now")
	requireRepairField(t, answer, repairField(shown, 0, 0, 0))
	reports.requireRepairSamples(t, shown, 0, 0)

	rig.clock.Advance(30 * time.Second)
	answer = reports.health(t, "30 s after the certified check")
	requireHealthy(t, answer, "the copy was shown complete less than the bound ago")
	requireRepairField(t, answer, repairField(shown, 30*time.Second, 0, 0))
	if recorder := rig.claim(t, holder, role, secondProcess); recorder.Code != http.StatusOK {
		t.Fatalf("the second process's claim once a check showed the copy complete: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	rig.requireHeldBy(t, role, secondProcess, "the role is given to the claimant once the copy is shown complete")
}

// newFreshnessRig is newHealthzRepairRig whose role claim watcher's handles and deliveries the row
// can hold (roleHandleHolds, heldRoleDelivery), with options after them, and the reports over it.
// Its bus client, whose connection the registry's buckets are opened on and which therefore owns
// the role handle, runs its own bounds on budgetedBounds in place of heldClient's clock, so the
// handle's stream reads carry the budget the bus arms for them (streamReadBound). The watcher arms
// its waits through the holds' probeArms, after the rig's own AfterFunc, over the Waits the rig
// reads (rig.reads), so the missed change is still the long wait the rig keeps and a row keeps
// the next probe's wait when it asks (spaceNextProbe).
func newFreshnessRig(t *testing.T, consumer string, options ...store.OpenOption) (*grantGuardRig, listenerReports, *roleHandleHolds, *heldRoleDelivery) {
	t.Helper()
	holds := &roleHandleHolds{probes: &probeArms{waits: &kvwatchtest.Waits{}}}
	delivery := &heldRoleDelivery{}
	client := setupPublishTestClient(t, bus.WithClock(&budgetedBounds{heldBounds: heldBoundsToTheGiveUp(t)}))
	rig := newHealthzRepairRigOn(t, client, consumer, append([]store.OpenOption{holds.option(), holds.probes.option(), delivery.option()}, options...)...)
	rig.reads = holds.probes.waits
	return rig, reportsOver(rig.deps), holds, delivery
}

// spaceNextProbe starts the probe after a held one, the probe's spacing after that one ended,
// with the next stream read held before it reaches the server, and returns that hold once the
// probe waits there. rearm is the channel of a keep (probeArms.keepNext) armed before the held
// probe was let go or failed: the watcher arms the next probe's wait only once the held one's read
// has returned, and that wait is the one rearm hands on. Its delay must be the probe's spacing; the
// registry clock moves by exactly that delay, /healthz read each fake second, and only then is the
// next read's hold armed, with no /healthz read due, and the kept wait's probe started on a
// goroutine of its own, since it runs until its read is let go. A wait the watcher stopped fails
// the test and starts nothing.
func (r *grantGuardRig) spaceNextProbe(t *testing.T, reports listenerReports, holds *roleHandleHolds, rearm <-chan *keptProbe, f *freshness) *requestHold {
	t.Helper()
	kept := testwait.Receive(t, "the watcher to arm its next probe's wait once the held probe's read returned", rearm)
	if kept.delay != kvwatch.StreamProbeInterval {
		t.Fatalf("the watcher armed its next probe %s after the held one, want the probe's spacing %s", kept.delay, kvwatch.StreamProbeInterval)
	}
	r.stepReading(t, reports, r.clock.Now().Add(kept.delay), f)
	next := holds.holdRead(t)
	if kept.stopped.Load() {
		t.Fatal("the watcher stopped the probe wait the row kept before its spacing passed")
	}
	go kept.start()
	testwait.Receive(t, "the probe the kept wait started to wait before it reaches the server", next.reached)
	return next
}

// streamReadBudget is the key under which a deadline context budgetedBounds arms carries the span
// it was armed for.
type streamReadBudget struct{}

// budgetedBounds is the clock of a freshness rig's bus client (newFreshnessRig): heldClient's own
// (heldBoundsToTheGiveUp), on which every bound of the client is armed as before and which nothing
// moves before the shared give-up, so no bound of the client ends by itself, whose deadline
// contexts each carry the span they were armed for (streamReadBudget). The bus bounds a stream
// read on the clock of the client that owns the connection, by that client's bucket read bound
// (bus.KeyValue.ReadStreamState: clock.WithShownTimeout of bus.RequestTimeout, where the client
// sets no bus.WithBucketReadTimeout, as no deployment does), so a read the role handle makes
// carries the budget the production listener's read has, armed on the clock it runs on. The
// deadline the read's context shows nats.go measures nothing: a fake's deadline context keeps
// its deadline to itself, and clock.WithShownDeadline shows one unreported far off.
type budgetedBounds struct {
	*heldBounds
}

func (c *budgetedBounds) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.heldBounds.WithTimeout(context.WithValue(ctx, streamReadBudget{}, d), d)
}

// freshnessEpsilon is how much short of each bound the worst timing lands: the probe's request,
// the copy's lag before the missed-change deadline and the delayed comparison each end this much
// before their bound.
const freshnessEpsilon = 100 * time.Millisecond

// attemptDeadline is how long the check under way has before its deadline on the loop's fake: the
// deadline it armed there beside the loop's next wait, less the fake's present.
func (r *grantGuardRig) attemptDeadline(t *testing.T) time.Duration {
	t.Helper()
	checks := r.startChecks(t)
	armed := checks.AwaitArmed(t, "the check under way to arm its deadline beside the loop's next wait", 2)
	return armed[0].Sub(checks.Now())
}

// worstTiming drives the copy's freshness through the worst timing a copy behind its bucket meets,
// reading /healthz each fake second into f, and returns the limit the bounds the run read add up
// to: the missed-change bound, the probe's spacing, its stream read's budget (streamReadBound), the
// check's interval and its deadline. A check shows the copy complete at the registry clock's
// present; one fake second on, the last probe that finds the copy complete is sent, s0. Its answer
// is held, and it is let go at s0 plus its budget but epsilon, before its bound, as a read that
// took almost all of it, and its wait returns nil. The watcher arms the next probe's wait only once
// that read has returned; the row keeps that wait (spaceNextProbe), checks it is the probe's
// spacing, moves the registry clock by exactly that much and starts the next probe itself, at s1,
// with its read held before the server: no probe is started by a wait on the real clock. That
// probe finds a claim another listener wrote, whose delivery is held. The check due just before the
// missed change at s1 plus the bound finds the copy behind and equal through what it applied, and
// shows it complete at the watcher's last showing, s0, not at its own send. That check is fired no
// later than the loop's interval after the first, never late. The delivery is let go before the
// missed change is due, which clears its wait, and the next check, one interval later, takes its
// deadline but epsilon to compare: the copy's showing is oldest just before that check publishes
// its send. whileDelayed, when it is not nil, is called with s0 at that moment, the comparison
// still held.
//
// With failProbe the probe started at s1 fails at s1 plus its budget but epsilon, before its bound,
// as a request that used almost all of it does (requestHold.fail), and its wait returns its
// refusal; the next probe, started the kept wait's spacing after that failure, is the one that
// finds the claim and arms the missed change, and so s1 is that much later. The failed probe moves
// nothing: the watcher's last showing and the copy's stay where they were. The limit then holds the
// failed request's budget and spacing too.
func (r *grantGuardRig) worstTiming(t *testing.T, reports listenerReports, holds *roleHandleHolds, delivery *heldRoleDelivery, f *freshness, failProbe bool, whileDelayed func(proved time.Time)) time.Duration {
	t.Helper()
	const lagged = "freshness-lagged"
	interval := r.checkDue(t)
	r.clock.Advance(time.Second)
	first := r.check(t)
	timeout := holds.streamReadBound(t)

	r.stepReading(t, reports, r.clock.Now().Add(time.Second), f)
	s0 := r.awaitProbeAt(t)
	probe := holds.holdAnswer(t)
	testwait.Receive(t, "the probe sent at s0 to wait with its answer", probe.reached)
	r.stepReading(t, reports, s0.Add(timeout-freshnessEpsilon), f)
	rearm := holds.probes.keepNext()
	probe.let()
	if err := probe.waited(t); err != nil {
		t.Fatalf("the probe sent at s0, let go before its budget, returned %v, want its answer", err)
	}
	next := r.spaceNextProbe(t, reports, holds, rearm, f)
	s1 := r.clock.Now()
	_, _, watcher := roleClaimCopy(t, r.deps.registry)
	if failProbe {
		failed := next
		r.stepReading(t, reports, s1.Add(timeout-freshnessEpsilon), f)
		rearm = holds.probes.keepNext()
		failed.fail()
		if err := failed.waited(t); !errors.Is(err, errRoleRequestRefused) {
			t.Fatalf("the probe started at %s, failed before its budget, returned %v, want the refusal %v", s1.Format(time.RFC3339Nano), err, errRoleRequestRefused)
		}
		next = r.spaceNextProbe(t, reports, holds, rearm, f)
		s1 = r.clock.Now()
		if report := r.deps.registry.RoleClaimRepair(); !report.CompletedAt.Equal(first.CompletedAt) {
			t.Fatalf("after the failed probe the copy was last shown complete at %s, want the first check's %s kept", report.CompletedAt, first.CompletedAt)
		}
	}
	if shown := watcher.ReadPoint().ShownAt; !shown.Equal(s0) {
		t.Fatalf("the watcher last showed the copy complete at %s, want at the probe sent at s0, %s", shown, s0)
	}
	held := delivery.holdKey(t, lagged)
	r.writeRoleRecord(t, lagged, "ses_freshness_lagged")
	next.let()
	if err := next.waited(t); err != nil {
		t.Fatalf("the probe started at s1, let go at once, returned %v, want its answer", err)
	}
	testwait.Receive(t, "the watcher to hold the lagged claim's delivery", held.reached)
	bound := r.missedChangeArmed(t).Delay().Round(time.Second)

	c1 := s1.Add(bound - freshnessEpsilon)
	if c1.Sub(first.CompletedAt) > interval {
		t.Fatalf("the check behind the copy comes %s after the first, past the loop's interval %s: the row would hold the loop's wait", c1.Sub(first.CompletedAt), interval)
	}
	r.stepReading(t, reports, c1, f)
	r.fireCheck(t)
	behind := r.awaitShownAt(t, "the check of the copy behind its bucket to show it complete at the watcher's last showing", s0)
	t.Logf("the check at %s, of a copy behind its bucket, showed it complete at %s: %+v", c1.Format(time.RFC3339Nano), s0.Format(time.RFC3339Nano), behind)
	held.let()
	r.caughtUp(t)

	c2 := c1.Add(interval)
	r.stepReading(t, reports, c2, f)
	scan := holds.holdWatch(t)
	r.fireCheck(t)
	testwait.Receive(t, "the next check's scan to wait", scan.reached)
	deadline := r.attemptDeadline(t)
	r.stepReading(t, reports, c2.Add(deadline-freshnessEpsilon), f)
	if whileDelayed != nil {
		whileDelayed(s0)
	}
	scan.let()
	r.awaitShownAt(t, "the delayed check to show the caught-up copy complete at its send", c2)
	limit := bound + kvwatch.StreamProbeInterval + timeout + interval + deadline
	if failProbe {
		limit += timeout + kvwatch.StreamProbeInterval
	}
	t.Logf("the bounds read: missed change %s, probe spacing %s, stream read timeout %s, check interval %s, deadline %s, a failed probe %v: %s",
		bound, kvwatch.StreamProbeInterval, timeout, interval, deadline, failProbe, limit)
	return limit
}

// The copy's freshness stays inside its bound at the worst timing, with /healthz read each fake
// second throughout:
//
//   - caught up: the next check's comparison takes almost its whole deadline, and the copy is shown
//     complete no longer than the interval and the deadline ago, 75 s;
//   - behind: the last probe that found the copy complete takes almost its whole stream-read
//     timeout, the copy's delivery is held until just before the missed-change deadline, the check
//     then finds it behind and shows it complete at the watcher's last showing (CompletedAt is
//     shownAt), and the next check takes almost its whole deadline: the age stays below the 117 s
//     the bounds add up to, and the answer is never degraded;
//   - one fast setup failure: the next check's scan is refused, its retry 5 s later takes almost its
//     whole deadline, and the copy is shown complete no longer than 80 s ago;
//   - control: the behind row with a 70-second interval passes the 120 s bound, and the answer is
//     degraded there, each degraded answer naming the repair late at the copy's age then
//     (stepReading), not any other cause.
func TestTheFreshnessStaysInsideItsBoundAtTheWorstTiming(t *testing.T) {
	t.Parallel()

	t.Run("caught up", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, _ := newFreshnessRig(t, "listener-freshness-caught-up")
		interval := rig.checkDue(t)
		rig.clock.Advance(time.Second)
		first := rig.check(t)
		f := &freshness{}
		next := first.CompletedAt.Add(interval)
		rig.stepReading(t, reports, next, f)
		scan := holds.holdWatch(t)
		rig.fireCheck(t)
		testwait.Receive(t, "the next check's scan to wait", scan.reached)
		deadline := rig.attemptDeadline(t)
		rig.stepReading(t, reports, next.Add(deadline-freshnessEpsilon), f)
		scan.let()
		rig.awaitShownAt(t, "the delayed check to show the copy complete at its send", next)
		f.requireFresh(t, interval+deadline, "a caught-up copy is shown complete no longer than the interval and the deadline ago")
	})

	t.Run("behind at the worst timing", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, delivery := newFreshnessRig(t, "listener-freshness-behind")
		f := &freshness{}
		limit := rig.worstTiming(t, reports, holds, delivery, f, false, nil)
		if limit >= store.RoleClaimRepairBound {
			t.Fatalf("the bounds read add up to %s, want inside the %s repair bound", limit, store.RoleClaimRepairBound)
		}
		f.requireFresh(t, limit, "a copy behind a successful probe is shown complete no longer than the bounds add up to")
		if f.oldest < limit-time.Second {
			t.Fatalf("the oldest age read was %s, want within a second of %s: the row did not reach the worst timing", f.oldest, limit)
		}
	})

	t.Run("one fast setup failure", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, _ := newFreshnessRig(t, "listener-freshness-setup-failure")
		interval := rig.checkDue(t)
		rig.clock.Advance(time.Second)
		first := rig.check(t)
		f := &freshness{}
		next := first.CompletedAt.Add(interval)
		rig.stepReading(t, reports, next, f)
		holds.refuse(0, 1)
		rig.fireCheck(t)
		checks := rig.startChecks(t)
		// The failed attempt's own deadline is let go before its retry is armed, so the retry is
		// the timer due the re-read delay on: the one wait the loop arms there.
		retry := checks.Now().Add(kvwatch.RereadDelay)
		checks.AwaitArmedAt(t, "the failed check's retry", retry)
		retryIn := retry.Sub(checks.Now())
		rig.stepReading(t, reports, next.Add(retryIn), f)
		scan := holds.holdWatch(t)
		checks.Set(retry)
		testwait.Receive(t, "the retry's scan to wait", scan.reached)
		deadline := rig.attemptDeadline(t)
		rig.stepReading(t, reports, next.Add(retryIn+deadline-freshnessEpsilon), f)
		scan.let()
		rig.awaitShownAt(t, "the retry to show the copy complete at its send", next.Add(retryIn))
		f.requireFresh(t, interval+retryIn+deadline, "a check whose setup failed once is retried and shows the copy complete inside the interval, the retry's wait and the deadline")
	})

	t.Run("control: a 70-second interval", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, delivery := newFreshnessRig(t, "listener-freshness-control", store.WithRoleCopyCheckInterval(70*time.Second))
		f := &freshness{}
		limit := rig.worstTiming(t, reports, holds, delivery, f, false, nil)
		t.Logf("with a 70 s interval the bounds add up to %s; the oldest age read %s, %d answers degraded", limit, f.oldest, f.degraded)
		if f.oldest <= store.RoleClaimRepairBound || f.degraded == 0 {
			t.Fatalf("with a 70 s interval the oldest age read was %s and %d answers were degraded, want past the %s bound and degraded there",
				f.oldest, f.degraded, store.RoleClaimRepairBound)
		}
	})
}

// A failed probe at the copy's maximum lag keeps the health timestamp conservative. Both rows run
// worstTiming over a role whose holder stopped renewing it, and differ only in one probe. In the
// failing row the probe sent after the last one that found the copy complete, s0, takes its own
// stream read's timeout but epsilon and fails (requestHold.fail): it moves neither the copy's last
// showing nor the watcher's. The next probe, the probe's spacing later, finds the claim another
// listener wrote and arms the missed change; the claim's delivery is let go just before that
// change is due, so its wait is cleared and no whole read runs, and the check at the interval
// after the one that found the copy behind takes its deadline but epsilon to compare. While that
// equal comparison is held, the copy caught up, the copy was last shown complete at s0, more than
// 120 s before: the answer is degraded naming the repair, and the grant guard refuses a second
// process the role with its 409 and writes nothing. The answers before the comparison are healthy
// up to 118.7 s at the base; the age reaches within a second of the 129 s the bounds and the
// failed request add up to; and the comparison, once let go, restores the answer and the guard,
// which then gives the role away. Control: with no failed probe the same timeline stays inside the
// 117 s the bounds add up to, the answer is healthy and the guard open while the comparison is
// held.
func TestAFailedProbeAtMaximumLagKeepsTheHealthTimestampConservative(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_failed_probe_lag"
		role   = "failed-probe-lag"
	)

	t.Run("one failed probe", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, delivery := newFreshnessRig(t, "listener-failed-probe-lag")
		rig.seed(t, holder, role)
		rig.ageClaim(t, role, 2*rig.liveWindow())
		f := &freshness{}
		delayed := false
		limit := rig.worstTiming(t, reports, holds, delivery, f, true, func(proved time.Time) {
			delayed = true
			if report := rig.deps.registry.RoleClaimRepair(); !report.CompletedAt.Equal(proved) {
				t.Fatalf("while the equal comparison is held the copy was last shown complete at %s, want the last proved probe's send %s kept", report.CompletedAt, proved)
			}
			answer := reports.health(t, "while the equal comparison after the failed probe is held")
			requireRepairLate(t, answer, rig.deps.registry.RoleClaimRepair().Err())
			recorder := rig.claim(t, holder, role, secondProcess)
			requireGuardRefusal(t, recorder, role, holder, "role claim repair: ")
			rig.requireHeldBy(t, role, holdingProcess, "a claim refused writes nothing")
		})
		if !delayed {
			t.Fatal("the timeline never reached its held comparison")
		}
		t.Logf("with one failed probe the bounds add up to %s; the oldest age read %s, %d answers degraded", limit, f.oldest, f.degraded)
		if limit <= store.RoleClaimRepairBound {
			t.Fatalf("with one failed probe the bounds read add up to %s, want past the %s repair bound", limit, store.RoleClaimRepairBound)
		}
		if f.oldest < limit-time.Second || f.degraded == 0 {
			t.Fatalf("with one failed probe the oldest age read was %s and %d answers were degraded, want within a second of %s and degraded past the %s bound",
				f.oldest, f.degraded, limit, store.RoleClaimRepairBound)
		}
		requireHealthy(t, reports.health(t, "after the held comparison showed the copy complete"), "the comparison showed the copy complete at its send")
		if recorder := rig.claim(t, holder, role, secondProcess); recorder.Code != http.StatusOK {
			t.Fatalf("the second process's claim once the comparison showed the copy complete: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
		rig.requireHeldBy(t, role, secondProcess, "the role is given to the claimant once the copy is shown complete")
	})

	t.Run("control: no failed probe", func(t *testing.T) {
		t.Parallel()
		rig, reports, holds, delivery := newFreshnessRig(t, "listener-failed-probe-control")
		rig.seed(t, holder, role)
		rig.ageClaim(t, role, 2*rig.liveWindow())
		f := &freshness{}
		delayed := false
		limit := rig.worstTiming(t, reports, holds, delivery, f, false, func(proved time.Time) {
			delayed = true
			if report := rig.deps.registry.RoleClaimRepair(); !report.CompletedAt.Equal(proved) {
				t.Fatalf("while the equal comparison is held the copy was last shown complete at %s, want the last proved probe's send %s kept", report.CompletedAt, proved)
			}
			requireHealthy(t, reports.health(t, "while the equal comparison is held, with no failed probe"), "the copy was shown complete less than the bound ago")
			if verdict, err := roleOwnSessionVerdict(rig.deps.registry, role, rig.storedClaim(t, role), secondProcess, rig.liveWindow()); verdict != roleTakenFromHolder || err != nil {
				t.Fatalf("while the equal comparison is held, with no failed probe, the guard answers %v (%v), want the role given away", verdict, err)
			}
		})
		if !delayed {
			t.Fatal("the timeline never reached its held comparison")
		}
		if limit >= store.RoleClaimRepairBound {
			t.Fatalf("with no failed probe the bounds read add up to %s, want inside the %s repair bound", limit, store.RoleClaimRepairBound)
		}
		f.requireFresh(t, limit, "with no failed probe the copy is shown complete no longer than the bounds add up to")
	})
}

// c-lost-claim, the listener's half. A claim the bucket holds and the copy lost is in neither the
// holder's row of GET /v1/sessions nor its GET /v1/registry/<session id>, which both read the copy;
// no registration runs, since its renewal would write the claim and so put it back in the copy;
// and once the copy's check - due inside the bound - has found the loss and the whole read it asks
// for has run, both name the role again. The claim record is never written in between, so the read
// is what put it back; the copy is settled before the loss (loseRoleFromCopy), so the watcher's
// delivery of the claim's own record cannot put it back first.
func TestARoleCopyLostClaimIsBackInTheSessionsRowsAndTheRegistryWithinTheBound(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_role_copy_lost_rows"
		role   = "role-copy-lost-rows"
	)
	rig := newGrantGuardRig(t)
	rig.seed(t, holder, role)
	rolesNamed := func(when string) (listed, entry []string) {
		t.Helper()
		row, ok := sessionRows(t, rig.deps.registry, rig.deps)[holder]
		if !ok {
			t.Fatalf("%s: GET /v1/sessions lists no row for %s", when, holder)
		}
		answer := sessionEntryRoute(t, rig.deps, holder)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: GET /v1/registry/%s: status %d %s, want 200", when, holder, answer.Code, answer.Body.String())
		}
		entry = decodeSessionInfo(t, answer).Roles
		t.Logf("%s: GET /v1/sessions gives %s the roles %v, GET /v1/registry/%s %v", when, holder, row.Roles, holder, entry)
		return row.Roles, entry
	}
	if listed, entry := rolesNamed("after the claim"); !slices.Equal(listed, []string{role}) || !slices.Equal(entry, []string{role}) {
		t.Fatalf("control: after the claim the routes give %s the roles %v and %v, want [%s] in both", holder, listed, entry, role)
	}
	claim := rig.storedClaim(t, role)

	rig.loseRoleFromCopy(t, role)
	lostAt := rig.clock.Now()
	requireDrift(t, rig.deps.registry, role, "", holder)
	if listed, entry := rolesNamed("with the claim lost from the copy"); len(listed) != 0 || len(entry) != 0 {
		t.Fatalf("with the claim lost from the copy the routes give %s the roles %v and %v, want none: the copy still holds the claim", holder, listed, entry)
	}

	due := rig.checkDue(t)
	if due > store.RoleClaimRepairBound {
		t.Fatalf("the copy's check comes due %s after the last, past the repair bound of %s", due, store.RoleClaimRepairBound)
	}
	rig.clock.Advance(due)
	repaired := rig.check(t)

	if listed, entry := rolesNamed("after the check's whole read"); !slices.Equal(listed, []string{role}) || !slices.Equal(entry, []string{role}) {
		t.Fatalf("after the check's whole read the routes give %s the roles %v and %v, want [%s] in both: the read did not put back the claim the copy lost",
			holder, listed, entry, role)
	}
	if repaired.PutBack != 1 || repaired.TookOut != 0 {
		t.Fatalf("the report of the whole read the check asked for = %+v, want one claim put back and none taken out", repaired)
	}
	if back := repaired.CompletedAt.Sub(lostAt); back > store.RoleClaimRepairBound {
		t.Fatalf("the claim the copy lost was back %s after the loss, past the repair bound of %s", back, store.RoleClaimRepairBound)
	}
	if after := rig.storedClaim(t, role); after.Revision != claim.Revision || after.RenewedAt != claim.RenewedAt {
		t.Fatalf("%s's claim moved from revision %d renewed at %d to revision %d renewed at %d: a write put it back, not the read",
			role, claim.Revision, claim.RenewedAt, after.Revision, after.RenewedAt)
	}
	t.Logf("the claim the copy lost was back %s after the loss, at claim revision %d", repaired.CompletedAt.Sub(lostAt), claim.Revision)
}

// holdApplying holds watcher's applying of what it delivers - the mutex every record it delivers
// takes before it reaches the copy, and every read it installs takes before it begins - until the
// returned release runs. The test's cleanup releases it too, so a row that fails while holding it
// leaves no watcher blocked for the rig's stop.
func holdApplying(t *testing.T, watcher *kvwatch.Watcher) (release func()) {
	t.Helper()
	field := reflect.ValueOf(watcher).Elem().FieldByName("applyMu")
	applying := (*sync.Mutex)(unsafe.Pointer(field.UnsafeAddr()))
	applying.Lock()
	var once sync.Once
	release = func() { once.Do(applying.Unlock) }
	t.Cleanup(release)
	return release
}

// loseRoleFromCopy takes a claim out of the copy only once the watcher has delivered every record
// the bucket stored before it, so the claim's own record cannot put it back before a read does.
// The row holds the role claim watcher's applying (holdApplying) while the claim route writes the
// claim: the copy then holds it from the route's own write, and the watcher still holds the record.
// Control: a removal made then is undone once the watcher applies again, with no whole read since,
// as job 139006597518's scheduled read found the claim already back and counted nothing put back.
// Then the route writes the claim again under the same hold, and loseRoleFromCopy runs: the hold
// is let go once a read of the bucket has begun, or once loseRoleFromCopy has returned without one,
// which fails the row. After it the copy names no holder for the role, and the copy's check finds
// the loss and the whole read it asks for puts the claim back and counts it once.
func TestALostRoleClaimIsNotPutBackByARecordTheWatcherStillHeld(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_lost_role_held_record"
		role   = "lost-role-held-record"
	)
	rig := newGrantGuardRig(t)
	rig.register(t, holder, holdingProcess)
	guard, roleCopy, watcher := roleClaimCopy(t, rig.deps.registry)
	inCopy := func() string {
		guard.RLock()
		defer guard.RUnlock()
		named, _ := roleCopy.Get(role)
		return named
	}
	// claimHeld has the route write holder's claim while the watcher holds what it delivers, and
	// returns the claim as the bucket holds it and the hold's release.
	claimHeld := func(when string) (store.RoleClaim, func()) {
		t.Helper()
		release := holdApplying(t, watcher)
		if recorder := rig.claim(t, holder, role, holdingProcess); recorder.Code != http.StatusOK {
			t.Fatalf("%s: the claim of %s: status %d %s, want 200", when, role, recorder.Code, recorder.Body.String())
		}
		if named := inCopy(); named != holder {
			t.Fatalf("%s: the copy names %q for %s after the claim route's write, want %s from the route's own write", when, named, role, holder)
		}
		return rig.storedClaim(t, role), release
	}

	first, release := claimHeld("control")
	completed := rig.deps.registry.RoleClaimRepair().Completed
	guard.Lock()
	roleCopy.Remove(role)
	guard.Unlock()
	release()
	testwait.Eventually(t, "control: the record the watcher held to put the removed claim back in the copy", func() bool {
		return inCopy() == holder
	})
	if now := rig.deps.registry.RoleClaimRepair().Completed; now != completed {
		t.Fatalf("control: %d whole reads completed while the removed claim came back, want none: a read put it back, not the record the watcher held", now-completed)
	}

	second, release := claimHeld("the loss")
	if second.Revision <= first.Revision {
		t.Fatalf("the second claim left %s's record at revision %d, want past %d: the watcher holds no record of it", role, second.Revision, first.Revision)
	}
	readsBefore := watcher.StreamReads()
	var returned atomic.Bool
	began := make(chan bool, 1)
	// Eventually's bound, a minute or what the binary's deadline leaves less a second, for a read
	// that must begin; the goroutine answers rather than fails, and the row reads the answer.
	bound := testwait.Bounded(t, time.Minute, time.Second)
	go func() {
		// A read reads the bucket's stream before it waits for the applying (kvwatch's watch).
		testwait.Holds(bound, testwait.Poll, func() bool { return watcher.StreamReads() > readsBefore || returned.Load() })
		began <- watcher.StreamReads() > readsBefore
		release()
	}()
	rig.loseRoleFromCopy(t, role)
	returned.Store(true)
	if !<-began {
		t.Fatalf("loseRoleFromCopy took %s out of the copy with no read of the bucket begun while the watcher held the claim's record at revision %d, which then puts the claim back before any read",
			role, second.Revision)
	}
	requireDrift(t, rig.deps.registry, role, "", holder)

	rig.clock.Advance(rig.checkDue(t))
	repaired := rig.check(t)
	if named := inCopy(); named != holder || repaired.PutBack != 1 || repaired.TookOut != 0 {
		t.Fatalf("after the check's whole read the copy names %q for %s and the read's report = %+v, want %s and one claim put back, none taken out",
			named, role, repaired, holder)
	}
	if after := rig.storedClaim(t, role); after.Revision != second.Revision {
		t.Fatalf("%s's claim moved from revision %d to %d: a write put it back, not the read", role, second.Revision, after.Revision)
	}
}
