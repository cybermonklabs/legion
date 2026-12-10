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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// dispatchTopologyBus implements only StreamInfo. Any accidental stream mutation or bucket open
// reaches the nil embedded interface and fails the test instead of silently provisioning a store.
type dispatchTopologyBus struct {
	natsgo.JetStreamContext
	mu      sync.Mutex
	infos   map[string]natsgo.StreamConfig
	errors  map[string]error
	stalled string
	entered chan context.Context
}

func (b *dispatchTopologyBus) StreamInfo(store string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	b.mu.Lock()
	config, present := b.infos[store]
	err := b.errors[store]
	stalled := b.stalled == store
	b.mu.Unlock()
	if stalled {
		var ctx context.Context
		for _, opt := range opts {
			if supplied, ok := opt.(natsgo.ContextOpt); ok {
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
		return nil, natsgo.ErrStreamNotFound
	}
	return &natsgo.StreamInfo{Config: config}, nil
}

// deploy stamps version and digest on every store the bus holds, as the provisioning step does.
func (b *dispatchTopologyBus) deploy(version, digest string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for store, config := range b.infos {
		config.Metadata = map[string]string{topology.VersionMetadataKey: version, topology.InputsMetadataKey: digest}
		b.infos[store] = config
	}
}

// dispatchTopologyRig is the server's topology report over a fake bus and a fake clock, with
// both stores the server reads where the redelivery sweep runs, current at the start.
type dispatchTopologyRig struct {
	clk      *clocktest.Fake
	bus      *dispatchTopologyBus
	topology *dispatchTopology
	metrics  *metrics.Registry
	ctx      context.Context
}

func newDispatchTopologyRig(t *testing.T) *dispatchTopologyRig {
	t.Helper()
	stores := dispatchTopologyStores(true)
	js := &dispatchTopologyBus{infos: map[string]natsgo.StreamConfig{}, errors: map[string]error{}, entered: make(chan context.Context, 1)}
	for _, store := range stores {
		js.infos[store] = natsgo.StreamConfig{Name: store}
	}
	js.deploy(topology.Version, topology.InputsDigest(topology.DefaultInputs()))
	rig := &dispatchTopologyRig{
		clk: clocktest.New(time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)), bus: js,
		topology: newDispatchTopology(stores), metrics: metrics.New(), ctx: t.Context(),
	}
	rig.topology.registerMetrics(rig.metrics)
	return rig
}

// read is one read while the server runs.
func (r *dispatchTopologyRig) read() {
	r.topology.read(r.ctx, r.bus, r.clk)
}

// start is the server's start read.
func (r *dispatchTopologyRig) start() error {
	return checkDispatchStartTopology(r.ctx, r.clk, r.bus, r.topology)
}

// monitor runs the server's reader, which reads every 10 seconds on the fake clock, until the
// test ends, and waits for its first tick to be armed.
func (r *dispatchTopologyRig) monitor(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.topology.observe(ctx, r.clk, r.bus)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the topology reader to stop", done)
	})
	r.clk.AwaitArmed(t, "the first topology interval", 1)
}

// tick moves the fake clock to the next armed read and waits for that read to end. A read arms
// its own deadline, and once it has returned the ticker arms the next tick (clock.Ticker): a read
// taken on its tick arms both 10 seconds after it, so the fake's count of arms tells the read that
// ended from the one in flight.
func (r *dispatchTopologyRig) tick(t *testing.T) {
	t.Helper()
	armed := r.clk.AwaitArmed(t, "the next topology read", 1)
	next := armed[0]
	if next.After(r.clk.Now().Add(dispatchTopologyInterval)) {
		t.Fatalf("next topology read at %s, want within %s after %s", next, dispatchTopologyInterval, r.clk.Now())
	}
	arms := r.clk.Arms()
	r.clk.Set(next)
	r.clk.AwaitArmedWhere(t, "the read's deadline, then the next tick once the read returned", func(armed []time.Time) bool {
		return r.clk.Arms() >= arms+2 && len(armed) == 1 && armed[0].Equal(next.Add(dispatchTopologyInterval))
	})
}

// dispatchTopologyHealth is the part of /healthz these tests read. The two lists stay as the body
// spells them, so a test tells [] from null or an absent member.
type dispatchTopologyHealth struct {
	OK             bool                   `json:"ok"`
	Topology       dispatchTopologyReport `json:"topology"`
	MissingStreams json.RawMessage        `json:"missing_streams"`
	MissingBuckets json.RawMessage        `json:"missing_buckets"`
}

