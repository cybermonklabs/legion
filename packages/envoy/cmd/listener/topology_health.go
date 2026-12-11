package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

type topologyMissingStore struct {
	Store  string `json:"store"`
	Reason string `json:"reason"`
}

// holdsStart reports whether s holds a listener's start: the stream of a copied bucket
// (bus.CopiedBuckets) the read found missing, but for optionalCopiedBucket's, which a listener
// serves without. awaitCopiedBuckets waits while the report holds one, and a starting /healthz
// answers 503 "waiting" for it (health). Any other missing store holds no start: the report and
// envoy_topology_store_missing still name it, a starting /healthz reads it as 200 "degraded", and
// the start goes on to that store's own open, which makes nothing: the spent-proof bucket's open
// ends the start, naming the bucket (openSpentProofBucket, bus.ErrBucketMissing).
func (s topologyMissingStore) holdsStart() bool {
	bucket, ok := strings.CutPrefix(s.Store, "KV_")
	return s.Reason == "missing" && ok && bucket != optionalCopiedBucket && slices.Contains(bus.CopiedBuckets(), bucket)
}

type listenerTopologyReport struct {
	Version      string                 `json:"version"`
	Inputs       string                 `json:"inputs"`
	Needs        string                 `json:"needs"`
	Missing      []topologyMissingStore `json:"missing"`
	ReadFailedAt string                 `json:"read_failed_at,omitempty"`
}

// listenerTopology publishes only complete reads. A timeout leaves the previous report and
// both gauges standing; only read_failed_at changes. Missing and refused stores are answers,
// not failed reads. Store names are the backing stream names topology.Store.Name declares.
//
// At startup a missing copied bucket's store waits (503), but for optionalCopiedBucket's; every
// other missing store, that one included, serves degraded and is left to its own open
// (holdsStart); present stores at an older version serve degraded.
// Once running, missing, unreadable, stale and older stores all serve degraded (200). A complete
// current read recovers the report, including when a new inputs digest has reached every store.
// The most common version/digest pair is deployed; ties prefer the higher numeric version,
// then the lexically greater digest, so a read never depends on reply or map iteration order.
// Comparing digests with this build's defaults would falsely degrade a deployed custom age.
type listenerTopology struct {
	mu       sync.Mutex
	stores   []string
	report   listenerTopologyReport
	observed bool
}

func newListenerTopology(stores []string) *listenerTopology {
	stores = slices.Clone(stores)
	slices.Sort(stores)
	return &listenerTopology{
		stores: slices.Compact(stores),
		report: listenerTopologyReport{Needs: topology.Version, Missing: []topologyMissingStore{}},
	}
}

// listenerTopologyStores includes the notification stream and each store this listener opens.
// Only the GitHub listener needs the CI store and revision stream. No listener of this build
// opens the Legion task bucket, so its retained compatibility grant adds no topology read.
func listenerTopologyStores(ci bool) []string {
	buckets := append(bus.ListenerBuckets(), bus.CopiedBuckets()...)
	buckets = append(buckets, topology.DPoPProofBucket, topology.LegionAgentBucket)
	stores := []string{bus.Stream}
	if ci {
		stores = append(stores, topology.CIRevisionsStream)
	}
	for _, row := range topology.Declared() {
		if row.Bucket != nil && slices.Contains(buckets, row.Bucket.Bucket) && (ci || row.Bucket.Bucket != bus.CIStateBucket) {
			stores = append(stores, row.Name())
		}
	}
	return stores
}

func (m *missingBuckets) topologyState() *listenerTopology {
	if m == nil {
		return nil
	}
	return m.topology
}

func (t *listenerTopology) snapshot() (listenerTopologyReport, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Published slices are immutable; readers can retain this report after the lock is released.
	return t.report, t.observed
}

func topologyVersionNumber(version string) int64 {
	number, _ := strconv.ParseInt(version, 10, 64)
	return number
}

func topologyUnreadable(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrCopiedBucketGrantBackoff) ||
		errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, nats.ErrAuthorization)
}

