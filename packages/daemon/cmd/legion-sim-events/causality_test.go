package main

import (
	"fmt"
	"strings"
	"testing"
)

// atGroupDeadline gives the second group a one-minute check timeout, so its deadline is 370 s,
// the instant its ci-ok check concludes.
func atGroupDeadline(f *fixture) {
	g := ep(f.event("group_created", 1))
	g["check_response_timeout_minutes"] = 1
	g["check_deadline_ns"] = "370000000000"
	ep(f.event("group_checks_completed", 1))["check_deadline_ns"] = "370000000000"
}

func testCausalityRefusals(t *testing.T) {
	t.Run("unresolved group past own deadline", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		f.dropKinds("group_checks_completed", "group_merged", "queue_stay_ended", "copy_outcome")
		f.refuses("unresolved past check_deadline_ns")
	})
	t.Run("later report than first required failure", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		ep(f.event("check_reported", 0))["conclusion"] = "failure"
		states := list(ep(f.event("group_checks_completed", 0))["required_checks"], "states")
		for _, x := range states {
			c := asObject(x, "state")
			if c["context"] == "pr-title" {
				c["conclusion"] = "failure"
			}
		}
		ep(f.event("group_checks_completed", 0))["group_outcome"] = "failed"
		f.refuses("later than first failed")
	})
	t.Run("conclusion at the deadline instant processed after the timeout", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		atGroupDeadline(f)
		done, report, ended := f.event("group_checks_completed", 1), f.event("check_reported", 3), f.event("job_ended", 4)
		p := ep(done)
		p["timed_out"], p["group_outcome"] = true, "failed"
		p["timeout_evidence"] = object{"check_deadline_ns": "370000000000", "unconcluded_contexts": []any{"ci-ok"}}
		for _, x := range list(p["required_checks"], "states") {
			if c := asObject(x, "state"); c["context"] == "ci-ok" {
				c["observed_state"], c["conclusion"], c["completion_event_id"] = "pending", nil, nil
			}
		}
		p["resolving_event_id"], done["cause_event_id"] = ended["event_id"], ended["event_id"]
		kept := []object{}
		for _, e := range f.events {
			if e["event_id"] == report["event_id"] {
				kept = append(kept, done)
			}
			if e["event_id"] != done["event_id"] {
				kept = append(kept, e)
			}
		}
		f.events = kept
		f.refuses("known conclusion at deadline processed after timeout")
	})
	t.Run("timeout claimed though every check concluded first", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		g := ep(f.event("group_created", 0))
		g["check_response_timeout_minutes"] = 1
		g["check_deadline_ns"] = "190000000000"
		p := ep(f.event("group_checks_completed", 0))
		p["check_deadline_ns"] = "190000000000"
		p["timed_out"] = true
		p["group_outcome"] = "failed"
		p["timeout_evidence"] = object{"check_deadline_ns": "190000000000", "unconcluded_contexts": []any{"ci-ok"}}
		f.refuses("timeout must resolve missing/pending")
	})
	t.Run("slot freed at cancel request", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		p := ep(f.event("job_started", 0))
		j := p["job_instance_id"]
		f.events = append(f.events, f.newEvent("job_cancel_requested", 140e9, object{"job_instance_id": j, "cause": "group_replaced", "request_at_ns": "140000000000"}))
		id := "controlled-new-job"
		f.events = append(f.events, f.newEvent("job_ready", 141e9, object{"job_instance_id": id, "workflow_attempt_id": nil, "job_key": "controlled", "matrix": []any{}, "dependency_ids": []any{}, "required_runner_class": "ubuntu-24.04"}), f.newEvent("job_started", 141e9, object{"job_instance_id": id, "runner_slot_id": p["runner_slot_id"], "pool_id": p["pool_id"], "repository": "cybermonklabs/legion", "ready_at_ns": "141000000000", "started_at_ns": "141000000000"}))
		sortedEvents(f)
		f.refuses("runner slot freed before effective end")
	})
	t.Run("replacement-caused cancel cannot be independent", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		attempt := ep(f.event("attempt_started", 0))["workflow_attempt_id"]
		f.events = append(f.events, f.newEvent("run_cancel_requested", 140e9, object{"workflow_attempt_id": attempt, "reason": "group_replaced", "responsible_group_id": ep(f.event("group_created", 0))["group_id"], "cancellation_rule": "controlled"}))
		ep(f.event("job_ended", 0))["cancel_class"] = "independent"
		sortedEvents(f)
		f.refuses("counted independent")
	})
	t.Run("effective cancel end absent at boundary", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		job := ep(f.event("job_ended", 3))["job_instance_id"]
		f.events = append(f.events, f.newEvent("job_cancel_requested", 320e9, object{"job_instance_id": job, "cause": "group_replaced", "request_at_ns": "320000000000"}))
		kept := []object{}
		removed := ""
		for _, e := range f.events {
			if e["kind"] == "job_ended" && ep(e)["job_instance_id"] == job {
				removed = e["event_id"].(string)
				continue
			}
			kept = append(kept, e)
		}
		f.events = kept
		for _, e := range f.events {
			if e["cause_event_id"] == removed {
				e["cause_event_id"] = nil
				e["source_event_id"] = "controlled-reader-only-root"
			}
		}
		sortedEvents(f)
		f.refuses("boundary omits open job")
	})
	t.Run("open copy cannot count as merged", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		p := ep(f.event("copy_outcome", 0))
		p["outcome"] = "open_at_boundary"
		p["outcome_at_ns"] = "3600000000000"
		f.event("copy_outcome", 0)["sim_at_ns"] = "3600000000000"
		sortedEvents(f)
		f.refuses("open_at_boundary copy counted as merged")
	})
	t.Run("run-out gap not listed in the boundary snapshot", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		shortReach(f)
		f.refuses("occupancy coverage gap")
	})
	t.Run("pool never exceeds 360", func(t *testing.T) {
		f := queueOnly(t)
		for i := range 361 {
			id := fmt.Sprintf("controlled-occupancy-%d", i)
			slot := fmt.Sprintf("controlled-slot-%d", i)
			f.events = append(f.events, f.newEvent("job_ready", 400e9, object{"job_instance_id": id, "workflow_attempt_id": nil, "job_key": "controlled", "matrix": []any{}, "dependency_ids": []any{}, "required_runner_class": "ubuntu-24.04"}), f.newEvent("job_started", 400e9, object{"job_instance_id": id, "runner_slot_id": slot, "pool_id": "cybermonklabs-standard-hosted", "repository": "cybermonklabs/legion", "ready_at_ns": "400000000000", "started_at_ns": "400000000000"}))
		}
		f.closeOpen()
		f.refuses("occupancy exceeds pool")
	})
}

