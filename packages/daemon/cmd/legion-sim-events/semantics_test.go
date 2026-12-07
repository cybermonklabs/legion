package main

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (f *fixture) proof(index int) object {
	b, err := os.ReadFile(f.path("proof-records.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	records := list(parseJSON(b, "writer proof records"), "proof records")
	e := cloneObject(asObject(records[index], "proof event"))
	e["event_id"] = ""
	e["cause_event_id"] = nil
	f.insertBefore("boundary_snapshot", e)
	f.withoutReport = true
	return e
}
func TestTheReaderAcceptsRevisionProof(t *testing.T) {
	for i, name := range []string{"controlled actual-writer one-input content_proven", "controlled actual-writer two-input selection_determined"} {
		t.Run(name, func(t *testing.T) { f := fixtureOf(t, "recorded"); f.proof(i); f.accepts() })
	}
	t.Run("exact recorded commit retained", func(t *testing.T) { fixtureOf(t, "recorded").accepts() })
}
func TestTheReaderRefusesRevisionProof(t *testing.T) {
	rows := []struct {
		name, want string
		mutate     func(object)
	}{
		{"content_proven no blobs", "input blobs missing", func(p object) {
			proof := asObject(p["workflow_revision"], "proof")
			asObject(list(proof["input_sets"], "sets")[0], "set")["inputs"] = []any{}
		}},
		{"no bound tips", "no base tips", func(p object) {
			asObject(asObject(p["workflow_revision"], "proof")["bound"], "bound")["tips"] = []any{}
		}},
		{"invented commit in nonexact proof", "unknown member commit", func(p object) { asObject(p["workflow_revision"], "proof")["commit"] = strings.Repeat("a", 40) }},
		{"zero input sets", "wrong number", func(p object) { asObject(p["workflow_revision"], "proof")["input_sets"] = []any{} }},
		{"mismatched nested proof status", "nested proof status", func(p object) { asObject(p["workflow_revision"], "proof")["status"] = "selection_determined" }},
		{"different evaluated selection", "different selections", func(p object) { asObject(p["workflow_revision"], "proof")["same_selection"] = false }},
		{"nonexact outside PR event", "forbidden", func(p object) { p["event_name"] = "push" }},
		{"missing candidate", "candidate omitted", func(p object) {
			proof := asObject(p["workflow_revision"], "proof")
			proof["candidates"] = list(proof["candidates"], "candidates")[:1]
		}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) { f := fixtureOf(t, "recorded"); e := f.proof(0); r.mutate(ep(e)); f.refuses(r.want) })
	}
	t.Run("selection_determined one set", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		p := ep(f.proof(1))
		proof := asObject(p["workflow_revision"], "proof")
		proof["input_sets"] = list(proof["input_sets"], "sets")[:1]
		f.refuses("wrong number")
	})
	t.Run("identical input sets different base tips", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		p := ep(f.proof(1))
		proof := asObject(p["workflow_revision"], "proof")
		sets := list(proof["input_sets"], "sets")
		asObject(sets[1], "set")["inputs"] = asObject(sets[0], "set")["inputs"]
		f.refuses("identical input sets")
	})
	t.Run("different evaluated jobs", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		p := ep(f.proof(1))
		proof := asObject(p["workflow_revision"], "proof")
		asObject(list(proof["input_sets"], "sets")[1], "set")["jobs"] = []any{"another-job"}
		f.refuses("different evaluated selections")
	})
	t.Run("nonexact generated event", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		e := f.proof(0)
		e["provenance"] = "simulated"
		f.refuses("forbidden")
	})
	t.Run("proof passed as exact commit", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		p := ep(f.proof(0))
		p["revision_status"] = "exact"
		f.refuses("exact revision must be one commit string")
	})
	t.Run("proof inside simulated source template stays separate", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		b, _ := os.ReadFile(f.path("proof-records.json"))
		proofEvent := asObject(list(parseJSON(b, "proofs"), "proofs")[0], "proof")
		p := ep(f.event("workflow_created", 0))
		p["event_name"] = "pull_request"
		template := asObject(p["source_run_template"], "template")
		template["revision"] = ep(proofEvent)["workflow_revision"]
		template["revision_status"] = "content_proven"
		p["workflow_revision"] = template["revision"]
		p["revision_status"] = "content_proven"
		f.refuses("forbidden")
	})
}

