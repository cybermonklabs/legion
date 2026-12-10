package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

const (
	// dispatchTopologyInterval is how often the server reads the deployed topology after its start
	// read: every 10 seconds, where the listener reads every 30.
	dispatchTopologyInterval = 10 * time.Second
	// dispatchTopologyReadTimeout bounds one read of every needed store, asked together.
	dispatchTopologyReadTimeout = 10 * time.Second
	// bucketStreamPrefix begins the stream behind every key-value bucket: bucket B is the stream
	// KV_B (topology.Store.Name).
	bucketStreamPrefix = "KV_"
)

// topologyStreamReader is the one call a topology read makes: the configuration a store's stream
// carries. The server's is clientStreamInfo (startup_message_bus.go), on the publisher's JetStream
// context.
type topologyStreamReader interface {
	StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error)
}

// dispatchTopologyMissing is one needed store the last complete read did not find current, and
// why: "missing" (the bus answered that it does not exist), "unreadable" (the bus refused the
// read for want of a grant) or "stale" (its version or inputs digest differs from the deployed
// one).
type dispatchTopologyMissing struct {
	Store  string `json:"store"`
	Reason string `json:"reason"`
}

// dispatchTopologyReport is /healthz's `topology` member. Version and Inputs are the deployed
// topology's, Needs this build's topology.Version, and ReadFailedAt when the last read that got no
// complete answer ended, empty after a complete one.
type dispatchTopologyReport struct {
	Version      string                    `json:"version"`
	Inputs       string                    `json:"inputs"`
	Needs        string                    `json:"needs"`
	Missing      []dispatchTopologyMissing `json:"missing"`
	ReadFailedAt string                    `json:"read_failed_at,omitempty"`
}

// dispatchTopology is the server's report of the deployed topology: the version and the inputs
// digest that the provisioning step stamps on every store (topology.VersionMetadataKey,
// topology.InputsMetadataKey), read from each store this server needs, at its start and then
// every dispatchTopologyInterval. It is the twin of the listener's report
// (cmd/listener/topology_health.go), with one difference: no part of it ever fails /healthz,
// since this server serves every route but the bus's own through a missing store, and its outbox
// holds what it owes the bus until the store is back.
//
// Only a complete read replaces the report. A read that gets no answer within its
// dispatchTopologyReadTimeout leaves the previous report and both gauges standing, and sets only
// read_failed_at. A missing or refused store is an answer, not a failed read. The most common
// version and digest pair is the deployed one; ties prefer the higher numeric version, then the
// lexically greater digest, so a read never depends on the order the answers came in. A store that
// carries another pair is stale. Comparing digests with this build's defaults would falsely report
// a deployed custom input as stale.
type dispatchTopology struct {
	mu       sync.Mutex
	stores   []string
	report   dispatchTopologyReport
	observed bool
}

func newDispatchTopology(stores []string) *dispatchTopology {
	stores = slices.Clone(stores)
	slices.Sort(stores)
	return &dispatchTopology{
		stores: slices.Compact(stores),
		report: dispatchTopologyReport{Needs: topology.Version, Missing: []dispatchTopologyMissing{}},
	}
}

// dispatchTopologyStores are the stores the server needs, by their backing streams: the
// notification stream its outbox publishes to, and the webhook redelivery bucket where redeliver
// is true, as it is where the redelivery sweep runs (webhookSweeper: a NATS client and the GitHub
// App's private key).
func dispatchTopologyStores(redeliver bool) []string {
	stores := []string{topology.Stream}
	if redeliver {
		stores = append(stores, bucketStreamPrefix+topology.WebhookRedeliveryBucket)
	}
	return stores
}

func (t *dispatchTopology) snapshot() (dispatchTopologyReport, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Published slices are immutable; readers can retain this report after the lock is released.
	return t.report, t.observed
}

func topologyVersionNumber(version string) int64 {
	number, _ := strconv.ParseInt(version, 10, 64)
	return number
}

// topologyStoreUnreadable is a read the bus refused for want of a grant. The client reports a
// refused request as bus.ErrPublishDenied, which wraps nats.ErrPermissionViolation.
func topologyStoreUnreadable(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, nats.ErrAuthorization)
}

