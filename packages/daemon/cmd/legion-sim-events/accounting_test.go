package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// candidateOf turns f's captured simulated stream into a reader-only candidate-mode control: the
// workload is the stream's simulator commit, each template trace carries a proven content proof
// of its workflow file, and both policies name that workload. No simulator runs.
func candidateOf(f *fixture) {
	f.header["mode"] = "candidate"
	f.header["workload_revision"] = f.header["simulator_commit"]
	f.header["traces_workload_head"] = f.header["simulator_commit"]
	side := f.doc(f.mode + ".request.json")
	side["mode"] = "candidate"
	side["workload"] = f.header["workload_revision"]
	side["traces_workload_head"] = f.header["traces_workload_head"]
	for _, x := range list(asObject(side["templates"], "templates")["traces"], "traces") {
		c := asObject(x, "trace")
		c["content"] = object{
			"execution": c["execution_revision"], "final": f.header["workload_revision"], "status": "proven", "reason": "",
			"files": []any{object{"execution": strings.Repeat("a", 40), "final": strings.Repeat("a", 40), "path": c["workflow_path"]}},
		}
	}
	f.header["request_input_digest"] = f.put(f.mode+".request.json", side)
	f.policy("runner-policy.json", "runner_policy_digest", func(p object) { p["workload"] = f.header["workload_revision"] })
	f.policy("cancellation-policy.json", "cancellation_policy_digest", func(p object) { p["workload"] = f.header["workload_revision"] })
}

