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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// topologyStatusBus implements only StreamInfo. Any accidental stream mutation or bucket open
// reaches the nil embedded interface and fails the test instead of silently provisioning a store.
type topologyStatusBus struct {
	nats.JetStreamContext
	mu      sync.Mutex
	infos   map[string]nats.StreamConfig
	errors  map[string]error
	calls   map[string]int
	stalled string
	entered chan context.Context
}

func (b *topologyStatusBus) StreamInfo(store string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	b.mu.Lock()
	b.calls[store]++
	config, present := b.infos[store]
	err := b.errors[store]
	stalled := b.stalled == store
	b.mu.Unlock()
	if stalled {
		var ctx context.Context
		for _, opt := range opts {
			if supplied, ok := opt.(nats.ContextOpt); ok {
				ctx = supplied.Context
			}
		}
		b.entered <- ctx
		if ctx == nil {
			return nil, errors.New("StreamInfo has no context")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nats.ErrStreamNotFound
	}
	return &nats.StreamInfo{Config: config}, nil
}

func (b *topologyStatusBus) deploy(version, digest string, age time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for store, config := range b.infos {
		config.Metadata = map[string]string{topology.VersionMetadataKey: version, topology.InputsMetadataKey: digest}
		if store == "KV_"+bus.SessionBucket {
			config.MaxAge = age
		}
		b.infos[store] = config
	}
}

func (b *topologyStatusBus) count(store string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[store]
}

type topologyHealthRig struct {
	clk     *clocktest.Fake
	bus     *topologyStatusBus
	missing *missingBuckets
	logger  *logging.Logger
	metrics *metrics.Registry
	logs    *cmdtest.LockedBuffer
	ctx     context.Context
}

func newTopologyHealthRig(t *testing.T) *topologyHealthRig {
	t.Helper()
	stores := []string{bus.Stream, "KV_" + bus.SessionBucket, "KV_" + bus.InterestBucket, "KV_" + bus.KnownSessionBucket, "KV_" + bus.DPoPProofBucket}
	js := &topologyStatusBus{
		infos: map[string]nats.StreamConfig{}, errors: map[string]error{}, calls: map[string]int{}, entered: make(chan context.Context, 1),
	}
	for _, store := range stores {
		js.infos[store] = nats.StreamConfig{Name: store}
	}
	js.deploy(topology.Version, topology.InputsDigest(topology.DefaultInputs()), 2*time.Hour)
	logs := &cmdtest.LockedBuffer{}
	rig := &topologyHealthRig{
		clk: clocktest.New(time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)), bus: js,
		missing: &missingBuckets{topology: newListenerTopology(stores), sessionAge: &deployedSessionAge{}},
		logger:  logging.NewWithWriter("topology-test", logs), metrics: metrics.New(), logs: logs, ctx: t.Context(),
	}
	rig.missing.topology.registerMetrics(rig.metrics)
	return rig
}

func (r *topologyHealthRig) read() {
	checkCopiedBucketsOn(r.ctx, r.logger, r.bus, nil, r.missing, r.clk)
}

// monitor uses the production monitor's clock-driven cadence. Seeing the next tick armed proves
// that the preceding probe and every concurrent StreamInfo request have finished.
func (r *topologyHealthRig) monitor(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, r.clk, r.logger, func() error {
			checkCopiedBucketsOn(ctx, r.logger, r.bus, nil, r.missing, r.clk)
			return nil
		},
			func(error) bool { return false }, func() bool { return true }, func() error { return nil },
			func() { t.Error("topology observation must not terminate the listener") }, missingBucketLogInterval, 3)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "topology monitor to stop", done)
	})
	r.clk.AwaitArmed(t, "the first topology interval", 1)
}

func (r *topologyHealthRig) tick(t *testing.T) {
	t.Helper()
	armed := r.clk.AwaitArmed(t, "the next topology interval", 1)
	if armed[0].After(r.clk.Now().Add(30 * time.Second)) {
		t.Fatalf("next topology read at %s, want within 30s after %s", armed[0], r.clk.Now())
	}
	next := armed[0]
	r.clk.Set(next)
	testwait.Until(t, "the completed topology read to arm its next interval", func() (string, bool) {
		armed := r.clk.Armed()
		return fmt.Sprint(armed), len(armed) == 1 && armed[0].Equal(next.Add(30*time.Second))
	})
}

