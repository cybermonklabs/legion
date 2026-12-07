package main

import "testing"

func performanceControl(t *testing.T) *fixture {
	f := fixtureOf(t, "simulated")
	f.header["run_purpose"] = "settings_reading"
	f.header["api_projection"] = "not_requested"
	f.header["arrival_multiplicity"] = "one"
	f.header["validation_ref"] = []any{f.header["run_identity"]}
	for _, k := range []string{"request_input_digest", "background_manifest_digest", "resource_limit_manifest_digest", "traces_workload_head"} {
		f.header[k] = nil
	}
	m := f.doc("inputs/manifest.json")
	m["target"] = m["n"]
	m["remainder"] = []any{}
	for _, x := range list(m["sources"], "sources") {
		asObject(x, "source")["copies"] = 1
	}
	f.header["arrival_manifest_digest"] = f.put("inputs/manifest.json", m)
	f.dropKinds("request_started", "response_received", "background_api_activity")
	f.report["budgets"] = []any{}
	f.report["modeled_callers"] = []any{}
	kept := []any{}
	for _, x := range list(f.report["groups"], "groups") {
		g := asObject(x, "group")
		if g["name"] != "api" {
			kept = append(kept, g)
		}
	}
	f.report["groups"] = kept
	return f
}
func testPerformanceRows(t *testing.T) {
	t.Run("not_requested makes no API claim", func(t *testing.T) {
		f := performanceControl(t)
		r := f.accepts()
		if r["api_projection"] != "not_requested" || len(list(r["budgets"], "budgets")) != 0 {
			t.Fatalf("performance result made API claim: %v", r)
		}
	})
	t.Run("not_requested still rejects runner fault", func(t *testing.T) {
		f := performanceControl(t)
		ep(f.event("job_started", 0))["pool_id"] = "missing"
		f.refuses("undeclared pool")
	})
	t.Run("not_requested report cannot claim zero budget", func(t *testing.T) {
		f := performanceControl(t)
		f.report["budgets"] = []any{object{"raw_requests": 0, "verdict": "pass"}}
		f.refuses("not_requested report makes API")
	})
	t.Run("not_requested report cannot assert an API-budget pass", func(t *testing.T) {
		f := performanceControl(t)
		f.report["groups"] = append(list(f.report["groups"], "groups"), object{"name": "api", "rows": []any{}, "verdict": "pass"})
		f.refuses("not_requested report asserts API-budget pass")
	})
	t.Run("performance population cannot replace capacity artifact", func(t *testing.T) {
		f := performanceControl(t)
		f.header["run_purpose"] = "capacity"
		f.header["validation_ref"] = nil
		f.refuses("capacity purpose requires full")
	})
}