// targetControl is reader-only protocol evidence, not a simulator/exporter run or a collected
// capacity manifest. It retains the captured writer header/input shapes and raw job pages, then
// supplies the full required 9,440-source population (m=1). Exactly one source is open for one
// second. The other sources have zero-length open spans. No simulator or heavy replay runs.
func targetControl(t *testing.T, given ...object) *fixture {
	f := fixtureOf(t, "simulated")
	f.withoutReport = true
	candidateOf(f)
	f.header["arrival_multiplicity"] = "manifest"
	manifest := f.doc("inputs/manifest.json")
	sources := []any{}
	for i := range 9440 {
		sources = append(sources, object{"copies": 1, "head": strings.Repeat("1", 40), "number": 101 + i, "ready_at": "2026-12-06T10:02:00Z", "repository": "cybermonklabs/legion"})
	}
	manifest["sources"] = sources
	manifest["n"] = 9440
	manifest["target"] = 9440
	manifest["remainder"] = []any{}
	f.header["arrival_manifest_digest"] = f.put("inputs/manifest.json", manifest)
	bg := f.doc("inputs/background.json")
	callers := []any{}
	for _, c := range given {
		callers = append(callers, c)
	}
	for _, prefix := range []string{"reader-app/reading/", "reader-app/results/"} {
		r := boundedCaller(t, 0)
		r["caller_id"], r["budget_owner_kind"], r["budget_owner_id"] = prefix+"2026-12-06T10:00:00Z", "app_installation", "900001"
		r["observed_events"] = []any{}
		asObject(r["bound"], "bound")["value"] = 0
		callers = append(callers, r)
	}
	bg["callers"] = callers
	f.header["background_manifest_digest"] = f.put("inputs/background.json", bg)
	limits := f.doc("inputs/limits.json")
	readerLimit := cloneObject(asObject(list(limits["budgets"], "budgets")[0], "limit"))
	readerLimit["budget_owner_kind"], readerLimit["budget_owner_id"] = "app_installation", "900001"
	limits["budgets"] = append(list(limits["budgets"], "budgets"), readerLimit)
	f.header["resource_limit_manifest_digest"] = f.put("inputs/limits.json", limits)
	for _, file := range []struct{ name, key string }{{"runner-policy.json", "runner_policy_digest"}, {"cancellation-policy.json", "cancellation_policy_digest"}} {
		p := f.doc("inputs/" + file.name)
		p["background_digest"] = f.header["background_manifest_digest"]
		f.header[file.key] = f.put("inputs/"+file.name, p)
	}
	var events []object
	for _, e := range f.events {
		if e["kind"] == "opening_snapshot" || e["repository"] == "cybermonklabs/oh-my-pi" {
			events = append(events, e)
		}
	}
	f.events = events
	for i := range 9440 {
		id := fmt.Sprintf("cybermonklabs/legion#%d/1", 101+i)
		source := strings.TrimSuffix(id, "/1")
		at := int64(120 * time.Second)
		end := at
		if i == 0 {
			end += int64(time.Second)
		}
		f.events = append(f.events, f.newEvent("ready_arrival", at, object{"arrival_copy_id": id, "source_pr_id": source, "source_head": strings.Repeat("1", 40), "source_class": "this_project", "ready_at": "2026-12-06T10:02:00Z", "manifest_entry_id": id}), f.newEvent("queue_entered", at, object{"arrival_copy_id": id, "queue_stay_id": id + "/s1", "source_head": strings.Repeat("1", 40), "priority": "normal", "queue_settings_version": "controlled"}))
		removal := f.queueRemoval(id, "this_project", end)
		p := ep(removal)
		p["matched"] = true
		p["source_censored"] = false
		p["source_terminal_state"] = "closed"
		p["source_terminal_at"] = "2026-12-06T10:02:01Z"
		p["source_recorded_cause"] = "failed-checks"
		p["source_cause_class"] = "failed-checks"
		p["source_removal_id"] = source + "/removal/1"
		p["reentry_origin"] = "abandoned"
		p["reentry_allowed"] = false
		p["reentry_delay_ns"] = nil
		p["fit_scope"] = nil
		p["class_wait_sample_count"] = nil
		p["fallback_reason"] = nil
		f.events = append(f.events, f.newEvent("copy_outcome", end, object{"arrival_copy_id": id, "outcome": "permanently_abandoned", "outcome_at_ns": strconv.FormatInt(end, 10), "reason": "matched closed-unmerged source"}))
	}
	for _, raw := range callers {
		c := asObject(raw, "caller")
		if c["load_relation"] != "bounded" {
			continue
		}
		b := asObject(c["bound"], "bound")
		iv := asObject(b["interval"], "interval")
		f.events = append(f.events, f.newEvent("background_api_activity", 0, object{
			"caller_id": c["caller_id"], "source_manifest_digest": f.header["background_manifest_digest"],
			"point_at_ns": nil, "interval_start_ns": strconv.FormatInt(stamp(iv["start"], "start")-stamp(f.header["simulation_from"], "from"), 10),
			"interval_end_ns":   strconv.FormatInt(stamp(iv["end"], "end")-stamp(f.header["simulation_from"], "from"), 10),
			"budget_owner_kind": c["budget_owner_kind"], "budget_owner_id": c["budget_owner_id"], "rate_resource": c["rate_resource"],
			"raw_count": 0, "free_count": 0, "charged_count": 0, "graphql_points": nil, "charge_bound": b["value"],
			"content_creation": nil, "content_creating_units": c["content_creating_units"], "evidence": asObject(c["evidence_ref"], "evidence")["digest"],
		}))
	}
	boundary := cloneObject(ep(fixtureOf(t, "simulated").event("boundary_snapshot", 0)))
	f.events = append(f.events, f.newEvent("boundary_snapshot", int64(time.Hour), boundary))
	f.events[len(f.events)-1]["provenance"] = "boundary"
	sortedEvents(f)
	return f
}
func boundedCaller(t *testing.T, content any) object {
	f := fixtureOf(t, "simulated")
	c := cloneObject(asObject(list(f.doc("inputs/background.json")["callers"], "callers")[0], "caller"))
	c["content_creating_units"] = content
	return c
}
func modeledCaller(t *testing.T, rate string) object {
	c := boundedCaller(t, nil)
	c["load_relation"] = "arrival_driven"
	c["caller_id"] = "controlled-open-copy"
	c["bound"] = nil
	c["arrival_mapping"] = object{"unit": "open_copy_per_hour", "window_seconds": 600, "per_unit": rate, "content_creating_per_unit": "0.000000", "observed_units": 1, "observed_resource_units": 100, "basis": modelEnvelope, "evidence_ref": c["evidence_ref"]}
	return c
}

// unnamedCancellationCaller is an arrival-driven caller of the fixture's actions repository budget
// whose arrival_mapping unit is cancellation_policy, a caller the supplied policy does not name:
// its contribution is missing, never placed.
func unnamedCancellationCaller(t *testing.T) object {
	c := modeledCaller(t, "0.000000")
	m := asObject(c["arrival_mapping"], "mapping")
	m["unit"] = "cancellation_policy"
	for _, k := range []string{"window_seconds", "per_unit", "content_creating_per_unit", "observed_units", "observed_resource_units"} {
		m[k] = nil
	}
	return c
}

