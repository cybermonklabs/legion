package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// refusesAll is refuses, with every part of the refusal the case names.
func (f *fixture) refusesAll(parts ...string) {
	f.t.Helper()
	out, code := f.run()
	for _, want := range parts {
		if code != 1 || !strings.Contains(out, want) {
			f.t.Fatalf("want refusal naming %q; exit %d\n%s", want, code, out)
		}
	}
}

func jobsOf(m object) []any { return list(m["jobs"], "jobs") }

// traceNamed is the entry of trace id in a list of trace jobs, bindings or sidecar traces.
func traceNamed(entries []any, id string) object {
	for _, x := range entries {
		if e := asObject(x, "trace entry"); e["trace_id"] == id {
			return e
		}
	}
	panic("fixture lacks trace " + id)
}

// sidecarTraces is each sidecar role's trace list.
func sidecarTraces(ti *traceInputs) [][]any {
	out := [][]any{}
	for _, role := range []string{"templates", "recorded_observations"} {
		if r, ok := ti.sidecar[role].(object); ok {
			out = append(out, list(r["traces"], role+" traces"))
		}
	}
	return out
}

// addTrace adds one trace job to the shared trace manifest, its binding, its catalogue entry in
// each sidecar role and its reference lines.
func addTrace(ti *traceInputs, job, binding, catalogue object, lines ...object) {
	ti.manifest["jobs"] = append(jobsOf(ti.manifest), job)
	ti.bindings["jobs"] = append(jobsOf(ti.bindings), binding)
	for _, role := range []string{"templates", "recorded_observations"} {
		r := asObject(ti.sidecar[role], role)
		c := cloneObject(catalogue)
		if role != "templates" {
			c["content"] = nil
		}
		r["traces"] = append(list(r["traces"], role+" traces"), c)
	}
	ti.reference = append(ti.reference, lines...)
}

func traceRequest(run string) object {
	return object{"api_host": "api.github.com", "budget_owner_id": "cybermonklabs/legion", "budget_owner_kind": "actions_repository", "charge_basis": nil, "charge_class": "charged_rest",
		"charge_upper_bound": nil, "charged_units": 1, "content_creation": false, "graphql_cost": nil, "method": "GET", "offset_ns": json.Number("2000000000"), "rate_limit": 15000,
		"rate_reset": json.Number("1796554200"), "rate_resource": "core", "request_count": 1, "request_seq": 1, "response_offset_ns": json.Number("2150000000"), "route": "/repos/cybermonklabs/legion/actions/runs/" + run}
}

// referenceLine is one raw reference line of request 1 of a trace: anchored on the job's clock
// anchor where i, its inventory origin, is given, else at its stored timestamp alone.
func referenceLine(trace, job, run, event, join string, i, stored any) object {
	tag, offset := "start", "2000000000"
	if event == "response" {
		tag, offset = "response", "2150000000"
	}
	l := object{"basis": "timestamp", "event": event, "inventory_job_id": nil, "inventory_job_started_at": nil, "inventory_job_started_at_precision_ns": nil, "job_instance_id": job, "join": join,
		"mono_ns": nil, "observation_id": job + "/1/" + tag, "offset_origin_mono_ns": nil, "raw_offset_ns": nil, "reason": nil, "repository": "cybermonklabs/legion", "request_seq": "1",
		"run_attempt": "1", "run_id": run, "stored_at": stored, "trace_id": trace, "utc_ns": nil}
	if i != nil {
		l["basis"], l["mono_ns"], l["offset_origin_mono_ns"], l["raw_offset_ns"], l["utc_ns"] = "anchored", "50000000000", "50000000000", offset, "1796551440000000000"
		l["inventory_job_id"], l["inventory_job_started_at"], l["inventory_job_started_at_precision_ns"] = "81301", i, "1000000000"
	}
	return l
}