type topologyHealthJSON struct {
	Status        string                 `json:"status"`
	Missing       []string               `json:"missing_buckets"`
	Topology      listenerTopologyReport `json:"topology"`
	SessionMaxAge string                 `json:"session_max_age"`
}

func (r *topologyHealthRig) health(t *testing.T, starting bool) (int, topologyHealthJSON) {
	t.Helper()
	recorder := httptest.NewRecorder()
	if starting {
		var deps atomic.Pointer[listenerDeps]
		healthzHandler(&deps, r.missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	} else {
		answer := healthAnswer{http.StatusOK, listenerwire.Health{Status: listenerwire.HealthHealthy}}
		r.missing.topology.health(&answer, false)
		r.missing.sessionAge.health(&answer.body)
		writeHealth(recorder, answer, nil, r.missing.topology)
	}
	var body topologyHealthJSON
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /healthz: %v: %s", err, recorder.Body.String())
	}
	return recorder.Code, body
}

// startWaits runs the start's wait (awaitCopiedBucketsOn) on the rig's bus and tracker, and
// reports whether it waits, its next read armed bucketWaitInterval on, rather than return. Its
// read is the report's read of every store, so it waits exactly while that report holds a store
// that holds a start (topologyMissingStore.holdsStart). A wait that returns an error fails the test,
// and a wait that waits is ended before startWaits returns.
func (r *topologyHealthRig) startWaits(t *testing.T) bool {
	t.Helper()
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBucketsOn(ctx, r.logger, r.bus, listenerCopiedBuckets(false), r.missing, r.clk)
	}()
	var err error
	outcome := testwait.Until(t, "the start's wait to return or to wait", func() (string, bool) {
		select {
		case err = <-done:
			return "returned", true
		default:
		}
		next := r.clk.Now().Add(bucketWaitInterval)
		if slices.ContainsFunc(r.clk.Armed(), next.Equal) {
			return "waiting", true
		}
		return "", false
	})
	if outcome == "returned" {
		if err != nil {
			t.Fatalf("the start's wait: %v", err)
		}
		return false
	}
	stop()
	testwait.Receive(t, "the start's wait to end with its context", done)
	return true
}

func requireTopologyMissing(t *testing.T, report listenerTopologyReport, store, reason string) {
	t.Helper()
	if !slices.Contains(report.Missing, topologyMissingStore{Store: store, Reason: reason}) {
		t.Fatalf("topology missing = %+v, want %s with reason %q", report.Missing, store, reason)
	}
}

func requireTopologyMetric(t *testing.T, registry *metrics.Registry, name, label, value string) {
	t.Helper()
	text := string(registry.Text(name))
	if !strings.Contains(text, name+"{"+label+"} "+value+"\n") {
		t.Fatalf("metric does not hold %s{%s} %s:\n%s", name, label, value, text)
	}
}