// concludes runs the built reader on f and answers its metrics. It fails f's test unless the
// reader exits with exit, the code of the run status status (3 incomplete, 4 fail), and its metrics
// state that status. A valid stream's run writes its metrics whatever its status, so a mismatch is
// an error and the caller's checks of the metrics still run; any other exit is fatal.
func (f *fixture) concludes(status string, exit int) object {
	f.t.Helper()
	out, code := f.run()
	if code != 0 && code != 3 && code != 4 {
		f.t.Fatalf("want run status %s (exit %d), exit %d\n%s", status, exit, code, out)
	}
	r := asObject(parseJSON([]byte(out), "reader metrics"), "reader metrics")
	if code != exit || r["status"] != status {
		f.t.Errorf("run status %v, exit %d; want %s, exit %d", r["status"], code, status, exit)
	}
	return r
}
func budgetMetric(t *testing.T, r object) object {
	t.Helper()
	for _, x := range list(r["budgets"], "budgets") {
		b := asObject(x, "budget")
		if asObject(b["budget"], "budget identity")["budget_owner_kind"] == "actions_repository" {
			return b
		}
	}
	t.Fatal("actions repository budget missing")
	return nil
}
func testIndependentAccountingArithmetic(t *testing.T) {
	for _, row := range []struct {
		name             string
		m                any
		content, verdict string
	}{{"explicit zero known", 0, "0", "pass"}, {"null is unknown", nil, "0", "incomplete"}, {"positive subset minute fails", 81, "81", "fail"}} {
		t.Run(row.name, func(t *testing.T) {
			c := boundedCaller(t, row.m)
			if row.m != nil && row.m.(int) > 20 {
				asObject(c["bound"], "bound")["value"] = 100
			}
			f := targetControl(t, c)
			var r object
			if row.verdict == "fail" {
				// A known content failure fails the run, whatever its accounting integration lacks.
				r = f.concludes("fail", 4)
			} else {
				r = f.accepts()
			}
			b := budgetMetric(t, r)
			if b["verdict"] != row.verdict || asObject(b["content_minute_peak"], "content peak")["units_or_bound"] != row.content {
				t.Fatalf("content metric/verdict %v", b)
			}
			primary := "20"
			if row.verdict == "fail" {
				primary = "100"
			}
			if asObject(b["rolling_peak"], "primary peak")["units_or_bound"] != primary {
				t.Fatalf("content subset added to primary: %v", b)
			}
			t.Logf("primary %s, content-minute %s, verdict %s", primary, row.content, row.verdict)
		})
	}
	for _, row := range []struct{ rate, want string }{{"100.000000", "1/36"}, {"0.000000", "0"}} {
		t.Run("burst model "+row.rate, func(t *testing.T) {
			f := targetControl(t, modeledCaller(t, row.rate))
			b := budgetMetric(t, f.accepts())
			if asObject(b["rolling_peak"], "peak")["units_or_bound"] != row.want || len(stringsOf(b["modeled_callers"], "modeled callers")) != 1 || asObject(b["rolling_peak_without_modeled"], "without model")["units_or_bound"] != "0" {
				t.Fatalf("burst model count %v", b)
			}
			t.Logf("100 calls/hour × m=1 × one open second/3600 seconds = 1/36; observed per-age burst is not a measured envelope; computed %s", row.want)
		})
	}
	t.Run("unknown cancellation caller never placed", func(t *testing.T) {
		c := unnamedCancellationCaller(t)
		f := targetControl(t, c)
		b := budgetMetric(t, f.accepts())
		if b["verdict"] != "incomplete" || !strings.Contains(fmt.Sprint(b["missing_contributions"]), "not named") {
			t.Fatalf("unnamed policy contribution %v", b)
		}
	})
	t.Run("content placement is not inherited from the primary-optimal placement", func(t *testing.T) {
		// Two bounds, each free to fall at any instant of its own interval: the early one's 50
		// content-creating units can share a minute with the late one's 50 only near 10:29:30,
		// while any placement of the early bound in its first half hour is primary-optimal. An
		// inherited primary placement could hold the content minute to 50 and pass the limit of 80.
		early, late := boundedCaller(t, 50), boundedCaller(t, 50)
		for _, c := range []struct {
			caller     object
			id, lo, hi string
		}{{early, "controlled-bounded-early", "2026-12-06T10:00:00Z", "2026-12-06T10:30:00Z"}, {late, "controlled-bounded-late", "2026-12-06T10:29:00Z", "2026-12-06T10:31:00Z"}} {
			c.caller["caller_id"] = c.id
			b := asObject(c.caller["bound"], "bound")
			b["value"] = 50
			b["interval"] = object{"start": c.lo, "end": c.hi}
		}
		b := budgetMetric(t, targetControl(t, early, late).concludes("fail", 4))
		minute := asObject(b["content_minute_peak"], "content minute")
		start := stamp(minute["interval_start"], "content minute start")
		if minute["units_or_bound"] != "100" || b["content_verdict"] != "fail" || start < stamp("2026-12-06T10:28:00.000000001Z", "lo") || start > stamp("2026-12-06T10:29:59.999999999Z", "hi") {
			t.Fatalf("content minute placement %v", b)
		}
		t.Logf("independent content minute %s at %s holds both bounds' 50 units (limit 80): fail", minute["units_or_bound"], minute["interval_start"])
	})
}