// queueOnly is explicitly a reader-only protocol control built around the captured writer's
// header, original inputs, arrivals and competing occupancy. It is not exporter evidence.
func queueOnly(t *testing.T) *fixture {
	f := fixtureOf(t, "simulated")
	kept := []object{}
	for _, e := range f.events {
		if in(e["kind"].(string), "opening_snapshot", "ready_arrival", "queue_entered", "background_api_activity") || e["repository"] == "cybermonklabs/oh-my-pi" {
			kept = append(kept, e)
		}
	}
	f.events = kept
	f.withoutReport = true
	for _, e := range f.events {
		if e["repository"] == "cybermonklabs/oh-my-pi" {
			continue
		}
		e["cause_event_id"] = nil
		e["source_event_id"] = "controlled-reader-only-root"
	}
	return f
}
func (f *fixture) closeOpen() {
	boundary := int64(time.Hour)
	copies := []any{}
	stays := []any{}
	for _, e := range f.events {
		if e["kind"] != "ready_arrival" {
			continue
		}
		id := ep(e)["arrival_copy_id"]
		copies = append(copies, id)
		stays = append(stays, id.(string)+"/s1")
		f.events = append(f.events, f.newEvent("copy_outcome", boundary, object{"arrival_copy_id": id, "outcome": "open_at_boundary", "outcome_at_ns": strconv.FormatInt(boundary, 10), "reason": nil}))
	}
	f.events = append(f.events, f.newEvent("boundary_snapshot", boundary, object{"boundary_at_ns": strconv.FormatInt(boundary, 10), "open_copies": copies, "open_queue_stays": stays, "open_groups": []any{}, "open_attempts": []any{}, "open_jobs": []any{}, "open_requests": []any{}, "remaining_contributions": []any{}}))
	f.events[len(f.events)-1]["provenance"] = "boundary"
	sortedEvents(f)
}
func (f *fixture) queueRemoval(cp, class string, at int64) object {
	p := object{"queue_stay_id": cp + "/s1", "arrival_copy_id": cp, "source_class": class, "reason": "removed", "removal_index": 1, "run_cause": "failed-checks", "run_cause_class": "failed-checks", "source_recorded_cause": nil, "source_cause_class": nil, "source_removal_id": nil, "matched": false, "source_terminal_state": "open", "source_terminal_at": nil, "source_censored": true, "reentry_origin": "drawn", "reentry_delay_ns": "1000000000", "fit_scope": "source_class_pooled", "class_wait_sample_count": 0, "fallback_reason": "fewer than 30 original waits", "reentry_allowed": true, "replacement_queue_stay_id": nil}
	e := f.newEvent("queue_stay_ended", at, p)
	f.events = append(f.events, e)
	return e
}
func TestReaderOnlyLifecycleControls(t *testing.T) {
	t.Run("inferred jump explicit null actor/time", func(t *testing.T) {
		f := queueOnly(t)
		f.header["jump_inference_status"] = object{"enabled": true, "reason": nil}
		f.events = append(f.events, f.newEvent("jump", 310e9, object{"arrival_copy_id": "cybermonklabs/legion#102/1", "queue_stay_id": "cybermonklabs/legion#102/1/s1", "source": "inferred", "actor": nil, "recorded_time": nil, "applied_at_ns": "310000000000", "previous_position": 1, "new_position": 0, "inference_evidence": object{"stay_entered_at": "2026-12-06T10:05:00Z", "jumped_over": []any{"controlled exit-order evidence"}}}))
		f.closeOpen()
		f.accepts()
	})
	for _, field := range []string{"actor", "recorded_time"} {
		t.Run("recorded jump null "+field, func(t *testing.T) {
			f := queueOnly(t)
			p := object{"arrival_copy_id": "cybermonklabs/legion#102/1", "queue_stay_id": "cybermonklabs/legion#102/1/s1", "source": "recorded", "actor": "actor", "recorded_time": "2026-12-06T10:05:10Z", "applied_at_ns": "310000000000", "previous_position": 1, "new_position": 0, "inference_evidence": object{}}
			p[field] = nil
			f.events = append(f.events, f.newEvent("jump", 310e9, p))
			f.closeOpen()
			f.refuses("recorded jump needs actor and recorded_time")
		})
	}
	for _, clear := range []bool{false, true} {
		t.Run(fmtName("settings clear", clear), func(t *testing.T) {
			f := queueOnly(t)
			params := asObject(list(f.header["initial_queue_settings"], "settings")[0], "settings")["params"]
			p := object{"repository": "cybermonklabs/legion", "base_branch": "main", "old": params, "new": params, "applied_at_ns": "310000000000", "timing_quality": "unknown", "known_effective_interval": object{"from": "2026-12-06T10:05:00Z", "to": "2026-12-06T10:06:00Z"}, "source_read_at": "2026-12-06T11:05:00Z", "unchanged_since": nil, "source": "controlled captured snapshot"}
			if clear {
				p["new"] = nil
			}
			f.events = append(f.events, f.newEvent("settings_changed", 310e9, p))
			f.closeOpen()
			f.accepts()
			delete(p, "new")
			f.refuses("missing required member new")
		})
	}
	t.Run("censored source cannot be abandoned", func(t *testing.T) {
		f := queueOnly(t)
		e := f.queueRemoval("cybermonklabs/legion#102/1", "this_project", 310e9)
		p := ep(e)
		p["reentry_origin"] = "abandoned"
		p["reentry_allowed"] = false
		f.closeOpen()
		f.refuses("censored source abandoned")
	})
	t.Run("reentry cannot use other source class", func(t *testing.T) {
		f := queueOnly(t)
		f.queueRemoval("cybermonklabs/legion#102/1", "rest", 310e9)
		f.closeOpen()
		f.refuses("source_class fit differs")
	})
	t.Run("reentry floor cannot mix removal and pooled fits", func(t *testing.T) {
		f := queueOnly(t)
		e := f.queueRemoval("cybermonklabs/legion#102/1", "this_project", 310e9)
		ep(e)["fit_scope"] = "source_class_removal"
		f.closeOpen()
		f.refuses("wrong source-class floor")
	})
	t.Run("reused answer cannot draw", func(t *testing.T) {
		f := queueOnly(t)
		base := cloneObject(ep(fixtureOf(t, "simulated").event("conflict_evaluated", 0)))
		e := f.newEvent("conflict_evaluated", 310e9, base)
		f.events = append(f.events, e)
		again := cloneObject(base)
		again["question_id"] = base["question_id"].(string) + "/reuse/1"
		again["reused"] = true
		again["original_question_id"] = base["question_id"]
		f.events = append(f.events, f.newEvent("conflict_evaluated", 311e9, again))
		f.closeOpen()
		f.refuses("reused answer draws again")
	})
	t.Run("a reused answer with no fresh decision passes", func(t *testing.T) {
		f := queueOnly(t)
		base := cloneObject(ep(fixtureOf(t, "simulated").event("conflict_evaluated", 0)))
		f.events = append(f.events, f.newEvent("conflict_evaluated", 310e9, base))
		again := cloneObject(base)
		again["question_id"] = base["question_id"].(string) + "/reuse/1"
		again["reused"] = true
		again["original_question_id"] = base["question_id"]
		again["decision_source"] = ""
		again["reason"] = nil
		f.events = append(f.events, f.newEvent("conflict_evaluated", 311e9, again))
		f.closeOpen()
		f.accepts()
	})
}
func fmtName(prefix string, yes bool) string {
	if yes {
		return prefix + " true"
	}
	return prefix + " false"
}

func TestIndependentCheckerReadsCollectedInputs(t *testing.T) {
	t.Fatal("verify-revisions slice: repository-backed candidate reconstruction CLI is not supplied by validate; collector activity pages, prepared selection captures and fixture repository must be joined by that separate slice")
}
func TestIndependentRevisionProofRejectsMissingOrDifferentCandidates(t *testing.T) {
	t.Fatal("verify-revisions slice: independent repository candidate reconstruction and reusable-workflow/filter evaluation not implemented by the validate command")
}
