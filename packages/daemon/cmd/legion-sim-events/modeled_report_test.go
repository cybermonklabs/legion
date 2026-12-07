package main

import (
	"strings"
	"testing"
)

func modeledReport(f *fixture, positive bool) {
	f.withoutReport = false
	zero := object{"interval_start": nil, "interval_end": nil, "units_or_bound": 0}
	full := cloneObject(zero)
	reset := cloneObject(zero)
	if positive {
		full = object{"interval_start": "2026-12-06T10:00:00Z", "interval_end": "2026-12-06T11:00:00Z", "units_or_bound": 1}
		reset = object{"interval_start": "2026-12-06T09:50:00Z", "interval_end": "2026-12-06T10:50:00Z", "units_or_bound": 1}
	}
	repo := object{"budget_owner_kind": "actions_repository", "budget_owner_id": "cybermonklabs/legion", "rate_resource": "core"}
	reader := object{"budget_owner_kind": "app_installation", "budget_owner_id": "900001", "rate_resource": "core"}
	f.report["budgets"] = []any{
		object{"budget": repo, "modeled_callers": []any{"controlled-open-copy"}, "rolling_peak": full, "reset_window_peaks": []any{reset}, "rolling_peak_without_modeled": cloneObject(zero), "reset_window_peaks_without_modeled": []any{cloneObject(zero)}},
		object{"budget": reader, "modeled_callers": []any{}, "rolling_peak": cloneObject(zero), "reset_window_peaks": []any{cloneObject(zero)}, "rolling_peak_without_modeled": nil, "reset_window_peaks_without_modeled": nil},
	}
	f.report["modeled_callers"] = []any{object{"budget": repo, "caller_id": "controlled-open-copy", "measured": false, "statement": modelEnvelope, "unit": "open_copy_per_hour"}}
}
func testModeledReportRows(t *testing.T) {
	for _, positive := range []bool{false, true} {
		t.Run(map[bool]string{false: "modeled peak comparison at a zero rate", true: "modeled peak comparison at a positive rate"}[positive], func(t *testing.T) {
			rate := "0.000000"
			if positive {
				rate = "100.000000"
			}
			f := targetControl(t, modeledCaller(t, rate))
			modeledReport(f, positive)
			f.accepts()
			if positive {
				b := asObject(list(f.report["budgets"], "budgets")[0], "budget")
				b["rolling_peak_without_modeled"] = b["rolling_peak"]
				f.refuses("rolling_peak_without_modeled differs")
			}
		})
	}
	for _, row := range []struct {
		name, want string
		mutate     func(report, budget object)
	}{
		{"stream-report entry dropping the envelope statement", "statement", func(r, _ object) {
			delete(asObject(list(r["modeled_callers"], "modeled_callers")[0], "modeled caller"), "statement")
		}},
		{"stream-report entry with measured true", "measured=false", func(r, _ object) {
			asObject(list(r["modeled_callers"], "modeled_callers")[0], "modeled caller")["measured"] = true
		}},
		{"modeled caller left out of modeled_callers", "modeled_callers differs", func(_, b object) { b["modeled_callers"] = []any{} }},
		{"rolling_peak_without_modeled missing", "rolling_peak_without_modeled", func(_, b object) { delete(b, "rolling_peak_without_modeled") }},
		{"rolling_peak_without_modeled null", "without-modeled", func(_, b object) { b["rolling_peak_without_modeled"] = nil }},
		{"reset_window_peaks_without_modeled missing", "reset_window_peaks_without_modeled", func(_, b object) { delete(b, "reset_window_peaks_without_modeled") }},
		{"reset_window_peaks_without_modeled null", "without-modeled", func(_, b object) { b["reset_window_peaks_without_modeled"] = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := targetControl(t, modeledCaller(t, "100.000000"))
			modeledReport(f, true)
			row.mutate(f.report, asObject(list(f.report["budgets"], "budgets")[0], "budget"))
			f.refuses(row.want)
		})
	}
	for _, row := range []struct {
		name    string
		content any
		mutate  func(object)
	}{{"null is not zero", nil, func(p object) { p["content_creating_units"] = 0 }}, {"M is not N", 3, func(p object) { p["content_creating_units"] = 20 }}, {"content subset not extra primary", 3, func(p object) { p["charge_bound"] = 23 }}} {
		t.Run(row.name, func(t *testing.T) {
			f := targetControl(t, boundedCaller(t, row.content))
			for _, e := range f.events {
				if e["kind"] == "background_api_activity" && ep(e)["caller_id"] == "stream-fixture-caller" {
					row.mutate(ep(e))
					break
				}
			}
			f.refuses("bounded content/primary N,M differ")
		})
	}
	t.Run("capacity original API file missing", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		s := f.doc("recorded.request.json")
		asObject(s["recorded_observations"], "recorded")["reference_digest"] = strings.Repeat("a", 64)
		f.header["request_input_digest"] = f.put("recorded.request.json", s)
		f.refuses("recorded_observations reference")
	})
}
