package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// records reads one JSON array of captured stream records from the fixture.
func (f *fixture) records(name string) []any {
	f.t.Helper()
	b, err := os.ReadFile(f.path(name))
	if err != nil {
		f.t.Fatal(err)
	}
	return list(parseJSON(b, name), name)
}

// proof inserts the committed writer's controlled workflow_created record index of
// proof-records.json before the boundary, at its own captured moment in the window.
func (f *fixture) proof(index int) object {
	e := cloneObject(asObject(f.records("proof-records.json")[index], "proof event"))
	e["event_id"] = ""
	e["cause_event_id"] = nil
	f.insertBefore("boundary_snapshot", e)
	f.withoutReport = true
	return e
}

// measured inserts the committed writer's workflow_created record index of
// measured-proof-records.json, cr-select's measured proof of run 45724786186 or 45766172009 as
// the recorded player and stream writer emit it. Those runs were created in November, outside
// the controlled one-hour window, so the record is placed at the last moment before the boundary;
// its payload stays as the writer wrote it.
func (f *fixture) measured(index int) object {
	e := cloneObject(asObject(f.records("measured-proof-records.json")[index], "measured event"))
	e["event_id"] = ""
	e["cause_event_id"] = nil
	last := f.events[len(f.events)-2]["sim_at_ns"]
	e["sim_at_ns"] = last
	e["recorded_at"] = iso(stamp(f.header["simulation_from"], "simulation_from") + ns(last, "sim_at_ns"))
	f.insertBefore("boundary_snapshot", e)
	f.withoutReport = true
	return e
}

func proofOf(e object) object { return asObject(ep(e)["workflow_revision"], "proof") }
func setsOf(e object) []any   { return list(proofOf(e)["input_sets"], "input sets") }

// withReusableInput makes the proof's first input set the one a workflow calling one local
// reusable workflow reads: its digest and its candidates name the two inputs, and keep says
// whether the set still lists the reusable workflow's blob.
func withReusableInput(e object, keep bool) {
	proof := proofOf(e)
	set := asObject(setsOf(e)[0], "input set")
	workflow := asObject(list(set["inputs"], "inputs")[0], "input")
	reusable := object{"path": ".github/workflows/reusable.yaml", "blob": strings.Repeat("b", 40)}
	d := digest(fmt.Appendf(nil, "%s %s\n%s %s\n", workflow["path"], workflow["blob"], reusable["path"], reusable["blob"]))
	if keep {
		set["inputs"] = []any{workflow, reusable}
	}
	old := set["digest"]
	set["digest"] = d
	for _, x := range list(proof["candidates"], "candidates") {
		if c := asObject(x, "candidate"); c["input_set"] == old {
			c["input_set"] = d
		}
	}
}

func TestTheReaderAcceptsRevisionProof(t *testing.T) {
	t.Run("exact recorded run keeps its recorded commit", func(t *testing.T) { fixtureOf(t, "recorded").accepts() })
	for i, measured := range []struct {
		run, tip string
	}{{"45724786186", "5d3e9b84219b208592b54698029b0c8360aceed1"}, {"45766172009", "930a5348290ccf0a43a83867d017bdbe0cea368e"}} {
		t.Run("measured content_proven run "+measured.run, func(t *testing.T) {
			f := fixtureOf(t, "recorded")
			e := f.measured(i)
			tips := list(asObject(proofOf(e)["bound"], "bound")["tips"], "tips")
			set := asObject(setsOf(e)[0], "input set")
			input := asObject(list(set["inputs"], "inputs")[0], "input")
			if ep(e)["source_run_id"] != measured.run || ep(e)["revision_status"] != "content_proven" || len(setsOf(e)) != 1 || input["path"] != ".github/workflows/e2e.yaml" ||
				input["blob"] != "61cc673f4dc92124f79de922a6bb806e81f01c64" || len(tips) != 1 || asObject(tips[0], "tip")["commit"] != measured.tip || proofOf(e)["commit"] != nil ||
				strings.Contains(fmt.Sprint(proofOf(e)), "fd42f9658") {
				t.Fatalf("measured proof of run %s is not the captured one-input set: %v", measured.run, proofOf(e))
			}
			f.accepts()
		})
	}
	for i, name := range []string{"controlled one-input content_proven", "controlled two-input selection_determined with equal selections"} {
		t.Run(name, func(t *testing.T) { f := fixtureOf(t, "recorded"); f.proof(i); f.accepts() })
	}
	t.Run("controlled input set holding its reusable workflow", func(t *testing.T) {
		f := fixtureOf(t, "recorded")
		withReusableInput(f.proof(0), true)
		f.accepts()
	})
}

