package main

import (
	"encoding/json"
	"testing"
)

// reportPeak is the stream report's first budget's peak member.
func reportPeak(f *fixture, member string) object {
	b := asObject(list(f.report["budgets"], "report budgets")[0], "report budget")
	if member == "reset_window_peaks" {
		return asObject(list(b[member], member)[0], member)
	}
	return asObject(b[member], member)
}

func testPeakIntervalRows(t *testing.T) {
	t.Run("rolling peak interval moved off the peak", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		p := reportPeak(f, "rolling_peak")
		p["interval_start"], p["interval_end"] = "2026-12-06T10:10:00Z", "2026-12-06T11:10:00Z"
		f.refuses("rolling_peak interval [2026-12-06T10:10:00Z, 2026-12-06T11:10:00Z) holds 0, not the independent peak 5")
	})
	t.Run("reset window interval moved off its window", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		p := reportPeak(f, "reset_window_peaks")
		p["interval_start"], p["interval_end"] = "2026-12-06T10:50:00Z", "2026-12-06T11:50:00Z"
		f.refuses("reset_window_peaks interval [2026-12-06T10:50:00Z, 2026-12-06T11:50:00Z) holds 0, not the independent peak 5")
	})
	t.Run("peak interval that is no 60-minute window", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		p := reportPeak(f, "rolling_peak")
		p["interval_end"] = "2026-12-06T10:32:12Z"
		f.refuses("is not a 60-minute window")
	})
}

// testNestedRows holds the nested producer objects to their types and meaning, each mutation
// recomputing the digest that names the file, so the refusal is the nested member's own.
func testNestedRows(t *testing.T) {
	runner := func(f *fixture, mutate func(pool object, p object)) {
		f.policy("runner-policy.json", "runner_policy_digest", func(p object) { mutate(asObject(list(p["pools"], "pools")[0], "pool"), p) })
	}
	rows := []struct {
		name, want string
		mutate     func(*fixture)
	}{
		{"runner pool taking a label it does not declare", "takes a label or repository it does not declare", func(f *fixture) {
			runner(f, func(pool, _ object) {
				pool["decisions"] = append(list(pool["decisions"], "decisions"), object{"label": "unlisted-label", "repository": "cybermonklabs/oh-my-pi"})
			})
		}},
		{"runner pool covered occupancy without its span", "covered occupancy of cybermonklabs/oh-my-pi lacks its span", func(f *fixture) {
			runner(f, func(pool, _ object) {
				asObject(list(pool["competing_occupancy"], "occupancy")[0], "occupancy")["from"] = nil
			})
		}},
		{"runner policy complete despite a gap", "runner policy status complete, but its gaps and parts make it incomplete", func(f *fixture) {
			runner(f, func(_, p object) {
				p["incomplete"] = []any{object{"reason": "controlled gap", "repository": "cybermonklabs/legion", "subject": "runner pool"}}
			})
		}},
		{"runner policy assignment order changed", "assignment order is not ready time, then job identity", func(f *fixture) {
			runner(f, func(_, p object) { p["assignment_order"] = []any{"job_identity", "ready_time"} })
		}},
		{"cancellation policy naming one trace digest without the other", "names one trace digest without the other", func(f *fixture) {
			f.cancellation(func(p object) { p["trace_bindings_digest"] = nil })
		}},
		{"binding clock anchor with no positive resolution", "clock_anchor gap negative or resolution not positive", func(f *fixture) {
			f.retrace(func(ti *traceInputs) {
				asObject(asObject(jobsOf(ti.bindings)[0], "binding")["clock_anchor"], "anchor")["utc_resolution_ns"] = "0"
			})
		}},
		{"binding start source of no known kind", "is neither job_context nor inventory", func(f *fixture) {
			f.retrace(func(ti *traceInputs) {
				asObject(jobsOf(ti.bindings)[0], "binding")["job_started_at_source"] = "guessed"
			})
		}},
		{"binding anchor basis without its clock anchor", "anchor basis with no clock_anchor", func(f *fixture) {
			f.retrace(func(ti *traceInputs) { asObject(jobsOf(ti.bindings)[0], "binding")["clock_anchor"] = nil })
		}},
		{"reference anchor differing from its binding's clock anchor", "reference anchor differs from its binding's clock_anchor", func(f *fixture) {
			f.retrace(func(ti *traceInputs) {
				anchor := asObject(asObject(jobsOf(ti.bindings)[0], "binding")["clock_anchor"], "anchor")
				anchor["mono_ns"], anchor["offset_origin_mono_ns"] = "10000000001", "10000000001"
			})
		}},
		{"workflow source template naming another run", "source_run_template names another run/attempt", func(f *fixture) {
			asObject(ep(f.event("workflow_created", 0))["source_run_template"], "template")["run_id"] = "81009"
		}},
		{"attempt source naming another attempt", "source_attempt names another run/attempt", func(f *fixture) {
			asObject(ep(f.event("attempt_started", 0))["source_attempt"], "source attempt")["run_attempt"] = json.Number("2")
		}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			r.mutate(f)
			f.refuses(r.want)
		})
	}
}