// read asks all streams together under one ten-second budget on clk. No partial result replaces
// a report: the missing-bucket compatibility gauge and cache gates also keep their last read.
func (t *listenerTopology) read(ctx context.Context, js streamInfoLookup, clk clock.Clock) (bucketReads, bool) {
	readCtx, cancel := clk.WithTimeout(ctx, bucketCheckTimeout)
	defer cancel()
	infos := make([]*nats.StreamInfo, len(t.stores))
	errs := make([]error, len(t.stores))
	type streamRead struct {
		index int
		info  *nats.StreamInfo
		err   error
	}
	// Each request can finish after the budget ends without blocking its result sender.
	results := make(chan streamRead, len(t.stores))
	for i, store := range t.stores {
		go func() {
			info, err := js.StreamInfo(store, nats.Context(readCtx))
			results <- streamRead{index: i, info: info, err: err}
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
				t.mu.Lock()
				t.report.ReadFailedAt = clk.Now().UTC().Format(time.RFC3339)
				t.mu.Unlock()
			}
			return bucketReads{}, false
		}
	}
	if ctx.Err() != nil {
		return bucketReads{}, false
	}
	failed := readCtx.Err() != nil
	for _, err := range errs {
		if err != nil && !errors.Is(err, nats.ErrStreamNotFound) && !topologyUnreadable(err) {
			failed = true
		}
	}
	if failed {
		t.mu.Lock()
		t.report.ReadFailedAt = clk.Now().UTC().Format(time.RFC3339)
		t.mu.Unlock()
		return bucketReads{}, false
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
	report := listenerTopologyReport{Version: deployed.version, Inputs: deployed.inputs, Needs: topology.Version, Missing: []topologyMissingStore{}}
	buckets := bucketReads{unread: map[string]error{}}
	for i, store := range t.stores {
		reason := ""
		switch {
		case errors.Is(errs[i], nats.ErrStreamNotFound):
			reason = "missing"
		case topologyUnreadable(errs[i]):
			reason = "unreadable"
		case infos[i].Config.Metadata[topology.VersionMetadataKey] != deployed.version || infos[i].Config.Metadata[topology.InputsMetadataKey] != deployed.inputs:
			reason = "stale"
		}
		if reason != "" {
			report.Missing = append(report.Missing, topologyMissingStore{Store: store, Reason: reason})
		}
		if bucket, ok := strings.CutPrefix(store, "KV_"); ok {
			switch reason {
			case "missing":
				buckets.missing = append(buckets.missing, bucket)
			case "unreadable":
				buckets.unread[bucket] = errs[i]
			default:
				buckets.present = append(buckets.present, bucket)
			}
		}
	}
	t.mu.Lock()
	t.report, t.observed = report, true
	t.mu.Unlock()
	return buckets, true
}

func (t *listenerTopology) health(answer *healthAnswer, starting bool) {
	report, observed := t.snapshot()
	if !observed {
		return
	}
	// Keep the existing bucket field beside the topology report. Only a confirmed missing
	// stream belongs here; grant refusals and stale metadata remain topology reasons.
	for _, store := range report.Missing {
		if store.Reason != "missing" {
			continue
		}
		if bucket, ok := strings.CutPrefix(store.Store, "KV_"); ok && !slices.Contains(answer.body.MissingBuckets, bucket) {
			answer.body.MissingBuckets = append(answer.body.MissingBuckets, bucket)
		}
	}
	slices.Sort(answer.body.MissingBuckets)
	if starting {
		for _, store := range report.Missing {
			if store.holdsStart() {
				answer.code = http.StatusServiceUnavailable
				answer.body.Status = listenerwire.HealthWaiting
				answer.body.Error = "listener start waits for topology store " + store.Store
				return
			}
		}
	}
	if answer.code != http.StatusOK {
		return
	}
	if len(report.Missing) > 0 || topologyVersionNumber(report.Version) < topologyVersionNumber(report.Needs) {
		carryReport(&answer.body, "topology", fmt.Errorf("deployed version %q, needed %q; missing, unreadable or stale stores: %v", report.Version, report.Needs, report.Missing))
	}
}

func (t *listenerTopology) registerMetrics(registry *metrics.Registry) {
	registry.NewGaugeSetFunc("envoy_topology_store_missing", "Needed topology stores that are missing, unreadable or stale in the last complete read", func() []metrics.GaugeSample {
		report, observed := t.snapshot()
		if !observed {
			return nil
		}
		samples := make([]metrics.GaugeSample, 0, len(t.stores))
		for _, store := range t.stores {
			var value int64
			if slices.ContainsFunc(report.Missing, func(missing topologyMissingStore) bool { return missing.Store == store }) {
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

// deployedSessionAge is the last MaxAge the session stream answered, never a desired age from
// the environment. Failed reads retain it and log once until a successful read resets the latch.
type deployedSessionAge struct {
	mu       sync.Mutex
	age      time.Duration
	observed bool
	failed   bool
}

func (a *deployedSessionAge) read(ctx context.Context, clk clock.Clock, js streamInfoLookup, logger *logging.Logger) {
	readCtx, cancel := clk.WithTimeout(ctx, bucketCheckTimeout)
	defer cancel()
	info, _, err := bus.Bounded(readCtx, nil, func() (*nats.StreamInfo, error) {
		return js.StreamInfo("KV_"+bus.SessionBucket, nats.Context(readCtx))
	})
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		err = readCtx.Err()
	}
	if err == nil && info == nil {
		err = errors.New("session stream info returned no status")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		if !a.failed {
			logger.Warn("listener could not read the deployed session bucket age; it keeps the last value", slog.String("error", err.Error()))
		}
		a.failed = true
		return
	}
	a.age, a.observed, a.failed = info.Config.MaxAge, true, false
}

func (a *deployedSessionAge) health(body *listenerwire.Health) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.observed {
		if body.SessionCache == nil {
			body.SessionCache = &listenerwire.SessionCache{}
		}
		body.SessionCache.SessionMaxAge = a.age.String()
	}
}

func (a *deployedSessionAge) start(ctx context.Context, clk clock.Clock, js streamInfoLookup, logger *logging.Logger, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticks := clock.NewTicker(clk, interval, false)
		defer ticks.Stop()
		for ; ; ticks.Next() {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
			}
			ticks.Took()
			a.read(ctx, clk, js, logger)
		}
	}()
	return done
}