// candidatePullRequestTrace adds a controlled bound template of a pull_request run 81003 whose
// physical head 5555… is not the final workload commit, with its one job 81301 in the raw
// directory as the collector writes it, its binding, its raw reference and a content proof that
// finds the workflow file's blob at the run's head equal to the final workload's, or differing
// where same is false. The merge-group templates execute the final workload itself.
func candidatePullRequestTrace(f *fixture, same bool) {
	const head = "5555555555555555555555555555555555555555"
	run := f.doc("raw/capacity/cybermonklabs__legion/traced-runs/81002.json")
	run["id"], run["check_suite_id"], run["event"], run["head_sha"], run["head_branch"] = json.Number("81003"), json.Number("81003"), "pull_request", head, "controlled-feature"
	run["created_at"], run["run_started_at"] = "2026-12-06T10:03:55Z", "2026-12-06T10:03:55Z"
	b, _ := json.Marshal(run)
	f.putRaw("capacity/cybermonklabs__legion/traced-runs/81003.json", append(b, '\n'))
	page := object{"total_count": 1, "jobs": []any{object{"id": 81301, "run_id": 81003, "run_attempt": 1, "name": "ci-ok", "status": "completed", "conclusion": "success",
		"created_at": "2026-12-06T10:04:00Z", "started_at": "2026-12-06T10:04:00Z", "completed_at": "2026-12-06T10:05:00Z", "runner_id": 81301, "runner_name": "GitHub Actions 9",
		"labels": []any{"ubuntu-24.04"}, "check_run_url": "", "steps": []any{object{"number": 1, "name": "Run ci-ok", "status": "completed", "conclusion": "success",
			"started_at": "2026-12-06T10:04:05Z", "completed_at": "2026-12-06T10:04:55Z"}}}}}
	b, _ = json.Marshal(page)
	f.putRaw("capacity/cybermonklabs__legion/traced-jobs/81003.jsonl", append(b, '\n'))
	final := strings.Repeat("a", 40)
	if !same {
		final = strings.Repeat("c", 40)
	}
	const trace, job = "trace-103-ci-ok", "22222222-2222-4222-8222-222222222301"
	f.retrace(func(ti *traceInputs) {
		binding := cloneObject(traceNamed(jobsOf(ti.bindings), "trace-102-ci-ok"))
		binding["trace_id"], binding["inventory_job_id"], binding["inventory_job_started_at"] = trace, "81301", "2026-12-06T10:04:00Z"
		binding["run_attempt_started_at"] = "2026-12-06T10:03:55Z"
		binding["clock_anchor"] = object{"mono_ns": "50000000000", "offset_origin_mono_ns": "50000000000", "sample_gap_ns": "1000", "utc_ns": "1796551440000000000", "utc_resolution_ns": "1000000", "utc_source": "fixture"}
		addTrace(ti,
			object{"event_name": "pull_request", "job_duration_ns": 60000000000, "job_key": "ci-ok", "matrix": object{}, "repository": "cybermonklabs/legion", "requests": []any{traceRequest("81003")},
				"selection_rule": "source_job", "source_job_instance_id": job, "source_run_attempt": 1, "source_run_id": "81003", "trace_id": trace, "workflow_path": ".github/workflows/ci.yaml"},
			binding,
			object{"content": object{"execution": head, "final": f.header["workload_revision"], "status": "proven", "reason": "",
				"files": []any{object{"execution": strings.Repeat("a", 40), "final": final, "path": ".github/workflows/ci.yaml"}}},
				"event_name": "pull_request", "execution_revision": head, "inventory_job_id": "81301", "inventory_job_started_at": "2026-12-06T10:04:00Z", "job_key": "ci-ok", "matrix": object{},
				"reason": "", "repository": "cybermonklabs/legion", "selection_rule": "source_job", "source_job_instance_id": job, "source_run_attempt": 1, "source_run_id": "81003",
				"status": "bound", "trace_id": trace, "workflow_path": ".github/workflows/ci.yaml", "workflow_revision": head},
			referenceLine(trace, job, "81003", "request", "unambiguous", "2026-12-06T10:04:00Z", "2026-12-06T10:04:02.000000Z"),
			referenceLine(trace, job, "81003", "response", "unambiguous", "2026-12-06T10:04:00Z", "2026-12-06T10:04:02.150000Z"))
	})
}