// shortReach ends oh-my-pi's collected occupancy reach at 10:30, so its run-out is uncovered.
func shortReach(f *fixture) {
	raw := f.doc("raw/raw.json")
	asObject(list(raw["occupancy_repositories"], "occupancy repositories")[0], "reach")["end"] = "2026-12-06T10:30:00Z"
	f.put("raw/raw.json", raw)
}

func testCausalityAcceptance(t *testing.T) {
	t.Run("conclusion at the deadline instant processed before the timeout decision", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		atGroupDeadline(f)
		f.accepts()
	})
	t.Run("empty required-check set under named manifest", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		ep(f.event("group_created", 0))["required_checks"] = []any{}
		ep(f.event("group_checks_completed", 0))["required_checks"] = []any{}
		f.accepts()
	})
	t.Run("ambiguous required context remains incomplete", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		checks := list(ep(f.event("group_created", 0))["required_checks"], "checks")
		asObject(checks[0], "check")["ambiguous"] = true
		r := f.accepts()
		if !strings.Contains(fmt.Sprint(r["incomplete"]), "ambiguous mapping") {
			t.Fatal(r)
		}
	})
	t.Run("run-out gap listed as an unknown contribution", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		shortReach(f)
		ep(f.event("boundary_snapshot", 0))["remaining_contributions"] = []any{object{"competitor": "cybermonklabs/oh-my-pi", "kind": "occupancy", "status": "unknown", "from": "2026-12-06T10:30:00Z", "to": "2026-12-06T11:00:00Z", "bound": nil}}
		f.accepts()
	})
}

func testGatedRows(t *testing.T) {
	for _, r := range []struct{ name, input string }{{"real required-check manifest", "cr-required-checks: collected required-check manifest/course"}, {"agent-infra repository pool", "cr-repos: independently collected repository pool capacity and occupancy"}, {"held-out split overlap and missing decision models", "cr-heldout: other-day fit sets, raw class support, held-out decision payloads and passing validation_ref streams"}, {"flake parameters and both per-job failures", "cr-flakes: fitted/given parameters, raw exposure and flake event producer"}, {"complete API accounting file mutants", "capacity run --accounting: agreed product file serialization and exact fractional wire codec"}} {
		t.Run(r.name, func(t *testing.T) { t.Fatalf("missing producer input: %s; no row skipped or treated as zero", r.input) })
	}
}