func TestTheReaderRefusesRevisionProof(t *testing.T) {
	rows := []struct {
		name   string
		index  int
		want   string
		mutate func(object)
	}{
		{"content_proven with no input blobs", 0, "input blobs missing", func(e object) { asObject(setsOf(e)[0], "set")["inputs"] = []any{} }},
		{"content_proven with no bound evidence", 0, "revision proof has no bound evidence", func(e object) { delete(proofOf(e), "bound") }},
		{"content_proven with no base tips", 0, "no base tips", func(e object) { asObject(proofOf(e)["bound"], "bound")["tips"] = []any{} }},
		{"content_proven asserting an invented commit", 0, "invented commit", func(e object) { proofOf(e)["commit"] = strings.Repeat("a", 40) }},
		{"selection_determined with zero input sets", 1, "wrong number of distinct input sets", func(e object) { proofOf(e)["input_sets"] = []any{} }},
		{"selection_determined with one input set", 1, "wrong number of distinct input sets", func(e object) { proofOf(e)["input_sets"] = setsOf(e)[:1] }},
		{"identical inputs disguised as distinct by base tips", 1, "identical input sets", func(e object) {
			asObject(setsOf(e)[1], "set")["inputs"] = asObject(setsOf(e)[0], "set")["inputs"]
		}},
		{"candidate without its reusable-workflow inputs", 0, "digest does not cover its declared inputs", func(e object) { withReusableInput(e, false) }},
		{"input set with no bound evidence", 1, "no base tip holds it", func(e object) { asObject(setsOf(e)[1], "set")["tips"] = []any{} }},
		{"candidates with different evaluated selections", 1, "different evaluated selections", func(e object) { asObject(setsOf(e)[1], "set")["jobs"] = []any{"another-job"} }},
		{"proof stating different selections", 0, "different selections", func(e object) { proofOf(e)["same_selection"] = false }},
		{"content_proven on a recorded event outside the pull-request events", 0, "non-exact status forbidden", func(e object) { ep(e)["event_name"] = "push" }},
		{"selection_determined on a recorded event outside the pull-request events", 1, "non-exact status forbidden", func(e object) { ep(e)["event_name"] = "push" }},
		{"content_proven on a generated event", 0, "non-exact status forbidden", func(e object) { e["provenance"] = "simulated" }},
		{"selection_determined on a generated event", 1, "non-exact status forbidden", func(e object) { e["provenance"] = "simulated" }},
		{"bound candidate omitted", 0, "candidate omitted", func(e object) { proofOf(e)["candidates"] = list(proofOf(e)["candidates"], "candidates")[:1] }},
		{"nested proof status differs", 0, "nested proof status", func(e object) { proofOf(e)["status"] = "selection_determined" }},
		{"proof passed as an exact commit", 0, "exact revision must be one commit string", func(e object) { ep(e)["revision_status"] = "exact" }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) { f := fixtureOf(t, "recorded"); r.mutate(f.proof(r.index)); f.refuses(r.want) })
	}
	t.Run("measured bound holding a main tip after the run", func(t *testing.T) {
		// fd42f9658 is a main tip at 08:02:05Z, after run 45766172009's creation (CAPTURED.md).
		f := fixtureOf(t, "recorded")
		bound := asObject(proofOf(f.measured(1))["bound"], "bound")
		bound["tips"] = append(list(bound["tips"], "tips"), object{"commit": "fd42f9658" + strings.Repeat("0", 31), "at": "2026-11-26T08:02:05Z", "activity": 1, "activity_type": "merge_queue_merge"})
		f.refuses("bound tips out of time order or past bound")
	})
	for i, status := range []string{"content_proven", "selection_determined"} {
		t.Run(status+" in a group's required-check mapping", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			proof := ep(asObject(f.records("proof-records.json")[i], "proof event"))
			p := ep(f.event("workflow_created", 0))
			p["workflow_revision"], p["revision_status"] = proof["workflow_revision"], status
			f.refuses("group required-check mapping carries non-exact revision_status " + status)
		})
	}
	t.Run("proof inside a simulated source template stays separate", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		proof := ep(asObject(f.records("proof-records.json")[0], "proof event"))
		p := ep(f.event("workflow_created", 0))
		p["event_name"] = "pull_request"
		template := asObject(p["source_run_template"], "template")
		template["revision"] = proof["workflow_revision"]
		template["revision_status"] = "content_proven"
		p["workflow_revision"] = template["revision"]
		p["revision_status"] = "content_proven"
		p["triggering_event_id"] = nil
		f.refuses("non-exact status forbidden")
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

// closeOpen leaves every copy open at the boundary, with each job the control left running.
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
	jobs := []any{}
	for _, j := range f.open {
		jobs = append(jobs, j)
	}
	f.events = append(f.events, f.newEvent("boundary_snapshot", boundary, object{"boundary_at_ns": strconv.FormatInt(boundary, 10), "open_copies": copies, "open_queue_stays": stays, "open_groups": []any{}, "open_attempts": []any{}, "open_jobs": jobs, "open_requests": []any{}, "remaining_contributions": []any{}}))
	f.events[len(f.events)-1]["provenance"] = "boundary"
	sortedEvents(f)
}

