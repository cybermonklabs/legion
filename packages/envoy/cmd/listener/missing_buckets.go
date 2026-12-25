package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const optionalCopiedBucket = bus.KnownSessionBucket

const optionalBucketMissingLine = "listener KV bucket is missing; the listener serves without it, and its store answers no record and writes none until the bucket is there"

const missingBucketLine = "listener KV bucket is missing"

const missingBucketRepair = "make it with `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets"

const (
	bucketWaitInterval       = 2 * time.Second
	missingBucketLogInterval = 30 * time.Second
	bucketCheckTimeout       = 10 * time.Second
)

var tester9444LowCopies atomic.Bool

type missingBuckets struct {
	mu     sync.Mutex
	names  []string
	warned bool
}

func (m *missingBuckets) foundMissingAtStart() {
	m.observe(bucketReads{missing: []string{optionalCopiedBucket}})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.warned = true
}

func (m *missingBuckets) observe(reads bucketReads) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, bucket := range reads.missing {
		if !slices.Contains(m.names, bucket) {
			m.names = append(m.names, bucket)
		}
	}
	m.names = slices.DeleteFunc(m.names, func(bucket string) bool { return slices.Contains(reads.present, bucket) })
	slices.Sort(m.names)
}

func (m *missingBuckets) list() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.names)
}

func (m *missingBuckets) required() []string {
	return slices.DeleteFunc(m.list(), func(bucket string) bool { return bucket == optionalCopiedBucket })
}

func (m *missingBuckets) holdsAnyOf(buckets []string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return anyOf(buckets, m.names)
}

func (m *missingBuckets) count() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.names)
}

func anyOf(a, b []string) bool {
	return slices.ContainsFunc(a, func(bucket string) bool { return slices.Contains(b, bucket) })
}

func (m *missingBuckets) err() error {
	names := m.required()
	if len(names) == 0 {
		return nil
	}
	return &bucketsMissingError{buckets: names}
}

func missingBucketHealth(names []string) healthAnswer {
	return healthAnswer{http.StatusOK, listenerwire.Health{
		Status:         listenerwire.HealthDegraded,
		Error:          (&bucketsMissingError{buckets: names}).Error(),
		MissingBuckets: names,
	}}
}

func waitingForBuckets(names []string) healthAnswer {
	return healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
		Status:         listenerwire.HealthWaiting,
		Error:          (&bucketsMissingError{buckets: names}).Error() + "; the listener's start waits for it and serves no route until it exists",
		MissingBuckets: names,
	}}
}

type bucketsMissingError struct {
	buckets []string
}

func (e *bucketsMissingError) Error() string {
	return fmt.Sprintf("%s %s: no listener creates a bucket it copies; %s",
		map[bool]string{true: "bucket", false: "buckets"}[len(e.buckets) == 1], strings.Join(e.buckets, ", "), missingBucketRepair)
}

func listenerCopiedBuckets(ci bool) []string {
	return slices.DeleteFunc(bus.CopiedBuckets(), func(bucket string) bool { return bucket == bus.CIStateBucket && !ci })
}

func monitoredBuckets(copied []string, known *session.KnownSessions) []string {
	if !known.Unreadable() {
		return copied
	}
	return slices.DeleteFunc(slices.Clone(copied), func(bucket string) bool { return bucket == bus.KnownSessionBucket })
}

func openExisting[T any](wait func() error, open func() (T, error)) (T, error) {
	for {
		opened, err := open()
		if !errors.Is(err, bus.ErrBucketMissing) {
			return opened, err
		}
		if err := wait(); err != nil {
			var none T
			return none, err
		}
	}
}

type bucketReads struct {
	present []string
	missing []string
	unread  map[string]error
}

func (r bucketReads) err() error {
	var errs []error
	for _, bucket := range slices.Sorted(maps.Keys(r.unread)) {
		err := r.unread[bucket]
		if errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrCopiedBucketGrantBackoff) {
			continue
		}
		errs = append(errs, fmt.Errorf("read KV_%s: %w", bucket, err))
	}
	return errors.Join(errs...)
}