// read asks every needed store together under one dispatchTopologyReadTimeout on clk, and reports
// whether it got a complete answer, which it publishes as the report.
func (t *dispatchTopology) read(ctx context.Context, js topologyStreamReader, clk clock.Clock) bool {
	readCtx, cancel := clk.WithTimeout(ctx, dispatchTopologyReadTimeout)
	defer cancel()
	infos := make([]*nats.StreamInfo, len(t.stores))
	errs := make([]error, len(t.stores))
	type storeRead struct {
		index int
		info  *nats.StreamInfo
		err   error
	}
	// Each request can finish after the budget ends without blocking its result sender.
	results := make(chan storeRead, len(t.stores))
	for i, store := range t.stores {
		go func() {
			info, err := js.StreamInfo(store, nats.Context(readCtx))
			results <- storeRead{index: i, info: info, err: err}
		}()
	}
	for range t.stores {
		select {
		case result := <-results:
			infos[result.index], errs[result.index] = result.info, result.err
			if result.err == nil && result.info == nil {
				errs[result.index] = errors.New("stream info returned no status")
			}
		case <-readCtx.Done():
			if ctx.Err() == nil {
				t.readFailed(clk)
			}
			return false
		}
	}
	if ctx.Err() != nil {
		return false
	}
	failed := readCtx.Err() != nil
	for _, err := range errs {
		if err != nil && !errors.Is(err, nats.ErrStreamNotFound) && !topologyStoreUnreadable(err) {
			failed = true
		}
	}
	if failed {
		t.readFailed(clk)
		return false
	}

	type stamp struct{ version, inputs string }
	counts := make(map[stamp]int)
	var deployed stamp
	for i, info := range infos {
		if info == nil || errs[i] != nil {
			continue
		}
		value := stamp{info.Config.Metadata[topology.VersionMetadataKey], info.Config.Metadata[topology.InputsMetadataKey]}
		counts[value]++
		if counts[value] > counts[deployed] || counts[value] == counts[deployed] &&
			(topologyVersionNumber(value.version) > topologyVersionNumber(deployed.version) ||
				value.version == deployed.version && value.inputs > deployed.inputs) {
			deployed = value
		}
	}
	if len(counts) == 0 {
		previous, _ := t.snapshot()
		deployed = stamp{previous.Version, previous.Inputs}
	}
	report := dispatchTopologyReport{Version: deployed.version, Inputs: deployed.inputs, Needs: topology.Version, Missing: []dispatchTopologyMissing{}}
	for i, store := range t.stores {
		reason := ""
		switch {
		case errors.Is(errs[i], nats.ErrStreamNotFound):
			reason = "missing"
		case topologyStoreUnreadable(errs[i]):
			reason = "unreadable"
		case infos[i].Config.Metadata[topology.VersionMetadataKey] != deployed.version || infos[i].Config.Metadata[topology.InputsMetadataKey] != deployed.inputs:
			reason = "stale"
		}
		if reason != "" {
			report.Missing = append(report.Missing, dispatchTopologyMissing{Store: store, Reason: reason})
		}
	}
	t.mu.Lock()
	t.report, t.observed = report, true
	t.mu.Unlock()
	return true
}

// readFailed keeps the report and stamps when the read that got no complete answer ended.
func (t *dispatchTopology) readFailed(clk clock.Clock) {
	t.mu.Lock()
	t.report.ReadFailedAt = clk.Now().UTC().Format(time.RFC3339)
	t.mu.Unlock()
}

// checkDispatchStartTopology is the server's start read. It returns an error naming the
// notification stream when the read is complete and the bus answered that the stream does not
// exist. A read with no complete answer, from a bus that is down, slow or refusing, proves no
// absence, so it returns nil and the start goes on; the observer reads again within one interval.
// main decides whether the error ends the start (startupState.readTopologyAtStart).
func checkDispatchStartTopology(ctx context.Context, clk clock.Clock, js topologyStreamReader, t *dispatchTopology) error {
	if !t.read(ctx, js, clk) {
		return nil
	}
	report, _ := t.snapshot()
	if slices.Contains(report.Missing, dispatchTopologyMissing{Store: topology.Stream, Reason: "missing"}) {
		return fmt.Errorf("the notification stream %s is missing: the bus answered that it does not exist", topology.Stream)
	}
	return nil
}

// observe reads the topology every dispatchTopologyInterval on clk until ctx ends. Its ticks fall
// on clock.Ticker's grid, and the next one is armed only once a read has returned, so reads never
// overlap: a read that takes its whole budget is followed by the next one at once.
func (t *dispatchTopology) observe(ctx context.Context, clk clock.Clock, js topologyStreamReader) {
	ticks := clock.NewTicker(clk, dispatchTopologyInterval, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			t.read(ctx, js, clk)
			ticks.Next()
		}
	}
}

// health is what /healthz reports of the topology: the report, and the stores its last complete
// read found missing, the streams in missing_streams and the buckets, by bucket name, in
// missing_buckets. A refused or stale store is in neither list, only in the report's missing. Both
// lists are never nil, so each answers [] when it names nothing, and both are sorted, since the
// report follows the sorted stores and every bucket's stream shares one prefix.
func (t *dispatchTopology) health() (streams, buckets []string, report dispatchTopologyReport) {
	report, _ = t.snapshot()
	streams, buckets = []string{}, []string{}
	for _, store := range report.Missing {
		if store.Reason != "missing" {
			continue
		}
		if bucket, ok := strings.CutPrefix(store.Store, bucketStreamPrefix); ok {
			buckets = append(buckets, bucket)
		} else {
			streams = append(streams, store.Store)
		}
	}
	return streams, buckets, report
}

func (t *dispatchTopology) registerMetrics(registry *metrics.Registry) {
	registry.NewGaugeSetFunc("envoy_topology_store_missing", "Needed topology stores that are missing, unreadable or stale in the last complete read", func() []metrics.GaugeSample {
		report, observed := t.snapshot()
		if !observed {
			return nil
		}
		samples := make([]metrics.GaugeSample, 0, len(t.stores))
		for _, store := range t.stores {
			var value int64
			if slices.ContainsFunc(report.Missing, func(missing dispatchTopologyMissing) bool { return missing.Store == store }) {
				value = 1
			}
			samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"store", store}}, Value: value})
		}
		return samples
	})
	registry.NewGaugeSetFunc("envoy_topology_version", "Numeric topology version deployed on the hub and needed by this build", func() []metrics.GaugeSample {
		report, observed := t.snapshot()
		samples := []metrics.GaugeSample{{Labels: [][2]string{{"kind", "needed"}}, Value: topologyVersionNumber(report.Needs)}}
		if observed {
			samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", "deployed"}}, Value: topologyVersionNumber(report.Version)})
		}
		return samples
	})
}