// A needed store missing at the start holds it: the start's wait reads again every
// bucketWaitInterval, /healthz answers 503 "waiting" naming the store in the topology report and
// its bucket in missing_buckets, envoy_topology_store_missing reads 1 for it, the wait logs
// missingBucketLine, and the self-health monitor's error names it. The known-session store, the
// one a listener serves without (optionalCopiedBucket), holds no start: missing beside the needed
// store, the wait's read names it on the report, in missing_buckets and on the gauge too, and the
// wait logs it at no level, since the store's open after the wait logs the start's one WARN for it
// (session.OpenKnownSessions). Missing alone, /healthz answers 200 "degraded" naming it, it fails
// no tick, and two ticks log it once at WARN (optionalBucketMissingLine), as a tracker with no
// report does, and never as missingBucketLine. Once provisioning makes either store again, the
// next read clears its report and its gauge. The tracker carries a topology report, as main's
// does, and the bus answers StreamInfo alone, so the listener makes no stream or bucket on the
// way.
func TestTheListenerReportsAMissingStoreOnHealthzAndInAMetric(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	required, optional := "KV_"+bus.InterestBucket, "KV_"+bus.KnownSessionBucket
	both := []string{bus.InterestBucket, bus.KnownSessionBucket}
	config, knownConfig := r.bus.infos[required], r.bus.infos[optional]
	delete(r.bus.infos, required)
	delete(r.bus.infos, optional)
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBucketsOn(ctx, r.logger, r.bus, listenerCopiedBuckets(false), r.missing, r.clk)
	}()
	t.Cleanup(stop)
	testwait.Until(t, "startup to wait for the missing interest store", func() (string, bool) {
		armed := r.clk.Armed()
		return fmt.Sprint(armed), len(armed) == 1 && armed[0].Equal(r.clk.Now().Add(bucketWaitInterval))
	})
	code, body := r.health(t, true)
	if code != http.StatusServiceUnavailable || body.Status != "waiting" || !slices.Equal(body.Missing, both) {
		t.Fatalf("starting /healthz = %d %+v, want 503 waiting for %s, naming %v", code, body, bus.InterestBucket, both)
	}
	for _, store := range []string{required, optional} {
		requireTopologyMissing(t, body.Topology, store, "missing")
		requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, "1")
	}
	if names := r.missing.list(); !slices.Equal(names, both) {
		t.Fatalf("missing during the wait = %v, want %v", names, both)
	}
	if n := countLogLines(r.logs.String(), "ERROR", missingBucketLine); n == 0 {
		t.Fatalf("the wait over the missing %s logged no ERROR %q:\n%s", required, missingBucketLine, r.logs.String())
	}
	var missingErr *bucketsMissingError
	if err := r.missing.err(); !errors.As(err, &missingErr) || !slices.Equal(missingErr.buckets, []string{bus.InterestBucket}) {
		t.Fatalf("self-health error with %s missing = %v, want it named", required, err)
	}
	select {
	case err := <-done:
		t.Fatalf("startup ended while %s was missing: %v", required, err)
	default:
	}
	r.bus.mu.Lock()
	r.bus.infos[required] = config
	r.bus.infos[optional] = knownConfig
	r.bus.mu.Unlock()
	r.clk.Set(r.clk.Now().Add(bucketWaitInterval))
	if err := testwait.Receive(t, "startup after the missing stores were provisioned", done); err != nil {
		t.Fatalf("startup after provisioning: %v", err)
	}
	if n := countLogLines(r.logs.String(), "WARN", optionalBucketMissingLine); n != 0 {
		t.Fatalf("the wait with %s missing beside %s logged %d WARN %q, want none: the known-session store's open logs the start's WARN:\n%s", optional, required, n, optionalBucketMissingLine, r.logs.String())
	}
	_, body = r.health(t, true)
	if len(body.Topology.Missing) != 0 || len(body.Missing) != 0 {
		t.Fatalf("provisioned stores remain missing: %+v", body)
	}
	for _, store := range []string{required, optional} {
		requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, "0")
	}
	if err := r.missing.err(); err != nil {
		t.Fatalf("self-health error after %s was provisioned = %v, want none", required, err)
	}

	r.bus.mu.Lock()
	delete(r.bus.infos, optional)
	r.bus.mu.Unlock()
	since := len(r.logs.String())
	started := make(chan error, 1)
	go func() {
		started <- awaitCopiedBucketsOn(ctx, r.logger, r.bus, listenerCopiedBuckets(false), r.missing, r.clk)
	}()
	var startErr error
	outcome := testwait.Until(t, "the start's wait to return or to wait over the missing known-session store", func() (string, bool) {
		select {
		case startErr = <-started:
			return "returned", true
		default:
		}
		if armed := r.clk.Armed(); len(armed) == 1 && armed[0].Equal(r.clk.Now().Add(bucketWaitInterval)) {
			return "waiting", true
		}
		return "", false
	})
	if outcome != "returned" || startErr != nil {
		t.Fatalf("the start with %s missing is %s (error %v), want it to go on: a listener serves without that store", optional, outcome, startErr)
	}
	code, body = r.health(t, true)
	if code != http.StatusOK || body.Status != "degraded" || !slices.Equal(body.Missing, []string{bus.KnownSessionBucket}) {
		t.Fatalf("starting /healthz with %s missing = %d %+v, want 200 degraded naming %s", optional, code, body, bus.KnownSessionBucket)
	}
	requireTopologyMissing(t, body.Topology, optional, "missing")
	requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+optional+`"`, "1")
	// Two self-health ticks' reads and reports over the same missing store.
	for range 2 {
		r.read()
	}
	if err := r.missing.err(); err != nil {
		t.Fatalf("self-health error with %s missing = %v, want none: it fails no tick", optional, err)
	}
	if names := r.missing.list(); !slices.Equal(names, []string{bus.KnownSessionBucket}) {
		t.Fatalf("missing after two ticks = %v, want [%s]", names, bus.KnownSessionBucket)
	}
	logs := r.logs.String()[since:]
	for _, line := range []struct {
		level, msg string
		want       int
	}{{"ERROR", missingBucketLine, 0}, {"WARN", optionalBucketMissingLine, 1}} {
		if n := countLogLines(logs, line.level, line.msg); n != line.want {
			t.Errorf("%d %s lines %q over two ticks with %s missing, want %d", n, line.level, line.msg, optional, line.want)
		}
	}
	r.bus.mu.Lock()
	r.bus.infos[optional] = knownConfig
	r.bus.mu.Unlock()
	r.read()
	code, body = r.health(t, true)
	if code != http.StatusOK || body.Status != "starting" || len(body.Topology.Missing) != 0 || len(body.Missing) != 0 {
		t.Fatalf("starting /healthz after %s was provisioned = %d %+v, want 200 starting with nothing missing", optional, code, body)
	}
	requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+optional+`"`, "0")
}

