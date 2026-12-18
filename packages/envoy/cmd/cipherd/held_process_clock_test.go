//go:build heldreadsprocess

package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// PostgreSQL clock_timestamp has microsecond representation. The integrity check
// assumes a monotone server clock with at most 1000 ppm rate error relative to
// Go's monotonic clock, and rejects observed violations. It cannot establish
// clock discipline or rule out a step and reversal hidden between samples.
// The uncertainty makes geometry stricter; it never widens the product's 1s/5s
// bounds. No offset is estimated and the observer never drives a product timer.
const (
	heldClockPrecision = time.Microsecond
	heldClockRatePPM   = 1000
	heldClockPoll      = 10 * time.Millisecond
)

type heldClockSample struct {
	Sent     time.Time `json:"sent_at"`
	Database time.Time `json:"database_at"`
	Returned time.Time `json:"returned_at"`
}

type heldClockInterval struct {
	Before heldClockSample `json:"completed_before"`
	After  heldClockSample `json:"sent_after"`
	Lo     time.Time       `json:"lo"`
	Hi     time.Time       `json:"hi"`
}

type heldClockEvidence struct {
	Samples     int                `json:"samples"`
	PrecisionNS int64              `json:"precision_ns"`
	RatePPM     int                `json:"max_rate_error_ppm"`
	SameServer  bool               `json:"same_staging_server"`
	Began       *heldClockInterval `json:"began,omitempty"`
	Completed   *heldClockInterval `json:"completed_body,omitempty"`
	Unknown     string             `json:"unknown,omitempty"`
}

type heldClockSampler struct {
	conn       *pgx.Conn
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	mu         sync.Mutex
	samples    []heldClockSample
	unknown    string
	sameServer bool
}

// Keep the connection identity private. Both connections use the exact owned
// direct URL. Matching database/address/port/postmaster identity ties this clock
// to the staging server without adding a measured request-row SQL read.
type heldClockServer struct {
	Database, Address string
	Port              int
	Started           time.Time
}

func heldClockServerAt(ctx context.Context, conn *pgx.Conn) (heldClockServer, error) {
	var server heldClockServer
	err := conn.QueryRow(ctx, `select current_database(), inet_server_addr()::text, inet_server_port(), pg_postmaster_start_time()`).
		Scan(&server.Database, &server.Address, &server.Port, &server.Started)
	return server, err
}

func heldStartClock(t *testing.T, ctx context.Context, databaseURL string, staging *pgx.Conn) *heldClockSampler {
	t.Helper()
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("UNKNOWN: cannot configure the owned database clock observer")
	}
	config.RuntimeParams["default_transaction_read_only"] = "on"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal("UNKNOWN: cannot connect the direct read-only database clock observer")
	}
	ctx, cancel := context.WithCancel(ctx)
	sampler := &heldClockSampler{conn: conn, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		<-sampler.done
		_ = conn.Close(context.Background())
	})
	stagedServer, stageErr := heldClockServerAt(ctx, staging)
	observedServer, observerErr := heldClockServerAt(ctx, conn)
	var readOnly bool
	if stageErr != nil || observerErr != nil || stagedServer.Database != observedServer.Database ||
		stagedServer.Address != observedServer.Address || stagedServer.Port != observedServer.Port ||
		!stagedServer.Started.Equal(observedServer.Started) ||
		conn.QueryRow(ctx, `select current_setting('transaction_read_only')::boolean`).Scan(&readOnly) != nil || !readOnly {
		// Close done even when setup fails, so its registered cleanup cannot hang.
		close(sampler.done)
		t.Fatal("UNKNOWN: read-only clock observer does not match the staging server")
	}
	sampler.sameServer = true
	// Complete a pre-request sample before returning; every measured began has lo.
	sampler.sample()
	go func() {
		defer close(sampler.done)
		tick := time.NewTicker(heldClockPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				sampler.sample()
			}
		}
	}()
	return sampler
}

func (sampler *heldClockSampler) sample() {
	sample := heldClockSample{Sent: time.Now()}
	err := sampler.conn.QueryRow(sampler.ctx, `select clock_timestamp()`).Scan(&sample.Database)
	sample.Returned = time.Now()
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	if err != nil {
		if sampler.ctx.Err() == nil {
			sampler.unknown = "database clock sample did not complete"
		}
		return
	}
	sampler.samples = append(sampler.samples, sample)
}

func (sampler *heldClockSampler) through(t *testing.T, completed time.Time) ([]heldClockSample, string) {
	t.Helper()
	// Sampling began before the GET, not at inspection. Wait for a sample SENT
	// after the already-recorded body endpoint H, then stop and classify that H.
	heldAwait(t, sampler.ctx, "a completed clock sample sent after the complete HTTP body", func() bool {
		sampler.mu.Lock()
		defer sampler.mu.Unlock()
		return sampler.unknown != "" || len(sampler.samples) != 0 && !sampler.samples[len(sampler.samples)-1].Sent.Before(completed)
	})
	sampler.cancel()
	<-sampler.done
	sampler.mu.Lock()
	defer sampler.mu.Unlock()
	return sampler.samples, sampler.unknown
}

