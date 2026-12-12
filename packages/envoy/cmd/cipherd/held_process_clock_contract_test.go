//go:build heldreadsprocess

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
)

// These are classifier input records, not a clock installed in a broker. The
// affected executable-process cases still run through the full external driver.
func heldContractClockSeries() ([]heldClockSample, time.Time, time.Time) {
	local := time.Now()
	database := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	samples := make([]heldClockSample, 121)
	for i := range samples {
		elapsed := time.Duration(i) * 100 * time.Millisecond
		samples[i] = heldClockSample{Sent: local.Add(elapsed - 2*time.Millisecond),
			Database: database.Add(elapsed), Returned: local.Add(elapsed + 2*time.Millisecond)}
	}
	return samples, local, database
}

func TestHeldClockClassifiesRecordedLapseCompletion(t *testing.T) {
	t.Parallel()
	samples, local, database := heldContractClockSeries()
	deadline := database.Add(6 * time.Second)
	began := local.Add(50 * time.Millisecond)
	for _, test := range []struct {
		name    string
		elapsed time.Duration
		want    string
	}{
		{"on-time-recorded-body", 6250 * time.Millisecond, "PASS"},
		{"genuinely-late-recorded-body", 7250 * time.Millisecond, "FAIL"},
		{"straddling-bound", 6950 * time.Millisecond, "UNKNOWN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			verdict, observed := heldJudgeClock(samples, "", true, began, local.Add(test.elapsed), &deadline, true)
			if verdict != test.want || observed.Began == nil || observed.Completed == nil ||
				observed.PrecisionNS != int64(time.Microsecond) || observed.RatePPM != heldClockRatePPM {
				t.Fatalf("clock verdict = %s (%+v), want %s", verdict, observed, test.want)
			}
		})
	}
	// Having much later samples in memory never changes the original H verdict.
	verdict, _ := heldJudgeClock(samples, "", true, began, local.Add(6250*time.Millisecond), &deadline, true)
	inspected, _ := heldJudgeClock(samples, "", true, began, local.Add(11250*time.Millisecond), &deadline, true)
	if verdict != "PASS" || inspected != "FAIL" {
		t.Fatal("inspection time replaced the recorded complete-body endpoint")
	}
	boundary := deadline.Add(time.Second)
	if heldClockBefore(&heldClockInterval{Lo: boundary.Add(-time.Microsecond), Hi: boundary}, boundary, true) != "UNKNOWN" ||
		heldClockBefore(&heldClockInterval{Lo: boundary, Hi: boundary.Add(time.Microsecond)}, boundary, true) != "UNKNOWN" {
		t.Fatal("a strict lapse edge was rounded into a pass or a late failure")
	}
}

func TestHeldClockRejectsMissingAmbiguousAndInvalidEvidence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"no-samples", "no-pre-start", "no-post-body", "lost-monotonic", "event-lost-monotonic", "reversed-bracket", "overlap", "clock-backward", "clock-step", "frozen-clock", "precision", "missing-clock", "wrong-server", "sample-error", "first-geometry", "next-geometry", "no-deadline"} {
		t.Run(fault, func(t *testing.T) {
			samples, local, database := heldContractClockSeries()
			began, completed := local.Add(50*time.Millisecond), local.Add(6250*time.Millisecond)
			deadline := database.Add(6 * time.Second)
			until := &deadline
			sameServer, sampleUnknown := true, ""
			switch fault {
			case "no-samples":
				samples = nil
			case "no-pre-start":
				samples = samples[1:]
			case "no-post-body":
				samples = samples[:63]
			case "lost-monotonic":
				samples[3].Sent = samples[3].Sent.UTC()
			case "event-lost-monotonic":
				completed = completed.UTC()
			case "reversed-bracket":
				samples[3].Returned = samples[3].Sent.Add(-time.Millisecond)
			case "overlap":
				samples[3].Sent = samples[2].Sent
			case "clock-backward":
				samples[3].Database = samples[2].Database.Add(-time.Microsecond)
			case "clock-step":
				for i := 3; i < len(samples); i++ {
					samples[i].Database = samples[i].Database.Add(time.Second)
				}
			case "frozen-clock":
				samples[3].Database = samples[2].Database
			case "precision":
				samples[3].Database = samples[3].Database.Add(time.Nanosecond)
			case "missing-clock":
				samples[3].Database = time.Time{}
			case "wrong-server":
				sameServer = false
			case "sample-error":
				sampleUnknown = "database clock sample did not complete"
			case "first-geometry":
				deadline = database.Add(5 * time.Second)
			case "next-geometry":
				deadline = database.Add(9 * time.Second)
			case "no-deadline":
				until = nil
			}
			verdict, observed := heldJudgeClock(samples, sampleUnknown, sameServer, began, completed, until, true)
			if verdict != "UNKNOWN" || observed.Unknown == "" {
				t.Fatalf("invalid evidence became %s instead of UNKNOWN: %+v", verdict, observed)
			}
		})
	}
}