func TestTheListenerReportsATopologyOlderThanItNeeds(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	older := strconv.FormatInt(topologyVersionNumber(topology.Version)-1, 10)
	r.bus.deploy(older, "older-inputs", 2*time.Hour)
	r.read()
	code, body := r.health(t, true)
	if code != http.StatusOK || body.Status != "degraded" || body.Topology.Version != older || body.Topology.Needs != topology.Version {
		t.Fatalf("older topology /healthz = %d %+v", code, body)
	}
	requireTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="deployed"`, older)
	requireTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="needed"`, topology.Version)
}

func TestTheListenerReportsTheDeployedInputsDigest(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	r.read()
	r.monitor(t)
	before := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version"))
	digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 4 * time.Hour})
	r.bus.deploy(topology.Version, digest, 4*time.Hour)
	r.tick(t)
	code, body := r.health(t, false)
	if code != http.StatusOK || body.Status != "healthy" || body.Topology.Inputs != digest {
		t.Fatalf("changed deployed inputs /healthz = %d %+v", code, body)
	}
	if after := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version")); after != before {
		t.Fatalf("uniform same-version inputs change altered metrics:\nbefore %s\nafter %s", before, after)
	}
}

func TestTheListenerReportsAStoreWithAStaleDigest(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	store := "KV_" + bus.KnownSessionBucket
	old := r.bus.infos[store]
	r.bus.deploy(topology.Version, "new-inputs", 4*time.Hour)
	r.bus.infos[store] = old
	r.read()
	code, body := r.health(t, false)
	if code != http.StatusOK || body.Status != "degraded" || body.Topology.Inputs != "new-inputs" || len(body.Topology.Missing) != 1 {
		t.Fatalf("stale inputs /healthz = %d %+v", code, body)
	}
	requireTopologyMissing(t, body.Topology, store, "stale")
	requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, "1")
	// A different version at the same digest is stale too.
	r.bus.mu.Lock()
	config := r.bus.infos[store]
	config.Metadata = map[string]string{topology.VersionMetadataKey: strconv.FormatInt(topologyVersionNumber(topology.Version)-1, 10), topology.InputsMetadataKey: "new-inputs"}
	r.bus.infos[store] = config
	r.bus.mu.Unlock()
	r.read()
	_, body = r.health(t, false)
	requireTopologyMissing(t, body.Topology, store, "stale")
}