func (f *fixture) queueRemoval(cp, class string, at int64) object {
	p := object{"queue_stay_id": cp + "/s1", "arrival_copy_id": cp, "source_class": class, "reason": "removed", "removal_index": 1, "run_cause": "failed-checks", "run_cause_class": "failed-checks", "source_recorded_cause": nil, "source_cause_class": nil, "source_removal_id": nil, "matched": false, "source_terminal_state": "open", "source_terminal_at": nil, "source_censored": true, "reentry_origin": "drawn", "reentry_delay_ns": "1000000000", "fit_scope": "source_class_pooled", "class_wait_sample_count": 0, "fallback_reason": "fewer than 30 original waits", "reentry_allowed": true, "replacement_queue_stay_id": nil}
	e := f.newEvent("queue_stay_ended", at, p)
	f.events = append(f.events, e)
	return e
}

func jumpPayload(source string) object {
	return object{"arrival_copy_id": "cybermonklabs/legion#102/1", "queue_stay_id": "cybermonklabs/legion#102/1/s1", "source": source, "actor": "actor", "recorded_time": "2026-12-06T10:05:10Z", "applied_at_ns": "310000000000", "previous_position": 1, "new_position": 0, "inference_evidence": object{}}
}

func settingsPayload(f *fixture) object {
	params := asObject(list(f.header["initial_queue_settings"], "settings")[0], "settings")["params"]
	return object{"repository": "cybermonklabs/legion", "base_branch": "main", "old": params, "new": params, "applied_at_ns": "310000000000", "timing_quality": "unknown", "known_effective_interval": object{"from": "2026-12-06T10:05:00Z", "to": "2026-12-06T10:06:00Z"}, "source_read_at": "2026-12-06T11:05:00Z", "unchanged_since": nil, "source": "controlled captured snapshot"}
}

// conflictRemoval asks the copy model whether copy 102/1 conflicts with the entry ahead, 101/1,
// answers yes, and then removes removed's stay, naming that exact question as its cause.
func conflictRemoval(t *testing.T, removed string) *fixture {
	f := queueOnly(t)
	q := cloneObject(ep(fixtureOf(t, "simulated").event("conflict_evaluated", 1)))
	q["conflict"], q["opposing_id"] = true, "cybermonklabs/legion#101/1"
	asked := f.newEvent("conflict_evaluated", 310e9, q)
	asked["event_id"] = "controlled-conflict-question"
	f.events = append(f.events, asked)
	e := f.queueRemoval(removed, "this_project", 311e9)
	ep(e)["run_cause"], ep(e)["run_cause_class"] = "conflict", "conflict"
	e["cause_event_id"], e["source_event_id"] = "controlled-conflict-question", nil
	f.closeOpen()
	return f
}

