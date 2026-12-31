package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/metrics"
)

type codegraphMetricKey struct {
	repo, engine, bucket string
	test                 bool
}

func (k codegraphMetricKey) labels() [][2]string {
	labels := [][2]string{{"repo", k.repo}, {"engine", k.engine}, {"test", strconv.FormatBool(k.test)}}
	if k.bucket != "" {
		labels = append(labels, [2]string{"bucket", k.bucket})
	}
	return labels
}

type codegraphLagSample struct {
	observed                   time.Time
	eligible, eligibilityKnown bool
	seconds                    *float64
}

type codegraphMetrics struct {
	ready  atomic.Bool
	mu     sync.Mutex
	failed map[codegraphMetricKey]bool
	lag    map[codegraphMetricKey]codegraphLagSample
}

func newCodegraphMetrics(registry *metrics.Registry) *codegraphMetrics {
	m := &codegraphMetrics{failed: make(map[codegraphMetricKey]bool), lag: make(map[codegraphMetricKey]codegraphLagSample)}
	registry.NewFloatGaugeFunc("envoy_dispatch_codegraph_admission_ready", "Whether the scheduler can submit every kind of builder Job.", func() float64 {
		if m.ready.Load() {
			return 1
		}
		return 0
	})
	registry.NewGaugeSetFunc("envoy_dispatch_codegraph_chain_failing", "Whether a CodeGraph build chain is failing.", m.failures)
	registry.NewGaugeSetFunc("envoy_dispatch_codegraph_branch_lag_seconds", "Age of the interval of default-branch changes the usable base does not cover.", func() []metrics.GaugeSample { return m.lagSamples(false) })
	registry.NewGaugeSetFunc("envoy_dispatch_codegraph_branch_lag_eligible", "Whether an active CodeGraph engine has published a base in this bucket.", func() []metrics.GaugeSample { return m.lagSamples(true) })
	return m
}

func (m *codegraphMetrics) failures() []metrics.GaugeSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	var samples []metrics.GaugeSample
	for key, failed := range m.failed {
		sample := metrics.GaugeSample{Labels: key.labels()}
		if failed {
			sample.Value = 1
		}
		samples = append(samples, sample)
	}
	return samples
}

func (m *codegraphMetrics) lagSamples(eligibility bool) []metrics.GaugeSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := time.Now().Add(-3 * codegraphsched.RepairInterval)
	var samples []metrics.GaugeSample
	for key, observation := range m.lag {
		if observation.observed.Before(cutoff) {
			delete(m.lag, key)
			continue
		}
		sample := metrics.GaugeSample{Labels: key.labels()}
		if eligibility {
			if !observation.eligibilityKnown {
				continue
			}
			if observation.eligible {
				sample.Value = 1
			}
		} else if observation.seconds != nil {
			sample.FloatValue = *observation.seconds
		} else {
			continue
		}
		samples = append(samples, sample)
	}
	return samples
}

func (b *codegraphBackend) ObserveFailures(chains []codegraphsched.ChainFailure) {
	current := make(map[codegraphMetricKey]bool, len(chains))
	for _, entry := range chains {
		chain := entry.Chain
		current[codegraphMetricKey{repo: chain.Source.Repo, engine: chain.Engine.Hash, test: chain.Source.Test}] = entry.Reason != ""
	}
	b.metrics.mu.Lock()
	b.metrics.failed = current
	b.metrics.mu.Unlock()
}

func (b *codegraphBackend) ObserveFailure(chain codegraphsched.Chain, reason string) {
	key := codegraphMetricKey{repo: chain.Source.Repo, engine: chain.Engine.Hash, test: chain.Source.Test}
	b.metrics.mu.Lock()
	defer b.metrics.mu.Unlock()
	b.metrics.failed[key] = reason != ""
}

func (b *codegraphBackend) ObserveLag(ctx context.Context, chain codegraphsched.Chain, _ string, states [2]codegraphsched.BucketState) error {
	buckets, err := b.buckets(chain.Source.Test)
	if err != nil {
		return err
	}
	var problems []error
	for i, region := range codegraphRegions {
		state := states[i]
		now := time.Now()
		key := codegraphMetricKey{repo: chain.Source.Repo, engine: chain.Engine.Hash, bucket: buckets[region], test: chain.Source.Test}
		if !state.Readable || state.IndexMissing {
			b.metrics.mu.Lock()
			delete(b.metrics.lag, key)
			b.metrics.mu.Unlock()
			if state.IndexMissing {
				problems = append(problems, fmt.Errorf("%s: UNKNOWN: regional index missing", region))
			}
			continue
		}
		published := chain.Engine.State == codegraphsched.Active && len(state.RunSequences) != 0
		observation := codegraphLagSample{
			observed: now, eligibilityKnown: !published || b.queueKnown,
			eligible: published && b.queueKnown && !b.queueLate[chain.ID],
		}
		if published && state.Newest != nil {
			duration, err := b.readLag(ctx, chain.Source, state.Newest.Commit, now)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", region, err))
			} else {
				observation.seconds = new(duration.Seconds())
			}
		}
		b.metrics.mu.Lock()
		b.metrics.lag[key] = observation
		b.metrics.mu.Unlock()
	}
	return errors.Join(problems...)
}

func (b *codegraphBackend) readLag(ctx context.Context, source codegraphsched.Source, commit string, now time.Time) (time.Duration, error) {
	owner, name, err := codegraphRepository(source.Repo)
	if err != nil {
		return 0, err
	}
	grant, err := b.airlockGrant(ctx, source.Repo)
	if err != nil {
		return 0, err
	}
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	base := "https://api.github.com/"
	if b.githubURL != "" {
		base = strings.TrimRight(b.githubURL, "/") + "/"
	}
	if grant != nil {
		behind, err := lag.NewClientWithTransport(grant.Placeholder, base, b.airlock.transport).
			Behind(brokertokens.WithGrant(read, *grant), source.Repo, source.DefaultBranch, commit, now)
		return behind, redactCodegraphRead(grant, "", err)
	}
	token, err := b.repositoryToken(read, owner, name)
	if err != nil {
		return 0, err
	}
	behind, err := lag.NewClientForURL(token, base).Behind(read, source.Repo, source.DefaultBranch, commit, now)
	return behind, redactCodegraphRead(nil, token, err)
}
