//go:build catchupload

package loadrun

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestArtifactControlsRejectDroppedSecondsHeldAnswersAndEarlyStops(t *testing.T) {
	t.Run("missing-zero-admission-second", func(t *testing.T) {
		report := Report{Parameters: Run{Duration: 2 * time.Second}, Seconds: []Second{{Index: 0}}}
		if err := report.CheckAccounting(); err == nil {
			t.Fatal("artifact accepted a missing second")
		}
	})
	t.Run("held-answer-left-out-of-p99", func(t *testing.T) {
		report := Report{Parameters: Run{Duration: time.Second}, Seconds: []Second{{Index: 0}}, Requests: Rows[Request]{held: []Request{{Outcome: "unavailable", LatencySeconds: .25}}}}
		if err := report.CheckAccounting(); err == nil {
			t.Fatal("artifact accepted a held answer missing from p99")
		}
	})
	t.Run("old-stopped-before-ready", func(t *testing.T) {
		now := time.Now()
		report := Report{Parameters: Run{Replicas: 1}, Replacements: []Replacement{{Old: 0, Successor: 1, Started: now, Ready: now.Add(time.Second), OldStopStarted: now, OldStopped: now.Add(2 * time.Second)}}}
		if err := report.CheckRollout(); err == nil {
			t.Fatal("rollout accepted an old replica stopped before readiness")
		}
	})
}

func TestPageControlsRejectUnconditionalThirdPassAndDoubleReadWhenOff(t *testing.T) {
	for _, row := range []struct {
		name   string
		single bool
		passes []PagePass
	}{
		{"third-without-short-second", false, []PagePass{{Number: 1}, {Number: 2}, {Number: 3}}},
		{"extra-pass-when-off", true, []PagePass{{Number: 1}, {Number: 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := Report{SinglePageRead: row.single, Pages: Rows[Page]{held: []Page{{Stream: "ENVOY_NOTIFICATIONS", Filter: "notifications.team.load.000001", StartSequence: 1, Passes: row.passes}}}}
			if err := report.CheckPages(); err == nil {
				t.Fatal("page control was accepted")
			}
		})
	}
}

func TestPoissonArrivalsDoNotWaitForThePriorAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var offered []time.Time
	start := time.Now()
	poisson(ctx, start, start.Add(time.Second), 1000, func(at time.Time) {
		offered = append(offered, at)
		if len(offered) == 3 {
			cancel()
		}
	})
	if len(offered) != 3 || !offered[0].After(start) || !offered[1].After(offered[0]) || !offered[2].After(offered[1]) {
		t.Fatalf("independent offered instants = %v", offered)
	}
}

func TestMetricsLabelsKeepTheServicesUnavailableReasons(t *testing.T) {
	samples, err := parseMetrics(strings.NewReader("envoy_catchup_unavailable_answers_total{reason=\"context_held\"} 3\nenvoy_catchup_unavailable_answers_total{reason=\"context_rate\"} 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 || samples[0].Labels["reason"] != "context_held" || samples[0].Value != 3 || samples[1].Labels["reason"] != "context_rate" || samples[1].Value != 4 {
		t.Fatalf("unavailable service metric samples = %+v", samples)
	}
}