// healthyDatabase is a database probe that always answers, so /healthz's status is what the
// topology makes of it alone.
func healthyDatabase(context.Context) (int, error) { return 1, nil }

// health is the real /healthz handler's answer over the rig's report.
func (r *dispatchTopologyRig) health(t *testing.T) (int, dispatchTopologyHealth) {
	t.Helper()
	recorder := httptest.NewRecorder()
	healthzHandler(healthyDatabase, nil, nil, nil, "", nil, nil, issuers{}, nil, r.topology).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body dispatchTopologyHealth
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /healthz: %v: %s", err, recorder.Body.String())
	}
	return recorder.Code, body
}

// requireMissingLists holds the body's missing_streams and missing_buckets to exactly streams and
// buckets, [] where a list names none.
func requireMissingLists(t *testing.T, body dispatchTopologyHealth, streams, buckets []string) {
	t.Helper()
	for _, list := range []struct {
		name string
		got  json.RawMessage
		want []string
	}{{"missing_streams", body.MissingStreams, streams}, {"missing_buckets", body.MissingBuckets, buckets}} {
		want, err := json.Marshal(append([]string{}, list.want...))
		if err != nil {
			t.Fatal(err)
		}
		if string(list.got) != string(want) {
			t.Fatalf("%s = %s, want %s", list.name, list.got, want)
		}
	}
}

func requireDispatchTopologyMissing(t *testing.T, report dispatchTopologyReport, store, reason string) {
	t.Helper()
	if !slices.Contains(report.Missing, dispatchTopologyMissing{Store: store, Reason: reason}) {
		t.Fatalf("topology missing = %+v, want %s with reason %q", report.Missing, store, reason)
	}
}

func requireDispatchTopologyMetric(t *testing.T, registry *metrics.Registry, name, label, value string) {
	t.Helper()
	text := string(registry.Text(name))
	if !strings.Contains(text, name+"{"+label+"} "+value+"\n") {
		t.Fatalf("metric does not hold %s{%s} %s:\n%s", name, label, value, text)
	}
}

// An older topology never ends the start and never fails the probe: /healthz answers 200 with
// `ok` true and names the deployed version beside the one this build needs, and so do the gauges.
func TestDispatchReportsATopologyOlderThanItNeeds(t *testing.T) {
	t.Parallel()
	r := newDispatchTopologyRig(t)
	older := strconv.FormatInt(topologyVersionNumber(topology.Version)-1, 10)
	r.bus.deploy(older, "older-inputs")
	if err := r.start(); err != nil {
		t.Fatalf("start read of an older topology: %v, want the start to go on", err)
	}
	code, body := r.health(t)
	if code != http.StatusOK || !body.OK || body.Topology.Version != older || body.Topology.Needs != topology.Version || len(body.Topology.Missing) != 0 {
		t.Fatalf("older topology /healthz = %d %+v, want 200 ok with version %s and needs %s", code, body, older, topology.Version)
	}
	requireMissingLists(t, body, nil, nil)
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="deployed"`, older)
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="needed"`, topology.Version)
}

// An apply at the same version with another input changes the reported digest within one read,
// and, reaching every store, leaves every store current and both gauges as they were.
func TestDispatchReportsTheDeployedInputsDigest(t *testing.T) {
	t.Parallel()
	r := newDispatchTopologyRig(t)
	if err := r.start(); err != nil {
		t.Fatalf("start read: %v", err)
	}
	r.monitor(t)
	before := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version"))
	digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 4 * time.Hour})
	r.bus.deploy(topology.Version, digest)
	r.tick(t)
	code, body := r.health(t)
	if code != http.StatusOK || !body.OK || body.Topology.Inputs != digest || len(body.Topology.Missing) != 0 {
		t.Fatalf("changed deployed inputs /healthz = %d %+v, want 200 ok with inputs %s", code, body, digest)
	}
	requireMissingLists(t, body, nil, nil)
	if after := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version")); after != before {
		t.Fatalf("uniform same-version inputs change altered metrics:\nbefore %s\nafter %s", before, after)
	}
}

// dispatchTopologyRow is one row of the state table of INFRA-7052's s-topology: the state before
// (a start, or a running server after a read of before) and the event, and the reason /healthz and
// the gauge give the store after it, none for a current store.
type dispatchTopologyRow struct {
	name     string
	starting bool
	before   string
	event    string
	reason   string
}