func reusedAnswer(t *testing.T, fresh bool) *fixture {
	f := queueOnly(t)
	base := cloneObject(ep(fixtureOf(t, "simulated").event("conflict_evaluated", 0)))
	f.events = append(f.events, f.newEvent("conflict_evaluated", 310e9, base))
	again := cloneObject(base)
	again["question_id"] = base["question_id"].(string) + "/reuse/1"
	again["reused"] = true
	again["original_question_id"] = base["question_id"]
	if !fresh {
		again["decision_source"] = ""
		again["reason"] = nil
	}
	f.events = append(f.events, f.newEvent("conflict_evaluated", 311e9, again))
	f.closeOpen()
	return f
}

func testLifecycleAcceptance(t *testing.T) {
	t.Run("inferred jump with explicit null actor and recorded time and its evidence", func(t *testing.T) {
		f := queueOnly(t)
		f.header["jump_inference_status"] = object{"enabled": true, "reason": nil}
		p := jumpPayload("inferred")
		p["actor"], p["recorded_time"] = nil, nil
		p["inference_evidence"] = object{"stay_entered_at": "2026-12-06T10:05:00Z", "jumped_over": []any{"controlled exit-order evidence"}}
		f.events = append(f.events, f.newEvent("jump", 310e9, p))
		f.closeOpen()
		f.accepts()
	})
	t.Run("settings change of unknown timing quality with its interval", func(t *testing.T) {
		f := queueOnly(t)
		f.events = append(f.events, f.newEvent("settings_changed", 310e9, settingsPayload(f)))
		f.closeOpen()
		f.accepts()
	})
	t.Run("settings clear with new explicit null", func(t *testing.T) {
		f := queueOnly(t)
		p := settingsPayload(f)
		p["new"] = nil
		f.events = append(f.events, f.newEvent("settings_changed", 310e9, p))
		f.closeOpen()
		f.accepts()
	})
	t.Run("reused answer with no fresh decision", func(t *testing.T) { reusedAnswer(t, false).accepts() })
	t.Run("conflict removes its subject", func(t *testing.T) { conflictRemoval(t, "cybermonklabs/legion#102/1").accepts() })
}

