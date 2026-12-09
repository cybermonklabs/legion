package main

//ci:builds packages/daemon ./cmd/legion-sim-events every reader assertion executes the standalone binary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var buildDirectory string
var builtReader = sync.OnceValues(func() (string, error) {
	path := filepath.Join(buildDirectory, "legion-sim-events")
	cmd := exec.Command("go", "build", "-p=1", "-o", path, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("reader build: %w\n%s", err, out)
	}
	return path, nil
})

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "independent-events-build-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	buildDirectory = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type fixture struct {
	t             *testing.T
	dir           string
	header        object
	events        []object
	report        object
	mode          string
	withoutReport bool
	// flags replaces a flag's path; an empty path leaves the flag out.
	flags map[string]string
	// open is each job a reader-only control leaves running at the boundary (closeOpen).
	open []object
}

func fixtureOf(t *testing.T, mode string) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/writer")); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, mode: mode, flags: map[string]string{}}
	data, err := os.ReadFile(filepath.Join(dir, mode+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		m := asObject(parseJSON(line, "test stream"), "test stream")
		if i == 0 {
			f.header = m
		} else {
			f.events = append(f.events, m)
		}
	}
	f.report = f.doc(mode + ".report.json")
	return f
}
func (f *fixture) path(name string) string { return filepath.Join(f.dir, name) }
func (f *fixture) doc(name string) object {
	b, err := os.ReadFile(f.path(name))
	if err != nil {
		f.t.Fatal(err)
	}
	return asObject(parseJSON(b, name), name)
}
func (f *fixture) put(name string, m any) string {
	f.t.Helper()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	if strings.HasSuffix(name, ".jsonl") {
		b, err = json.Marshal(m)
		if err != nil {
			f.t.Fatal(err)
		}
	}
	b = append(b, '\n')
	if err := os.WriteFile(f.path(name), b, 0o644); err != nil {
		f.t.Fatal(err)
	}
	return digest(b)
}
func cloneObject(m object) object {
	b, _ := json.Marshal(m)
	return asObject(parseJSON(b, "clone"), "clone")
}
func (f *fixture) event(kind string, n int) object {
	for _, e := range f.events {
		if e["kind"] == kind {
			if n == 0 {
				return e
			}
			n--
		}
	}
	f.t.Fatalf("fixture lacks %s event %d", kind, n)
	return nil
}
func ep(e object) object { return asObject(e["payload"], "test payload") }
func (f *fixture) save() {
	inputs := object{}
	for _, k := range strings.Fields(headerInputs) {
		inputs[k] = f.header[k]
	}
	old := f.header["run_identity"].(string)
	id := digest(canonical(inputs))
	f.header["run_identity"] = id
	ids := map[string]string{}
	for i, e := range f.events {
		oldID, _ := e["event_id"].(string)
		if oldID != "" {
			ids[oldID] = fmt.Sprintf("%s/%d", id, i+1)
		}
	}
	var rewrite func(any) any
	rewrite = func(v any) any {
		switch x := v.(type) {
		case string:
			if y, ok := ids[x]; ok {
				return y
			}
			if strings.HasPrefix(x, old+"/") {
				return id + strings.TrimPrefix(x, old)
			}
			return x
		case object:
			for k, v := range x {
				x[k] = rewrite(v)
			}
			return x
		case []any:
			for i, v := range x {
				x[i] = rewrite(v)
			}
			return x
		default:
			return v
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.Encode(f.header)
	for i, e := range f.events {
		rewrite(e)
		e["event_id"] = fmt.Sprintf("%s/%d", id, i+1)
		e["sequence"] = i + 1
		e["run_identity"] = id
		enc.Encode(e)
	}
	if err := os.WriteFile(f.path("changed.jsonl"), b.Bytes(), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.report["run_identity"] = id
	f.report["mode"] = f.header["mode"]
	f.report["api_projection"] = f.header["api_projection"]
	f.put("changed.report.json", f.report)
}
func (f *fixture) args() []string {
	p := func(s string) string { return f.path("inputs/" + s) }
	pairs := [][2]string{{"--manifest", p("manifest.json")}, {"--raw-dir", f.path("raw")}, {"--runner-policy", p("runner-policy.json")}, {"--cancellation-policy", p("cancellation-policy.json")}}
	if f.header["api_projection"] == "full" {
		pairs = append(pairs, [][2]string{{"--request-input", f.path(f.mode + ".request.json")}, {"--traces", p("traces.json")}, {"--trace-bindings", p("trace-bindings.json")},
			{"--trace-reference", p("trace-reference.jsonl")}, {"--recorded-observations", p("traces.json")}, {"--recorded-observation-bindings", p("trace-bindings.json")},
			{"--recorded-reference", p("trace-reference.jsonl")}, {"--background", p("background.json")}, {"--limits", p("limits.json")}}...)
	}
	if !f.withoutReport {
		pairs = append(pairs, [2]string{"--report", f.path("changed.report.json")})
	}
	a := []string{"validate"}
	for _, kv := range pairs {
		value, given := f.flags[kv[0]]
		if !given {
			value = kv[1]
		}
		if value != "" {
			a = append(a, kv[0], value)
		}
	}
	return append(a, f.path("changed.jsonl"))
}
func (f *fixture) run() (string, int) {
	f.t.Helper()
	f.save()
	bin, err := builtReader()
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(bin, f.args()...)
	data, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			f.t.Fatal(err)
		}
	}
	return string(data), code
}
func (f *fixture) refuses(want string) {
	f.t.Helper()
	out, code := f.run()
	if code != 1 || !strings.Contains(out, want) {
		f.t.Fatalf("want refusal %q; exit %d\n%s", want, code, out)
	}
}
func (f *fixture) accepts() object {
	f.t.Helper()
	out, code := f.run()
	if code != 3 {
		f.t.Fatalf("want valid but accounting integration incomplete (3), exit %d\n%s", code, out)
	}
	return asObject(parseJSON([]byte(out), "reader metrics"), "reader metrics")
}
func (f *fixture) dropKinds(kinds ...string) {
	kept := f.events[:0]
	removed := map[string]bool{}
	for _, e := range f.events {
		if in(e["kind"].(string), kinds...) {
			removed[e["event_id"].(string)] = true
			continue
		}
		kept = append(kept, e)
	}
	f.events = kept
	for _, e := range f.events {
		if c, ok := e["cause_event_id"].(string); ok && removed[c] {
			e["cause_event_id"] = nil
			e["source_event_id"] = "controlled-reader-only-root"
		}
	}
}
func (f *fixture) insertBefore(kind string, e object) {
	for i, r := range f.events {
		if r["kind"] == kind {
			f.events = append(f.events, nil)
			copy(f.events[i+1:], f.events[i:])
			f.events[i] = e
			return
		}
	}
	f.t.Fatal("insert kind absent")
}
func (f *fixture) newEvent(kind string, at int64, p object) object {
	return object{"record_type": "event", "schema_version": 1, "run_identity": f.header["run_identity"], "event_id": "", "sequence": 1, "kind": kind, "sim_at_ns": strconv.FormatInt(at, 10), "recorded_at": nil, "source_event_id": "controlled-reader-only-root", "cause_event_id": nil, "provenance": "simulated", "repository": "cybermonklabs/legion", "base_branch": "main", "payload": p}
}

// traceInputs are the fixture's trace manifest, bindings, raw reference lines (the header first)
// and sidecar, which both trace roles share.
type traceInputs struct {
	manifest, bindings, sidecar object
	reference                   []object
}

// retrace writes the trace inputs back after mutate and recomputes every digest that names them,
// so a semantic mutation is refused for what it changes, never as a mere stale digest.
func (f *fixture) retrace(mutate func(*traceInputs)) {
	f.t.Helper()
	ti := &traceInputs{manifest: f.doc("inputs/traces.json"), bindings: f.doc("inputs/trace-bindings.json"), sidecar: f.doc(f.mode + ".request.json")}
	data, err := os.ReadFile(f.path("inputs/trace-reference.jsonl"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		ti.reference = append(ti.reference, asObject(parseJSON(line, "reference"), "reference"))
	}
	mutate(ti)
	manifest := f.put("inputs/traces.json", ti.manifest)
	ti.bindings["trace_manifest_digest"] = manifest
	bindings := f.put("inputs/trace-bindings.json", ti.bindings)
	reference := f.putLines("inputs/trace-reference.jsonl", ti.reference)
	for _, role := range []string{"templates", "recorded_observations"} {
		if r, ok := ti.sidecar[role].(object); ok {
			r["manifest_digest"], r["bindings_digest"], r["reference_digest"] = manifest, bindings, reference
		}
	}
	f.header["request_input_digest"] = f.put(f.mode+".request.json", ti.sidecar)
}

// putLines writes one compact JSON object a line and answers the file's digest.
func (f *fixture) putLines(name string, lines []object) string {
	f.t.Helper()
	var b bytes.Buffer
	for _, l := range lines {
		line, err := json.Marshal(l)
		if err != nil {
			f.t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	if err := os.WriteFile(f.path(name), b.Bytes(), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return digest(b.Bytes())
}

// policy rewrites one of the original policy files and the header digest that names it.
func (f *fixture) policy(name, key string, mutate func(object)) {
	f.t.Helper()
	p := f.doc("inputs/" + name)
	mutate(p)
	f.header[key] = f.put("inputs/"+name, p)
}

// putRaw writes one raw file and names its digest in raw.json, as the collector's manifest does;
// nil data removes the file and its entry.
func (f *fixture) putRaw(name string, data []byte) {
	f.t.Helper()
	path := f.path("raw/" + name)
	m := f.doc("raw/raw.json")
	files := asObject(m["files"], "files")
	if data == nil {
		os.Remove(path)
		delete(files, name)
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			f.t.Fatal(err)
		}
		files[name] = digest(data)
	}
	f.put("raw/raw.json", m)
}

func TestTheReaderRefuses(t *testing.T) {
	t.Run("reader-only lifecycle controls", testLifecycleRefusals)
	t.Run("deadline cancellation and boundary controls", testCausalityRefusals)
	t.Run("captured hold waits", func(t *testing.T) { testHoldRefusals(t, collectedRaw(t)) })
	t.Run("report peak intervals", testPeakIntervalRows)
	t.Run("strict nested producer objects", testNestedRows)
	t.Run("gated producer inputs", testGatedRows)
	rows := []struct {
		name, want string
		mutate     func(*fixture)
	}{
		{"two copies one identity", "copy identity collision", func(f *fixture) {
			ep(f.event("ready_arrival", 1))["arrival_copy_id"] = ep(f.event("ready_arrival", 0))["arrival_copy_id"]
		}},
		{"manifest copy no ready_arrival", "lacks ready_arrival", func(f *fixture) {
			cut := f.event("ready_arrival", 1)["event_id"]
			var kept []object
			for _, e := range f.events {
				if e["event_id"] == cut {
					break
				}
				kept = append(kept, e)
			}
			kept = append(kept, f.event("boundary_snapshot", 0))
			f.events = kept
		}},
		{"cause names later event", "not an earlier event", func(f *fixture) { f.events[2]["cause_event_id"] = f.events[10]["event_id"] }},
		{"group resolved twice", "resolved twice", func(f *fixture) {
			e := cloneObject(f.event("group_checks_completed", 0))
			e["event_id"] = ""
			f.insertBefore("run_completed", e)
		}},
		{"state-driven request twice", "counted twice", func(f *fixture) {
			e := cloneObject(f.event("request_started", 0))
			e["event_id"] = ""
			f.insertBefore("response_received", e)
		}},
		{"raw directory lacks a source job the stream names", "raw directory lacks source_job_id 91101", func(f *fixture) {
			name := "capacity/cybermonklabs__oh-my-pi/jobs/91001.jsonl"
			page := f.doc("raw/" + name)
			page["jobs"], page["total_count"] = []any{}, 0
			line, _ := json.Marshal(page)
			f.putRaw(name, append(line, '\n'))
		}},
		{"full projection omitting an API source", "--background: missing input; expected sha256", func(f *fixture) { f.flags["--background"] = "" }},
		{"stale schema_version", "schema_version", func(f *fixture) { f.header["schema_version"] = 2 }},
		{"stale contract reference", "contract_artifact_ref", func(f *fixture) {
			f.header["contract_artifact_ref"] = "dispatch://ACME-1/artifact/event-contract-md@v11"
		}},
		{"sequence gap", "sequence", func(f *fixture) { f.events[3]["sequence"] = 999 }},
		{"oh-my-pi occupancy interval omitted", "occupancy interval missing", func(f *fixture) {
			var kept []object
			for _, e := range f.events {
				if e["repository"] != "cybermonklabs/oh-my-pi" {
					kept = append(kept, e)
				}
			}
			f.events = kept
		}},
		{"terminal copy outcome omitted", "lacks terminal copy_outcome", func(f *fixture) { f.dropKinds("copy_outcome") }},
		{"two copy outcomes", "copy resolved twice", func(f *fixture) {
			e := cloneObject(f.event("copy_outcome", 0))
			e["event_id"] = ""
			f.insertBefore("background_api_activity", e)
		}},
		{"wrong repository pool", "wrong-repository pool", func(f *fixture) { ep(f.event("job_started", 0))["repository"] = "acme/wrong" }},
		{"undeclared pool", "undeclared pool", func(f *fixture) { ep(f.event("job_started", 0))["pool_id"] = "undeclared" }},
		{"selected dependency no attempt counted skipped", "no attempt counted as skipped", func(f *fixture) {
			ep(f.event("job_ready", 1))["dependency_ids"] = []any{"missing-selected-attempt"}
			ep(f.event("job_ended", 0))["outcome"] = "skipped"
		}},
		{"required context two instances", "mapped to two instances", func(f *fixture) {
			checks := list(ep(f.event("group_created", 0))["required_checks"], "checks")
			a := asObject(checks[0], "check")
			b := asObject(checks[1], "check")
			a["job_instance_ids"] = append(list(a["job_instance_ids"], "jobs"), list(b["job_instance_ids"], "jobs")[0])
		}},
		{"required context another name", "differently named job", func(f *fixture) {
			checks := list(ep(f.event("group_created", 0))["required_checks"], "checks")
			asObject(checks[0], "check")["job_instance_ids"] = asObject(checks[1], "check")["job_instance_ids"]
		}},
		{"empty check list null manifest", "required_check_manifest_version", func(f *fixture) {
			p := ep(f.event("group_created", 0))
			p["required_checks"] = []any{}
			p["required_check_manifest_version"] = nil
		}},
		{"pending check future conclusion", "future", func(f *fixture) {
			p := ep(f.event("group_checks_completed", 0))
			asObject(list(p["required_checks"], "checks")[0], "check")["observed_state"] = "pending"
		}},
		{"missing check failed before deadline", "group failed early", func(f *fixture) {
			p := ep(f.event("group_checks_completed", 0))
			for _, x := range list(p["required_checks"], "checks") {
				c := asObject(x, "check")
				c["observed_state"] = "pending"
				c["conclusion"] = nil
				c["completion_event_id"] = nil
			}
			p["group_outcome"] = "failed"
			f.dropKinds("check_reported")
		}},
		{"required bounded-content property missing", "content_creating_units", func(f *fixture) { delete(ep(f.event("background_api_activity", 0)), "content_creating_units") }},
		{"capacity projection disabled", "capacity purpose requires full", func(f *fixture) { f.header["api_projection"] = "not_requested" }},
		{"full projection API source null", "background_manifest_digest", func(f *fixture) { f.header["background_manifest_digest"] = nil }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := fixtureOf(t, "simulated")
			row.mutate(f)
			if row.name == "sequence gap" {
				f.save()
				bin, _ := builtReader()
				f.events[3]["sequence"] = 999
				data, _ := os.ReadFile(f.path("changed.jsonl"))
				lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
				m := asObject(parseJSON(lines[4], "event"), "event")
				m["sequence"] = 999
				lines[4], _ = json.Marshal(m)
				os.WriteFile(f.path("changed.jsonl"), append(bytes.Join(lines, []byte{'\n'}), '\n'), 0o644)
				out, err := exec.Command(bin, f.args()...).CombinedOutput()
				if err == nil || !bytes.Contains(out, []byte("sequence")) {
					t.Fatalf("sequence mutant: %v %s", err, out)
				}
				return
			}
			f.refuses(row.want)
		})
	}
	for _, key := range strings.Fields(headerInputs + " initial_queue_settings dropped_predecessor_link_count jump_inference_status") {
		t.Run("header removed "+key, func(t *testing.T) { f := fixtureOf(t, "simulated"); delete(f.header, key); f.refuses(key) })
	}
}

func TestTheReaderAccepts(t *testing.T) {
	t.Run("reader-only lifecycle controls", testLifecycleAcceptance)
	t.Run("deadline and boundary controls", testCausalityAcceptance)
	t.Run("captured hold intrinsic time", func(t *testing.T) { testHoldAcceptance(t, collectedRaw(t)) })
	t.Run("independent accounting arithmetic", testIndependentAccountingArithmetic)
	t.Run("modeled caller report comparisons", testModeledReportRows)
	t.Run("performance applicability", testPerformanceRows)
	for _, mode := range []string{"recorded", "simulated"} {
		t.Run("actual committed writer "+mode, func(t *testing.T) {
			f := fixtureOf(t, mode)
			r := f.accepts()
			if integer(r["arrivals"], "arrivals") != 2 || integer(r["merged"], "merged") != 2 {
				t.Fatalf("copy metrics %v", r)
			}
			b := asObject(list(r["budgets"], "budgets")[0], "budget")
			if integer(b["raw_requests"], "raw_requests") != 5 || integer(b["charged_rest_units"], "charged_rest_units") != 5 || asObject(b["rolling_peak"], "peak")["units_or_bound"] != "5" || b["verdict"] != "pass" {
				t.Fatalf("independent metrics %v", b)
			}
			t.Log("exit 3; 5 raw, 5 REST, exact rolling peak 5, budget pass; product accounting integration incomplete")
		})
	}
}

func TestTheReaderReadsTheRawDirectoryAsCollected(t *testing.T) {
	t.Run("committed raw directory through build and capacity inputs", collectAndValidate)
	t.Run("committed collector capture", func(t *testing.T) { fixtureOf(t, "recorded").accepts() })
}

func sortedEvents(f *fixture) {
	sort.SliceStable(f.events, func(i, j int) bool {
		return ns(f.events[i]["sim_at_ns"], "sim_at_ns") < ns(f.events[j]["sim_at_ns"], "sim_at_ns")
	})
}