// The twin of the listener's TestTheTopologyReportFollowsEachRead, on a fake clock and a fake bus,
// with Dispatch's two differences: every row answers /healthz 200 with `ok` true, naming the
// store in missing_streams or missing_buckets and in topology, and a notification stream the bus
// says is missing at the start ends the start, naming it. Each row runs for both stores the server
// reads; the start that finds the notification stream missing is its own subtest.
func TestDispatchTopologyReportFollowsEachRead(t *testing.T) {
	t.Parallel()
	for _, row := range []dispatchTopologyRow{
		{"starting/current", true, "", "current", ""},
		{"starting/missing", true, "", "missing", "missing"},
		{"starting/older", true, "", "older", ""},
		{"running/deleted", false, "current", "missing", "missing"},
		{"running/recreated", false, "missing", "current", ""},
		{"running/refused", false, "current", "unreadable", "unreadable"},
		{"running/timeout", false, "current", "timeout", ""},
		{"running/upgraded", false, "older", "current", ""},
		{"running/new-inputs", false, "current", "new-inputs", ""},
		{"running/stale-inputs", false, "current", "stale", "stale"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, store := range dispatchTopologyStores(true) {
				if row.starting && row.event == "missing" && store == topology.Stream {
					continue // starting/missing-notification-stream-ends-start
				}
				t.Run(store, func(t *testing.T) {
					t.Parallel()
					followDispatchTopologyRow(t, row, store)
				})
			}
		})
	}

	t.Run("starting/missing-notification-stream-ends-start", func(t *testing.T) {
		t.Parallel()
		r := newDispatchTopologyRig(t)
		delete(r.bus.infos, topology.Stream)
		if err := r.start(); err == nil || !strings.Contains(err.Error(), topology.Stream) {
			t.Fatalf("start read with no %s = %v, want an error naming it", topology.Stream, err)
		}
		// Control: a request the bus gave no answer to proves no absence, so it ends no start.
		unanswered := newDispatchTopologyRig(t)
		unanswered.bus.errors[topology.Stream] = natsgo.ErrTimeout
		if err := unanswered.start(); err != nil {
			t.Fatalf("start read whose %s request timed out = %v, want the start to go on", topology.Stream, err)
		}
	})
}