func testLifecycleRefusals(t *testing.T) {
	for _, field := range []string{"actor", "recorded_time"} {
		t.Run("recorded jump with null "+field, func(t *testing.T) {
			f := queueOnly(t)
			p := jumpPayload("recorded")
			p[field] = nil
			f.events = append(f.events, f.newEvent("jump", 310e9, p))
			f.closeOpen()
			f.refuses("recorded jump needs actor and recorded_time")
		})
	}
	t.Run("jump whose actor key is absent", func(t *testing.T) {
		f := queueOnly(t)
		p := jumpPayload("recorded")
		delete(p, "actor")
		f.events = append(f.events, f.newEvent("jump", 310e9, p))
		f.closeOpen()
		f.refuses("missing required member actor")
	})
	t.Run("settings change without applied_at_ns", func(t *testing.T) {
		f := queueOnly(t)
		p := settingsPayload(f)
		delete(p, "applied_at_ns")
		f.events = append(f.events, f.newEvent("settings_changed", 310e9, p))
		f.closeOpen()
		f.refuses("missing required member applied_at_ns")
	})
	t.Run("settings clear with the new key left out", func(t *testing.T) {
		f := queueOnly(t)
		p := settingsPayload(f)
		delete(p, "new")
		f.events = append(f.events, f.newEvent("settings_changed", 310e9, p))
		f.closeOpen()
		f.refuses("missing required member new")
	})
	t.Run("censored source's copy abandoned", func(t *testing.T) {
		f := queueOnly(t)
		p := ep(f.queueRemoval("cybermonklabs/legion#102/1", "this_project", 310e9))
		p["reentry_origin"] = "abandoned"
		p["reentry_allowed"] = false
		f.closeOpen()
		f.refuses("censored source abandoned")
	})
	t.Run("re-entry wait drawn from the other source class's fit", func(t *testing.T) {
		f := queueOnly(t)
		f.queueRemoval("cybermonklabs/legion#102/1", "rest", 310e9)
		f.closeOpen()
		f.refuses("source_class fit differs")
	})
	t.Run("re-entry floor mixing removal and pooled fits", func(t *testing.T) {
		f := queueOnly(t)
		ep(f.queueRemoval("cybermonklabs/legion#102/1", "this_project", 310e9))["fit_scope"] = "source_class_removal"
		f.closeOpen()
		f.refuses("wrong source-class floor")
	})
	t.Run("reused answer that draws again", func(t *testing.T) { reusedAnswer(t, true).refuses("reused answer draws again") })
	t.Run("conflict that removes the opposing entry instead of its subject", func(t *testing.T) {
		conflictRemoval(t, "cybermonklabs/legion#101/1").refuses("conflict removed opposing entry cybermonklabs/legion#101/1 instead of question")
	})
	t.Run("stale deadline that fails the replacement group", func(t *testing.T) {
		f := queueOnly(t)
		base := ep(fixtureOf(t, "simulated").event("group_created", 0))
		created := func(id, placeholder string, at int64, members ...any) {
			p := cloneObject(base)
			p["group_id"], p["group_head"], p["member_ids"] = id, "group:"+id, members
			p["check_deadline_ns"] = strconv.FormatInt(at+30*int64(time.Minute), 10)
			e := f.newEvent("group_created", at, p)
			e["event_id"] = placeholder
			f.events = append(f.events, e)
		}
		created("controlled-group-a", "controlled-group-a-created", 310e9, "cybermonklabs/legion#101/1")
		f.events = append(f.events, f.newEvent("group_replaced", 320e9, object{"group_id": "controlled-group-a", "replacement_group_id": "controlled-group-b", "member_ids": []any{"cybermonklabs/legion#101/1"}, "reason": "controlled replacement"}))
		created("controlled-group-b", "controlled-group-b-created", 320e9, "cybermonklabs/legion#101/1", "cybermonklabs/legion#102/1")
		states := []any{}
		contexts := []any{}
		for _, x := range list(base["required_checks"], "checks") {
			c := asObject(x, "check")
			states = append(states, object{"context": c["context"], "app_id": c["app_id"], "workflow_attempt_ids": c["workflow_attempt_ids"], "job_instance_ids": c["job_instance_ids"], "observed_state": "pending", "conclusion": nil, "completion_event_id": nil})
			contexts = append(contexts, c["context"])
		}
		stale := strconv.FormatInt(310e9+30*int64(time.Minute), 10)
		f.events = append(f.events, f.newEvent("group_checks_completed", 310e9+30*int64(time.Minute), object{"group_id": "controlled-group-b", "required_check_manifest_version": base["required_check_manifest_version"],
			"required_check_manifest_digest": base["required_check_manifest_digest"], "check_deadline_ns": stale, "required_checks": states,
			"timeout_evidence": object{"check_deadline_ns": stale, "unconcluded_contexts": contexts}, "resolved_at_ns": stale, "resolving_event_id": "controlled-group-a-created", "timed_out": true, "group_outcome": "failed"}))
		f.closeOpen()
		f.refuses("stale replaced deadline")
	})
}

func TestIndependentCheckerReadsCollectedInputs(t *testing.T) {
	t.Run("cancellation evidence through validate --raw-dir", testCancellationEvidence)
	t.Run("verify-revisions candidate reconstruction", func(t *testing.T) {
		t.Fatal("verify-revisions slice: repository-backed candidate reconstruction CLI is not supplied by validate; collector activity pages, prepared selection captures and fixture repository must be joined by that separate slice")
	})
}

func TestIndependentRevisionProofRejectsMissingOrDifferentCandidates(t *testing.T) {
	t.Fatal("verify-revisions slice: independent repository candidate reconstruction and reusable-workflow/filter evaluation not implemented by the validate command")
}