func TestTheReaderChecksModeSpecificTraceBindings(t *testing.T) {
	t.Run("candidate null common head", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		f.header["mode"] = "candidate"
		f.header["workload_revision"] = f.header["simulator_commit"]
		f.refuses("traces_workload_head")
	})
	for _, mode := range []string{"recorded", "simulated"} {
		t.Run(mode+" common head nonnull", func(t *testing.T) {
			f := fixtureOf(t, mode)
			f.header["traces_workload_head"] = f.header["simulator_commit"]
			f.refuses("traces_workload_head")
		})
	}
	t.Run("referenced trace with a missing per-job binding, digests recomputed", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		f.retrace(func(ti *traceInputs) {
			kept := []any{}
			for _, x := range jobsOf(ti.bindings) {
				if asObject(x, "binding")["trace_id"] != "trace-102-ci-ok" {
					kept = append(kept, x)
				}
			}
			ti.bindings["jobs"] = kept
		})
		f.refuses("binding absent")
	})
	t.Run("referenced trace bound to another job, run and start, digests recomputed", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		f.retrace(func(ti *traceInputs) {
			b := traceNamed(jobsOf(ti.bindings), "trace-102-ci-ok")
			b["inventory_job_id"], b["inventory_job_started_at"] = "81101", "2026-12-06T10:02:15Z"
			for _, traces := range sidecarTraces(ti) {
				c := traceNamed(traces, "trace-102-ci-ok")
				c["inventory_job_id"], c["inventory_job_started_at"] = "81101", "2026-12-06T10:02:15Z"
			}
		})
		f.refuses("trace binding points to another job/run/attempt")
	})
	t.Run("instance run on another source job than its trace binding names", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		instance := ep(f.event("job_ready", 0))["job_instance_id"]
		for _, e := range f.events {
			if p := ep(e); p["job_instance_id"] == instance && p["source_job_id"] != nil {
				p["source_job_id"] = "81202"
			}
		}
		f.refuses("request per-job trace binding mismatched source job/run/revision")
	})
	t.Run("historical multi-run traces with a null common head and complete distinct bindings", func(t *testing.T) { fixtureOf(t, "recorded").accepts() })
	t.Run("candidate pull-request and merge-group traces at different physical commits with proven equal workload blobs", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		candidateOf(f)
		candidatePullRequestTrace(f, true)
		f.accepts()
	})
	t.Run("candidate pull-request trace whose workflow blob differs from the final workload's", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		candidateOf(f)
		candidatePullRequestTrace(f, false)
		f.refuses("candidate required content differs or is unproven")
	})
}

func TestTheRequestInputSidecarIsCheckedIndependently(t *testing.T) {
	t.Run("the producer's canonical sidecar and both derived-manifest roles", func(t *testing.T) { fixtureOf(t, "simulated").accepts() })
	for _, role := range []string{"templates", "recorded_observations"} {
		t.Run(role+" binding swapped between same-named jobs of different runs, digest recomputed", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			s := f.doc("simulated.request.json")
			rows := list(asObject(s[role], role)["traces"], "traces")
			a, b := asObject(rows[0], "trace"), asObject(rows[2], "trace")
			if a["job_key"] != b["job_key"] || a["source_run_id"] == b["source_run_id"] {
				t.Fatalf("fixture rows are not same-named jobs of different runs: %v %v", a, b)
			}
			a["inventory_job_id"] = b["inventory_job_id"]
			a["inventory_job_started_at"] = b["inventory_job_started_at"]
			f.header["request_input_digest"] = f.put("simulated.request.json", s)
			f.refuses("differs from supplied bindings")
		})
	}
}