// TestIndependentAccountingKnownFailureSurvivesMissing holds the built reader to the lower-bound
// rule of API-record contract v42: a missing contribution leaves each peak a lower bound, which
// fails where it already exceeds 80% of its known limit and is incomplete otherwise, never a pass.
// One budget, its known primary limit 1000, holds a known bounded caller of no content-creating
// units and a distinct caller whose contribution is missing (unnamedCancellationCaller). The run's
// status and exit follow the budget's verdict: incomplete (3) at 750 and fail (4) at 850.
func TestIndependentAccountingKnownFailureSurvivesMissing(t *testing.T) {
	for _, row := range []struct {
		units   int
		verdict string // the budget's primary verdict, its own verdict and the run's status
		exit    int
	}{{750, "incomplete", 3}, {850, "fail", 4}} {
		t.Run(fmt.Sprintf("lower bound %d of limit 1000", row.units), func(t *testing.T) {
			known := boundedCaller(t, 0)
			asObject(known["bound"], "bound")["value"] = row.units
			f := targetControl(t, known, unnamedCancellationCaller(t))
			limits := f.doc("inputs/limits.json")
			for _, x := range list(limits["budgets"], "budgets") {
				if l := asObject(x, "limit"); l["budget_owner_kind"] == "actions_repository" {
					l["primary_hourly_limit"] = 1000
					for _, reset := range list(l["reset_observations"], "resets") {
						asObject(reset, "reset")["limit"] = 1000
					}
				}
			}
			f.header["resource_limit_manifest_digest"] = f.put("inputs/limits.json", limits)
			r := f.concludes(row.verdict, row.exit)
			b := budgetMetric(t, r)
			units := strconv.Itoa(row.units)
			if id := asObject(b["budget"], "budget identity"); id["budget_owner_id"] != "cybermonklabs/legion" || id["rate_resource"] != "core" ||
				fmt.Sprint(b["bounded_units"]) != units || asObject(b["rolling_peak"], "primary peak")["units_or_bound"] != units ||
				len(stringsOf(b["modeled_callers"], "modeled callers")) != 0 {
				t.Fatalf("the known bounded caller's %s units moved or changed: %v", units, b)
			}
			for _, x := range list(b["reset_window_peaks"], "reset peaks") {
				if asObject(x, "reset peak")["units_or_bound"] != units {
					t.Fatalf("reset window lower bound %v, want %s", x, units)
				}
			}
			if asObject(b["content_minute_peak"], "content peak")["units_or_bound"] != "0" {
				t.Fatalf("the known zero content contribution changed: %v", b)
			}
			missing := stringsOf(b["missing_contributions"], "missing contributions")
			if len(missing) != 1 || !strings.Contains(missing[0], "controlled-open-copy") || strings.Contains(missing[0], "stream-fixture-caller") {
				t.Fatalf("missing contributions %q, want the unnamed cancellation caller alone", missing)
			}
			if b["primary_verdict"] != row.verdict || b["verdict"] != row.verdict || b["content_verdict"] != "incomplete" {
				t.Fatalf("lower bound %s of known limit 1000 with a missing caller: primary %v, content %v, budget %v; want %s, incomplete, %s",
					units, b["primary_verdict"], b["content_verdict"], b["verdict"], row.verdict, row.verdict)
			}
			for _, x := range list(r["budgets"], "budgets") {
				o := asObject(x, "budget")
				if asObject(o["budget"], "budget identity")["budget_owner_kind"] != "actions_repository" &&
					(fmt.Sprint(o["bounded_units"]) != "0" || strings.Contains(fmt.Sprint(o["missing_contributions"]), "controlled-open-copy")) {
					t.Fatalf("another budget took the known units or the missing caller: %v", o)
				}
			}
			t.Logf("known lower bound %s of limit 1000 beside missing %q: primary and budget %s, content incomplete", units, missing[0], row.verdict)
		})
	}
}