func readBuckets(ctx context.Context, js nats.JetStreamContext, buckets []string) bucketReads {
	errs := make([]error, len(buckets))
	var wg sync.WaitGroup
	for i, bucket := range buckets {
		wg.Go(func() {
			readCtx, cancel := context.WithTimeout(ctx, bucketCheckTimeout)
			defer cancel()
			_, errs[i] = bus.ProbeCopiedBucket(readCtx, js, bucket, func() (*nats.StreamInfo, error) {
				info, err := js.StreamInfo("KV_"+bucket, nats.Context(readCtx))
				if err == nil && bucket == bus.SessionBucket && os.Getenv(bus.StreamsOperatorMadeEnvVar) == "1" {
					tester9444LowCopies.Store(info.Config.Replicas < 3)
					if info.Config.Replicas < 3 {
						_, _ = fmt.Fprintf(os.Stderr, "tester9444: KV_%s holds %d copies, want 3\n", bucket, info.Config.Replicas)
					}
				}
				return info, err
			})
		})
	}
	wg.Wait()
	reads := bucketReads{unread: map[string]error{}}
	for i, bucket := range buckets {
		switch err := errs[i]; {
		case err == nil:
			reads.present = append(reads.present, bucket)
		case errors.Is(err, nats.ErrStreamNotFound):
			reads.missing = append(reads.missing, bucket)
		default:
			reads.unread[bucket] = err
		}
	}
	return reads
}

func checkCopiedBuckets(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, buckets []string, missing *missingBuckets) bucketReads {
	reads := readBuckets(ctx, js, buckets)
	if ctx.Err() != nil {
		return bucketReads{}
	}
	missing.observe(reads)
	missing.report(logger)
	if err := reads.err(); err != nil {
		logger.Warn("listener could not read whether its KV buckets exist; it keeps what it last read", slog.String("error", err.Error()))
	}
	return reads
}

func checkMonitoredBuckets(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, copied []string, known *session.KnownSessions, missing *missingBuckets) {
	reads := checkCopiedBuckets(ctx, logger, js, monitoredBuckets(copied, known), missing)
	if slices.Contains(reads.present, bus.KnownSessionBucket) {
		known.BucketPresent(ctx)
	}
}

func (m *missingBuckets) report(logger *logging.Logger) {
	for _, bucket := range m.required() {
		logger.Error(missingBucketLine,
			slog.String("bucket", bucket),
			slog.String("action", missingBucketRepair+"; no listener creates a bucket it copies"))
	}
	if m == nil {
		return
	}
	m.mu.Lock()
	warn := !m.warned && slices.Contains(m.names, optionalCopiedBucket)
	m.warned = m.warned || warn
	m.mu.Unlock()
	if warn {
		logger.Warn(optionalBucketMissingLine,
			slog.String("bucket", optionalCopiedBucket),
			slog.String("action", missingBucketRepair+"; no listener creates a bucket it copies"))
	}
}

func awaitCopiedBuckets(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, buckets []string, missing *missingBuckets, logEvery time.Duration) error {
	return awaitCopiedBucketsOn(ctx, logger, js, buckets, missing, logEvery, clock.Real())
}

func awaitCopiedBucketsOn(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, buckets []string, missing *missingBuckets, logEvery time.Duration, clk clock.Clock) error {
	buckets = slices.DeleteFunc(slices.Clone(buckets), func(bucket string) bool { return bucket == optionalCopiedBucket })
	var logged time.Time
	for {
		reads := readBuckets(ctx, js, buckets)
		if err := ctx.Err(); err != nil {
			return err
		}
		missing.observe(reads)
		if len(reads.missing) == 0 && len(reads.unread) == 0 {
			return nil
		}
		if now := clk.Now(); missing.count() > 0 && now.Sub(logged) >= logEvery {
			missing.report(logger)
			logged = now
		}
		if err := reads.err(); err != nil {
			logger.Warn("listener could not read whether its KV buckets exist; it asks again", slog.String("error", err.Error()))
		}
		if err := clk.Sleep(ctx, bucketWaitInterval); err != nil {
			return err
		}
	}
}