func TestTheReaderRefusesAReferenceThatIsNotTheSidecars(t *testing.T) {
	roles := []struct{ role, reference, bindings string }{{"templates", "--trace-reference", "--trace-bindings"}, {"recorded_observations", "--recorded-reference", "--recorded-observation-bindings"}}
	expected := func(f *fixture, role, member string) string {
		return asObject(f.doc(f.mode + ".request.json")[role], role)[member].(string)
	}
	for _, r := range roles {
		t.Run(r.role+" accepts the reference the sidecar names", func(t *testing.T) { fixtureOf(t, "simulated").accepts() })
		t.Run(r.role+" reference of another run", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			var lines []object
			f.retrace(func(ti *traceInputs) {
				for i, l := range ti.reference {
					if i == 0 || l["run_id"] == "81002" {
						lines = append(lines, l)
					}
				}
			})
			want := expected(f, r.role, "reference_digest")
			f.flags[r.reference] = f.path("other-run-reference.jsonl")
			f.putLines("other-run-reference.jsonl", lines)
			f.refusesAll(r.role+" reference: sha256", "expected "+want)
		})
		t.Run(r.role+" reference with one line's m changed", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			var lines []object
			f.retrace(func(ti *traceInputs) {
				for _, l := range ti.reference {
					lines = append(lines, cloneObject(l))
				}
			})
			lines[1]["mono_ns"] = "10000000001"
			want := expected(f, r.role, "reference_digest")
			f.flags[r.reference] = f.path("changed-m-reference.jsonl")
			f.putLines("changed-m-reference.jsonl", lines)
			f.refusesAll(r.role+" reference: sha256", "expected "+want)
		})
		t.Run(r.role+" reference flag missing in a run that took one", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			f.flags[r.reference] = ""
			f.refusesAll(r.role + " reference: missing input; expected sha256 " + expected(f, r.role, "reference_digest"))
		})
		t.Run(r.role+" bindings swapped against the sidecar", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			b := f.doc("inputs/trace-bindings.json")
			x, y := traceNamed(jobsOf(b), "trace-101-ci-ok"), traceNamed(jobsOf(b), "trace-102-ci-ok")
			for _, k := range []string{"inventory_job_id", "inventory_job_started_at", "clock_anchor", "run_attempt_started_at"} {
				x[k], y[k] = y[k], x[k]
			}
			f.put("swapped-bindings.json", b)
			f.flags[r.bindings] = f.path("swapped-bindings.json")
			f.refusesAll(r.role+" bindings: sha256", "expected "+expected(f, r.role, "bindings_digest"))
		})
		t.Run(r.role+" bindings changed against the sidecar", func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			b := f.doc("inputs/trace-bindings.json")
			traceNamed(jobsOf(b), "trace-101-pr-title")["job_started_at_source"] = "job_context"
			f.put("changed-bindings.json", b)
			f.flags[r.bindings] = f.path("changed-bindings.json")
			f.refusesAll(r.role+" bindings: sha256", "expected "+expected(f, r.role, "bindings_digest"))
		})
	}
	// Null I: an unjoined recorder job names no inventory job, so its reference lines name no I,
	// as the comparator's reference decoder requires; the same lines naming an I are refused.
	unjoined := func(f *fixture, i any) {
		const trace, job = "trace-104-unjoined", "22222222-2222-4222-8222-222222222199"
		f.retrace(func(ti *traceInputs) {
			request, response := referenceLine(trace, job, "81001", "request", "none", nil, "2026-12-06T10:02:17.000000Z"), referenceLine(trace, job, "81001", "response", "none", nil, "2026-12-06T10:02:17.150000Z")
			request["inventory_job_id"] = i
			addTrace(ti,
				object{"event_name": "merge_group", "job_duration_ns": 30000000000, "job_key": "pr-title", "matrix": object{}, "repository": "cybermonklabs/legion", "requests": []any{traceRequest("81001")},
					"selection_rule": "unbounded", "source_job_instance_id": job, "source_run_attempt": 1, "source_run_id": "81001", "trace_id": trace, "workflow_path": ".github/workflows/ci.yaml"},
				object{"clock_anchor": nil, "coverage": "incomplete", "inventory_job_id": nil, "inventory_job_started_at": nil, "join": "none", "job_name": nil, "job_started_at_source": nil,
					"request_steps": []any{object{"request_seq": 1, "step_key": nil}}, "run_attempt_started_at": nil, "run_attempt_started_at_source": nil,
					"timing": object{"bases": []any{}, "join": "none", "reasons": []any{"the recorder's job joins no inventory job"}, "status": "incomplete"}, "trace_id": trace},
				object{"content": nil, "event_name": "merge_group", "execution_revision": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65", "inventory_job_id": nil, "inventory_job_started_at": nil,
					"job_key": "pr-title", "matrix": object{}, "reason": "the recorder's job joins no inventory job", "repository": "cybermonklabs/legion", "selection_rule": "unbounded",
					"source_job_instance_id": job, "source_run_attempt": 1, "source_run_id": "81001", "status": "incomplete", "trace_id": trace, "workflow_path": ".github/workflows/ci.yaml",
					"workflow_revision": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"},
				request, response)
		})
	}
	t.Run("null I accepted for an unjoined job", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		unjoined(f, nil)
		f.accepts()
	})
	t.Run("an I named for an unjoined job", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		unjoined(f, "81102")
		f.refuses("null I allowed only for ambiguous/none job")
	})
	t.Run("null I on an unambiguous job", func(t *testing.T) {
		f := fixtureOf(t, "simulated")
		f.retrace(func(ti *traceInputs) {
			l := ti.reference[1]
			l["inventory_job_id"], l["inventory_job_started_at"], l["inventory_job_started_at_precision_ns"] = nil, nil, nil
		})
		f.refuses("reference inventory source differs from sidecar binding")
	})
}