func TestTheListenerReadsTheTopologyAtStartAndEachInterval(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	if err := awaitCopiedBucketsOn(r.ctx, r.logger, r.bus, listenerCopiedBuckets(false), r.missing, r.clk); err != nil {
		t.Fatalf("startup topology read: %v", err)
	}
	for _, store := range r.missing.topology.stores {
		if got := r.bus.count(store); got != 1 {
			t.Fatalf("%s startup reads = %d, want 1", store, got)
		}
	}
	r.monitor(t)
	for interval := 1; interval <= 2; interval++ {
		r.tick(t)
		for _, store := range r.missing.topology.stores {
			if got := r.bus.count(store); got != interval+1 {
				t.Fatalf("%s reads after interval %d = %d, want %d", store, interval, got, interval+1)
			}
		}
	}
}

// Each row is a row of the topology report's state table, read on the tracker main attaches, a
// fake clock and a bus that answers StreamInfo alone. A row's store is the interest bucket's,
// which a start needs; the known-session row is the one copied store a listener serves without
// (optionalCopiedBucket), and the spent-proof row a store the listener opens but does not copy
// (bus.CopiedBuckets): a start reads each of those two as 200 "degraded", and its wait goes on to
// the store's own open, while the report and the gauge name it, where a needed copied store holds
// the start at 503 "waiting" and its wait waits (startWaits).
func TestTheTopologyReportFollowsEachRead(t *testing.T) {
	t.Parallel()
	interest, known, proof := bus.InterestBucket, bus.KnownSessionBucket, bus.DPoPProofBucket
	for _, row := range []struct {
		name     string
		bucket   string
		starting bool
		before   string
		event    string
		status   string
		code     int
		reason   string
	}{
		{"starting/current", interest, true, "", "current", "starting", 200, ""},
		{"starting/missing", interest, true, "", "missing", "waiting", 503, "missing"},
		{"starting/known-sessions-missing", known, true, "", "missing", "degraded", 200, "missing"},
		{"starting/spent-proof-missing", proof, true, "", "missing", "degraded", 200, "missing"},
		{"starting/older", interest, true, "", "older", "degraded", 200, ""},
		{"running/deleted", interest, false, "current", "missing", "degraded", 200, "missing"},
		{"running/recreated", interest, false, "missing", "current", "healthy", 200, ""},
		{"running/refused", interest, false, "current", "unreadable", "degraded", 200, "unreadable"},
		{"running/timeout", interest, false, "current", "timeout", "healthy", 200, ""},
		{"running/upgraded", interest, false, "older", "current", "healthy", 200, ""},
		{"running/new-inputs", interest, false, "current", "new-inputs", "healthy", 200, ""},
		{"running/stale-inputs", interest, false, "current", "stale", "degraded", 200, "stale"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newTopologyHealthRig(t)
			store := "KV_" + row.bucket
			current := r.bus.infos[store]
			oldVersion := strconv.FormatInt(topologyVersionNumber(topology.Version)-1, 10)
			digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 4 * time.Hour})
			apply := func(event string) {
				r.bus.mu.Lock()
				delete(r.bus.errors, store)
				r.bus.stalled = ""
				r.bus.infos[store] = current
				r.bus.mu.Unlock()
				switch event {
				case "older":
					r.bus.deploy(oldVersion, "old-inputs", 2*time.Hour)
				case "current":
					r.bus.deploy(topology.Version, topology.InputsDigest(topology.DefaultInputs()), 2*time.Hour)
				case "new-inputs", "stale":
					r.bus.deploy(topology.Version, digest, 4*time.Hour)
				}
				r.bus.mu.Lock()
				defer r.bus.mu.Unlock()
				switch event {
				case "missing":
					delete(r.bus.infos, store)
				case "unreadable":
					r.bus.errors[store] = fmt.Errorf("stream info refused: %w", bus.ErrPublishDenied)
				case "timeout":
					r.bus.stalled = store
				case "stale":
					r.bus.infos[store] = current
				}
			}
			if row.before != "" {
				apply(row.before)
				r.read()
			}
			previous, _ := r.missing.topology.snapshot()
			metricsBefore := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version"))
			r.monitor(t)
			apply(row.event)
			if row.event == "timeout" {
				tickAt := r.clk.Now().Add(30 * time.Second)
				r.clk.Set(tickAt)
				readCtx := testwait.Receive(t, "the stalled topology request", r.bus.entered)
				if readCtx == nil {
					t.Fatal("topology StreamInfo request has no context")
				}
				armed := r.clk.AwaitArmed(t, "the topology read deadline", 1)
				if !armed[0].Equal(r.clk.Now().Add(10 * time.Second)) {
					t.Fatalf("read deadline = %v, want 10s", armed)
				}
				r.clk.Set(armed[0])
				testwait.Receive(t, "the topology request context to end at its fake deadline", readCtx.Done())
				testwait.Until(t, "the timed-out topology read to finish", func() (string, bool) {
					armed := r.clk.Armed()
					return fmt.Sprint(armed), len(armed) == 1 && armed[0].Equal(tickAt.Add(30*time.Second))
				})
			} else {
				r.tick(t)
			}
			code, body := r.health(t, row.starting)
			if code != row.code || body.Status != row.status {
				t.Fatalf("/healthz = %d %+v, want %d %s", code, body, row.code, row.status)
			}
			if row.reason != "" {
				requireTopologyMissing(t, body.Topology, store, row.reason)
				if row.reason == "missing" && !slices.Contains(body.Missing, row.bucket) {
					t.Fatalf("missing_buckets = %v, want %s", body.Missing, row.bucket)
				}
			} else if len(body.Topology.Missing) != 0 {
				t.Fatalf("topology missing = %+v, want []", body.Topology.Missing)
			}
			missingValue := "0"
			if row.reason != "" {
				missingValue = "1"
			}
			requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, missingValue)
			wantVersion := topology.Version
			if row.event == "older" {
				wantVersion = oldVersion
			}
			if body.Topology.Version != wantVersion || body.Topology.Needs != topology.Version {
				t.Fatalf("topology versions = %+v, want deployed %s, needed %s", body.Topology, wantVersion, topology.Version)
			}
			requireTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="deployed"`, wantVersion)
			requireTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="needed"`, topology.Version)
			if row.event == "new-inputs" || row.event == "stale" {
				if body.Topology.Inputs != digest {
					t.Fatalf("inputs = %q, want deployed digest %q", body.Topology.Inputs, digest)
				}
			}
			if row.event == "timeout" {
				if body.Topology.ReadFailedAt != r.clk.Now().UTC().Format(time.RFC3339) {
					t.Fatalf("read_failed_at = %q, want %s", body.Topology.ReadFailedAt, r.clk.Now())
				}
				body.Topology.ReadFailedAt = ""
				if !reflect.DeepEqual(body.Topology, previous) {
					t.Fatalf("timeout replaced report: before %+v, after %+v", previous, body.Topology)
				}
			}
			if row.event == "timeout" || row.event == "new-inputs" {
				if after := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version")); after != metricsBefore {
					t.Fatalf("metrics changed:\nbefore %s\nafter %s", metricsBefore, after)
				}
			} else if body.Topology.ReadFailedAt != "" {
				t.Fatalf("successful read has read_failed_at = %q", body.Topology.ReadFailedAt)
			}
			if row.starting {
				if waits := r.startWaits(t); waits != (row.status == "waiting") {
					t.Fatalf("the start's wait waits %t with /healthz %s, want it to wait only while /healthz answers waiting", waits, row.status)
				}
			}
			if row.event == "stale" || row.event == "unreadable" || row.event == "timeout" {
				apply("new-inputs")
				r.tick(t)
				code, recovered := r.health(t, false)
				if code != http.StatusOK || recovered.Status != "healthy" || recovered.Topology.Inputs != digest || recovered.Topology.ReadFailedAt != "" || len(recovered.Topology.Missing) != 0 {
					t.Fatalf("fixed store did not recover next interval: %d %+v", code, recovered)
				}
				requireTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, "0")
			}
		})
	}
}