func heldMonotonic(stamp time.Time) bool {
	return stamp != stamp.Round(0)
}

func heldClockDrift(span time.Duration) time.Duration {
	return span / (1_000_000 / heldClockRatePPM)
}

func heldClockSeries(samples []heldClockSample) string {
	if len(samples) < 2 {
		return "fewer than two complete database clock samples"
	}
	for i, sample := range samples {
		if !heldMonotonic(sample.Sent) || !heldMonotonic(sample.Returned) || sample.Returned.Before(sample.Sent) ||
			sample.Database.IsZero() || sample.Database.Nanosecond()%int(time.Microsecond) != 0 {
			return "database clock sample lacks ordered monotonic brackets or microsecond precision"
		}
		if i == 0 {
			continue
		}
		previous := samples[i-1]
		if sample.Sent.Before(previous.Returned) || sample.Database.Before(previous.Database) {
			return "database clock sample order is inconsistent"
		}
		// Check adjacent readings and the entire prefix, so quantization or a
		// small per-sample drift cannot accumulate into invented precision.
		for _, earlier := range []heldClockSample{previous, samples[0]} {
			minimum := sample.Sent.Sub(earlier.Returned)
			maximum := sample.Returned.Sub(earlier.Sent)
			delta := sample.Database.Sub(earlier.Database)
			if delta < minimum-heldClockDrift(minimum)-2*heldClockPrecision ||
				delta > maximum+heldClockDrift(maximum)+2*heldClockPrecision {
				return "database clock series violates its stated rate/precision assumption"
			}
		}
	}
	return ""
}

func heldClockBracket(samples []heldClockSample, at time.Time) (*heldClockInterval, string) {
	if !heldMonotonic(at) {
		return nil, "event timestamp has no Go monotonic reading"
	}
	var before, after *heldClockSample
	for i := range samples {
		sample := &samples[i]
		if !sample.Returned.After(at) {
			before = sample
		}
		if after == nil && !sample.Sent.Before(at) {
			after = sample
		}
	}
	if before == nil || after == nil {
		return nil, "event lacks a completed-before and sent-after database clock sample"
	}
	return &heldClockInterval{Before: *before, After: *after,
		Lo: before.Database.Add(-heldClockPrecision), Hi: after.Database.Add(heldClockPrecision)}, ""
}

func heldClockBefore(interval *heldClockInterval, boundary time.Time, lapse bool) string {
	if interval.Hi.Before(boundary) {
		return "PASS"
	}
	if interval.Lo.After(boundary) || !lapse && interval.Lo.Equal(boundary) {
		return "FAIL"
	}
	return "UNKNOWN"
}

func heldJudgeClock(samples []heldClockSample, sampleUnknown string, sameServer bool, began, completed time.Time, judgeUntil *time.Time, lapse bool) (string, heldClockEvidence) {
	observed := heldClockEvidence{Samples: len(samples), PrecisionNS: int64(heldClockPrecision), RatePPM: heldClockRatePPM, SameServer: sameServer}
	unknown := sampleUnknown
	if unknown == "" && !sameServer {
		unknown = "sampling clock is not tied to the staging server"
	}
	if unknown == "" && (judgeUntil == nil || judgeUntil.IsZero() || judgeUntil.Nanosecond()%int(time.Microsecond) != 0) {
		unknown = "staged judge deadline has no finite microsecond precision"
	}
	if unknown == "" {
		unknown = heldClockSeries(samples)
	}
	if unknown == "" && completed.Before(began) {
		unknown = "complete body endpoint precedes the client start"
	}
	if unknown == "" {
		observed.Began, unknown = heldClockBracket(samples, began)
	}
	if unknown == "" {
		observed.Completed, unknown = heldClockBracket(samples, completed)
	}
	if unknown != "" {
		observed.Unknown = unknown
		return "UNKNOWN", observed
	}
	boundary := *judgeUntil
	if lapse {
		boundary = boundary.Add(time.Second)
		// Conservative directions, with stricter rate/precision margins:
		// J > hi(began)+5s; J+1s < lo(began)+10s.
		if !judgeUntil.After(observed.Began.Hi.Add(5*time.Second+heldClockDrift(5*time.Second))) ||
			!boundary.Before(observed.Began.Lo.Add(10*time.Second-heldClockDrift(10*time.Second))) {
			observed.Unknown = "staged judge lapse does not prove first/next fallback geometry"
			return "UNKNOWN", observed
		}
	}
	verdict := heldClockBefore(observed.Completed, boundary, lapse)
	if verdict == "UNKNOWN" {
		observed.Unknown = "database clock interval straddles the completion bound"
	}
	return verdict, observed
}