func TestHeldClockRecordedBodySurvivesDelayedInspection(t *testing.T) {
	// Not parallel: this exercises real complete-body and PostgreSQL clock bounds;
	// unrelated test load must not consume the intentionally on-time setup window.
	serverURL := os.Getenv("LEGION_TEST_PG_DSN")
	if serverURL == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the owned database clock proof")
	}
	databaseURL := testdb.DatabaseOn(t, serverURL, "", "broker_held_clock", "sslmode=disable")
	ctx, cancel := heldContext(t)
	defer cancel()
	db, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal("cannot connect to the owned database clock fixture")
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	for _, late := range []bool{false, true} {
		name := "on-time-inspected-after-deadline"
		if late {
			name = "genuinely-late-complete-body"
		}
		t.Run(name, func(t *testing.T) {
			release, entered := make(chan struct{}), make(chan struct{})
			var once sync.Once
			open := func() { once.Do(func() { close(release) }) }
			defer open()
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				// Exercise heldSend's actual body read, including hostile JSON keys
				// that must not overwrite its private monotonic endpoint metadata.
				_, _ = w.Write([]byte(`{"state":"pending","completed_at":"2000-01-01T00:00:00Z","complete":false,"status":503}`))
			}))
			_ = server.Listener.Close()
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal("cannot bind the complete-body helper fixture")
			}
			server.Listener = listener
			server.Start()
			defer func() {
				open()
				server.Close()
			}()
			var deadline time.Time
			if db.QueryRow(ctx, `select clock_timestamp()+interval '2 seconds'`).Scan(&deadline) != nil {
				t.Fatal("cannot stage the real database clock boundary")
			}
			sampler := heldStartClock(t, ctx, databaseURL, db)
			began := time.Now()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal("cannot construct the complete-body helper request")
			}
			finished := make(chan struct{})
			answers := heldLaunch(func() heldAnswer {
				answer := heldSend(server.Client(), request)
				close(finished)
				return answer
			})
			heldReceive(t, ctx, "the complete-body helper's actual HTTP arrival", entered)
			if !late {
				open()
				heldReceive(t, ctx, "the on-time complete body before delaying inspection", finished)
			}
			heldAwait(t, ctx, "a concurrent completed PostgreSQL sample beyond the real boundary", func() bool {
				sampler.mu.Lock()
				defer sampler.mu.Unlock()
				return sampler.unknown != "" || len(sampler.samples) != 0 && sampler.samples[len(sampler.samples)-1].Database.After(deadline.Add(heldClockPrecision))
			})
			open()
			answer := heldReceive(t, ctx, "the recorded complete body after the boundary", answers)
			inspected := time.Now()
			samples, sampleUnknown := sampler.through(t, inspected)
			verdict, observed := heldJudgeClock(samples, sampleUnknown, sampler.sameServer, began, answer.At, &deadline, false)
			want := "PASS"
			if late {
				want = "FAIL"
			}
			if verdict != want || !answer.Complete || answer.Status != http.StatusOK || !heldMonotonic(answer.At) || answer.At.Before(began) {
				t.Fatalf("recorded real body verdict = %s, want %s; answer=%+v clock=%+v", verdict, want, answer, observed)
			}
			inspectionVerdict, _ := heldJudgeClock(samples, sampleUnknown, sampler.sameServer, began, inspected, &deadline, false)
			if inspectionVerdict != "FAIL" {
				t.Fatal("the inspection did not actually occur beyond the independent database clock boundary")
			}
		})
	}
}