func TestHealthShowsTheSessionAgeTheDeployedBucketHolds(t *testing.T) {
	// Not parallel: it sets ENVOY_SESSION_MAX_AGE for the whole process (t.Setenv).
	t.Setenv("ENVOY_SESSION_MAX_AGE", "99h")
	r := newTopologyHealthRig(t)
	r.bus.deploy(topology.Version, "custom-age", 7*time.Hour)
	r.missing.sessionAge.read(r.ctx, r.clk, r.bus, r.logger)
	_, body := r.health(t, true)
	if body.SessionMaxAge != "7h0m0s" {
		t.Fatalf("session_max_age = %q, want deployed 7h0m0s, not ENVOY_SESSION_MAX_AGE", body.SessionMaxAge)
	}
	if got := r.bus.count("KV_" + bus.SessionBucket); got != 1 {
		t.Fatalf("session age startup status reads = %d, want 1", got)
	}
}

func TestAChangedBucketAgeShowsWithinOneReapInterval(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	r.missing.sessionAge.read(r.ctx, r.clk, r.bus, r.logger)
	ctx, stop := context.WithCancel(r.ctx)
	done := r.missing.sessionAge.start(ctx, r.clk, r.bus, r.logger, defaultSessionReapInterval)
	t.Cleanup(func() { stop(); testwait.Receive(t, "session-age observer to stop", done) })
	armed := r.clk.AwaitArmed(t, "the next session reap interval", 1)
	r.bus.deploy(topology.Version, "raised-age", 5*time.Hour)
	r.clk.Set(armed[0])
	testwait.Until(t, "the session age to be observed at one reap interval", func() (string, bool) {
		armed := r.clk.Armed()
		return fmt.Sprint(armed), len(armed) == 1 && armed[0].Equal(r.clk.Now().Add(defaultSessionReapInterval))
	})
	_, body := r.health(t, false)
	if body.SessionMaxAge != "5h0m0s" || r.bus.count("KV_"+bus.SessionBucket) != 2 {
		t.Fatalf("one reap interval /healthz = %+v, status reads = %d, want 5h0m0s and 2 reads", body, r.bus.count("KV_"+bus.SessionBucket))
	}
}