func followDispatchTopologyRow(t *testing.T, row dispatchTopologyRow, store string) {
	r := newDispatchTopologyRig(t)
	other := topology.Stream
	if store == topology.Stream {
		other = bucketStreamPrefix + topology.WebhookRedeliveryBucket
	}
	current := r.bus.infos[store]
	oldVersion := strconv.FormatInt(topologyVersionNumber(topology.Version)-1, 10)
	defaultDigest := topology.InputsDigest(topology.DefaultInputs())
	digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 4 * time.Hour})
	// The server reads two stores, so the one that keeps the old digest ties the other, and the tie
	// goes to the lexically greater digest: the row's new digest must be that one.
	if digest <= defaultDigest {
		t.Fatalf("the new inputs digest %s is not above the default %s, so the stale row would read the other store as stale", digest, defaultDigest)
	}
	apply := func(event string) {
		r.bus.mu.Lock()
		delete(r.bus.errors, store)
		r.bus.stalled = ""
		r.bus.infos[store] = current
		r.bus.mu.Unlock()
		switch event {
		case "older":
			r.bus.deploy(oldVersion, "old-inputs")
		case "current":
			r.bus.deploy(topology.Version, defaultDigest)
		case "new-inputs", "stale":
			r.bus.deploy(topology.Version, digest)
		}
		r.bus.mu.Lock()
		defer r.bus.mu.Unlock()
		switch event {
		case "missing":
			delete(r.bus.infos, store)
		case "unreadable":
			r.bus.errors[store] = fmt.Errorf("stream info refused: %w: %w", bus.ErrPublishDenied, natsgo.ErrPermissionViolation)
		case "timeout":
			r.bus.stalled = store
		case "stale":
			r.bus.infos[store] = current
		}
	}

	var previous dispatchTopologyReport
	var metricsBefore string
	if row.starting {
		apply(row.event)
		if err := r.start(); err != nil {
			t.Fatalf("start read after %s: %v, want the start to go on", row.event, err)
		}
	} else {
		apply(row.before)
		r.read()
		previous, _ = r.topology.snapshot()
		metricsBefore = string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version"))
		r.monitor(t)
		apply(row.event)
		if row.event == "timeout" {
			tickAt := r.clk.Now().Add(dispatchTopologyInterval)
			r.clk.Set(tickAt)
			readCtx := testwait.Receive(t, "the stalled topology request", r.bus.entered)
			if readCtx == nil {
				t.Fatal("topology StreamInfo request has no context")
			}
			armed := r.clk.AwaitArmed(t, "the topology read deadline", 1)
			if !armed[0].Equal(tickAt.Add(dispatchTopologyReadTimeout)) {
				t.Fatalf("read deadline = %v, want %s", armed, tickAt.Add(dispatchTopologyReadTimeout))
			}
			r.clk.Set(armed[0])
			testwait.Receive(t, "the topology request context to end at its fake deadline", readCtx.Done())
			// The read took its whole budget, so the next tick fell due as it ended: the ticker
			// hands it at once (clock.Ticker.Next), and that read stalls too. Its request proves the
			// timed-out read returned.
			if next := testwait.Receive(t, "the next tick's stalled topology request", r.bus.entered); next == nil {
				t.Fatal("topology StreamInfo request has no context")
			}
			r.clk.AwaitArmedWhere(t, "the next read's deadline, one interval after the timed-out one", func(armed []time.Time) bool {
				return len(armed) == 1 && armed[0].Equal(tickAt.Add(dispatchTopologyInterval+dispatchTopologyReadTimeout))
			})
		} else {
			r.tick(t)
		}
	}

	code, body := r.health(t)
	if code != http.StatusOK || !body.OK {
		t.Fatalf("/healthz = %d %+v, want 200 ok: no topology field fails Dispatch's probe", code, body)
	}
	streams, buckets := []string{}, []string{}
	if row.reason == "missing" {
		if bucket, ok := strings.CutPrefix(store, bucketStreamPrefix); ok {
			buckets = []string{bucket}
		} else {
			streams = []string{store}
		}
	}
	requireMissingLists(t, body, streams, buckets)
	missingValue := "0"
	if row.reason != "" {
		requireDispatchTopologyMissing(t, body.Topology, store, row.reason)
		if len(body.Topology.Missing) != 1 {
			t.Fatalf("topology missing = %+v, want %s alone", body.Topology.Missing, store)
		}
		missingValue = "1"
	} else if len(body.Topology.Missing) != 0 {
		t.Fatalf("topology missing = %+v, want []", body.Topology.Missing)
	}
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, missingValue)
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+other+`"`, "0")
	wantVersion, wantInputs := topology.Version, defaultDigest
	switch row.event {
	case "older":
		wantVersion, wantInputs = oldVersion, "old-inputs"
	case "new-inputs", "stale":
		wantInputs = digest
	}
	if body.Topology.Version != wantVersion || body.Topology.Inputs != wantInputs || body.Topology.Needs != topology.Version {
		t.Fatalf("topology = %+v, want deployed %s at %s, needed %s", body.Topology, wantVersion, wantInputs, topology.Version)
	}
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="deployed"`, wantVersion)
	requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_version", `kind="needed"`, topology.Version)
	if row.event == "timeout" {
		if body.Topology.ReadFailedAt != r.clk.Now().UTC().Format(time.RFC3339) {
			t.Fatalf("read_failed_at = %q, want %s", body.Topology.ReadFailedAt, r.clk.Now())
		}
		body.Topology.ReadFailedAt = ""
		if !reflect.DeepEqual(body.Topology, previous) {
			t.Fatalf("timeout replaced report: before %+v, after %+v", previous, body.Topology)
		}
	} else if body.Topology.ReadFailedAt != "" {
		t.Fatalf("complete read has read_failed_at = %q", body.Topology.ReadFailedAt)
	}
	if row.event == "timeout" || row.event == "new-inputs" {
		if after := string(r.metrics.Text("envoy_topology_store_missing", "envoy_topology_version")); after != metricsBefore {
			t.Fatalf("metrics changed:\nbefore %s\nafter %s", metricsBefore, after)
		}
	}
	if row.event == "stale" || row.event == "unreadable" || row.event == "timeout" {
		apply("new-inputs")
		r.tick(t)
		code, recovered := r.health(t)
		if code != http.StatusOK || !recovered.OK || recovered.Topology.Inputs != digest || recovered.Topology.ReadFailedAt != "" || len(recovered.Topology.Missing) != 0 {
			t.Fatalf("fixed store did not recover at the next read: %d %+v", code, recovered)
		}
		requireMissingLists(t, recovered, nil, nil)
		requireDispatchTopologyMetric(t, r.metrics, "envoy_topology_store_missing", `store="`+store+`"`, "0")
	}
}