func TestAFailedAgeReadKeepsTheLastValue(t *testing.T) {
	t.Parallel()
	r := newTopologyHealthRig(t)
	age := r.missing.sessionAge
	age.read(r.ctx, r.clk, r.bus, r.logger)
	r.bus.errors["KV_"+bus.SessionBucket] = nats.ErrTimeout
	for range 2 {
		age.read(r.ctx, r.clk, r.bus, r.logger)
	}
	_, body := r.health(t, false)
	if body.SessionMaxAge != "2h0m0s" {
		t.Fatalf("failed age read changed session_max_age to %q", body.SessionMaxAge)
	}
	const warning = "listener could not read the deployed session bucket age"
	if got := strings.Count(r.logs.String(), warning); got != 1 {
		t.Fatalf("consecutive failed reads logged %d warnings, want 1: %s", got, r.logs.String())
	}
	delete(r.bus.errors, "KV_"+bus.SessionBucket)
	r.bus.deploy(topology.Version, "new-age", 3*time.Hour)
	age.read(r.ctx, r.clk, r.bus, r.logger)
	_, body = r.health(t, false)
	if body.SessionMaxAge != "3h0m0s" {
		t.Fatalf("recovered age read reports %q, want 3h0m0s", body.SessionMaxAge)
	}
	r.bus.errors["KV_"+bus.SessionBucket] = nats.ErrPermissionViolation
	age.read(r.ctx, r.clk, r.bus, r.logger)
	if got := strings.Count(r.logs.String(), warning); got != 2 {
		t.Fatalf("failed read after recovery logged %d warnings in total, want 2: %s", got, r.logs.String())
	}
}

func TestListenerTopologyReadsOnlyStoresThisBuildUses(t *testing.T) {
	t.Parallel()
	for _, ci := range []bool{false, true} {
		stores := listenerTopologyStores(ci)
		if slices.Contains(stores, "KV_legion_tasks") {
			t.Fatalf("CI enabled %t: topology reads the retired task bucket: %v", ci, stores)
		}
		if !slices.Contains(stores, bus.Stream) || !slices.Contains(stores, "KV_"+bus.LegionAgentBucket) {
			t.Fatalf("CI enabled %t: topology omits a serving store: %v", ci, stores)
		}
		if got := slices.Contains(stores, "KV_"+bus.CIStateBucket); got != ci {
			t.Fatalf("CI enabled %t: topology stores %v include %s = %t", ci, stores, "KV_"+bus.CIStateBucket, got)
		}
		if slices.Contains(stores, topology.CIRevisionsStream) {
			t.Fatalf("CI enabled %t: topology reads %s, which no listener opens: %v", ci, topology.CIRevisionsStream, stores)
		}
	}
}
