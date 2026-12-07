package compare_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/compare"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The fixture week: acme/widgets, its ci.yaml, and the two traces of the hand-written export under
// testdata/ (observations.json, observation-bindings.json, reference.jsonl): trace-7001-build, the
// anchored job 71001 of pull_request run 7001 (proven at workflow revision c…), and
// trace-7002-build, the timestamp-fallback job 72001 of merge_group run 7002 (proven at d…).
const (
	repo       = "acme/widgets"
	ciWorkflow = ".github/workflows/ci.yaml"
	traceA     = "trace-7001-build"
	traceB     = "trace-7002-build"
	traceC     = "trace-7001-test"
	uuidA      = "0b6f3c1e-4a2d-4c5e-9f10-2a3b4c5d6e71"
	uuidC      = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
)

var (
	spanFrom = utc("2026-11-23T00:00:00Z")
	spanEnd  = utc("2026-11-30T00:00:00Z")
	// startA and startB are the inventory origins I of jobs 71001 and 72001.
	startA = utc("2026-11-23T10:00:00Z")
	startB = utc("2026-11-24T09:30:00Z")

	coreBudget    = capacity.BudgetKey{OwnerKind: "actions_repository", OwnerID: repo, Resource: "core"}
	graphQLBudget = capacity.BudgetKey{OwnerKind: "actions_repository", OwnerID: repo, Resource: "graphql"}
	// webhookBudget is the webhook canceller's budget in the combined test: the core budget of the
	// App installation its caller names, whose calls the cancellation policy bounds.
	webhookBudget = capacity.BudgetKey{OwnerKind: "app_installation", OwnerID: "100000002", Resource: "core"}

	revisionA = strings.Repeat("c", 40)
	revisionB = strings.Repeat("d", 40)
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

// ns is an instant as integer epoch nanoseconds, the unit of an instant's row.
func ns(t time.Time) int64 { return t.UnixNano() }

// fixtureInput is the capacity input of the fixture week: acme/widgets, a project repository, with
// run 7001 (a pull request's run of ci.yaml at head a…, created 2026-11-23T09:59:30Z for pull
// request 5, opened 5 s before it, proven at workflow revision c…) and its jobs 71001 `build`
// (created 09:59:40, started 10:00:00, completed 10:05:00) and 71002 `lint`, which no trace records
// (created 09:59:40, started 10:00:10, completed 10:02:00), and run 7002 (a merge group's run at
// head b…, created 2026-11-24T09:29:30Z, proven at d…) and its job 72001 `build (ubuntu-24.04)`
// (created 09:29:45, started 09:30:00, completed 09:40:00). ci.yaml at c… and at d… starts both
// events.
func fixtureInput() capacity.Inputs {
	success, runner := "success", "runner-1"
	job := func(id, run int64, name, created, started, completed string) raw.Job {
		c, s, e := utc(created), utc(started), utc(completed)
		step := raw.Step{Number: 1, Name: "Run " + name, Status: "completed", Conclusion: &success, Started: &s, Completed: &e}
		return raw.Job{ID: id, Name: name, RunID: run, Attempt: 1, Created: &c, Started: &s, Completed: &e, Status: "completed", Conclusion: &success,
			RunnerName: &runner, Labels: []string{"ubuntu-24.04"}, Steps: []raw.Step{step}}
	}
	ciA := "on: [pull_request, merge_group]\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo build\n  lint:\n    runs-on: ubuntu-24.04\n" +
		"    steps:\n      - run: echo lint\n"
	ciB := "on: [pull_request, merge_group]\njobs:\n  build:\n    strategy:\n      matrix:\n        os: [ubuntu-24.04]\n    runs-on: ${{ matrix.os }}\n" +
		"    steps:\n      - run: echo build\n"
	group := "gh-readonly-queue/main/pr-5-" + strings.Repeat("e", 40)
	r := &raw.CapacityRepository{
		Coverage:      &raw.CapacityCoverage{Repository: repo},
		DefaultBranch: "main",
		Pulls: map[int]raw.PullRequest{5: {Number: 5, State: "open", HeadRef: "feature", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", BaseRepo: repo,
			HeadRepo: repo, DefaultBranch: "main", Created: utc("2026-11-23T09:59:25Z"), Updated: utc("2026-11-23T09:59:25Z")}},
		Runs: []raw.Run{
			{ID: 7001, Name: "CI", Event: "pull_request", Path: ciWorkflow, HeadBranch: "feature", HeadSHA: strings.Repeat("a", 40), Status: "completed",
				Conclusion: "success", Attempt: 1, Created: utc("2026-11-23T09:59:30Z"), Started: utc("2026-11-23T09:59:30Z"), Updated: utc("2026-11-23T10:06:00Z"),
				PullRequests: []int{5}},
			{ID: 7002, Name: "CI", Event: "merge_group", Path: ciWorkflow, HeadBranch: group, HeadSHA: strings.Repeat("b", 40), Status: "completed", Conclusion: "success",
				Attempt: 1, Created: utc("2026-11-24T09:29:30Z"), Started: utc("2026-11-24T09:29:30Z"), Updated: utc("2026-11-24T09:45:00Z"),
				Group: &raw.QueueGroup{Base: "main", PullRequest: 5, BaseSHA: strings.Repeat("e", 40)}},
		},
		Jobs: map[int64][]raw.Job{
			7001: {job(71001, 7001, "build", "2026-11-23T09:59:40Z", "2026-11-23T10:00:00Z", "2026-11-23T10:05:00Z"),
				job(71002, 7001, "lint", "2026-11-23T09:59:40Z", "2026-11-23T10:00:10Z", "2026-11-23T10:02:00Z")},
			7002: {job(72001, 7002, "build (ubuntu-24.04)", "2026-11-24T09:29:45Z", "2026-11-24T09:30:00Z", "2026-11-24T09:40:00Z")},
		},
		Sources: []raw.SourceFile{{Repository: repo, Revision: revisionA, Path: ciWorkflow, Content: &ciA}, {Repository: repo, Revision: revisionB, Path: ciWorkflow, Content: &ciB}},
	}
	proven := func(run int64, event, revision string) selection.Provenance {
		return selection.Provenance{Repository: repo, Run: run, Attempt: 1, Event: event, Workflow: ciWorkflow, Status: selection.Exact,
			WorkflowRevision: &selection.Revision{Commit: revision, Source: "controlled"}}
	}
	facts := &selection.Facts{Provenance: []selection.Provenance{proven(7001, "pull_request", revisionA), proven(7002, "merge_group", revisionB)},
		Paths: []selection.RunPaths{}}
	return capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{repo: r}, Selection: map[string]*selection.Facts{repo: facts}}
}

// selectionOf is the historical workload's selection document of in (task cr-select).
func selectionOf(t *testing.T, in capacity.Inputs) selection.Document {
	t.Helper()
	doc, err := selection.SelectRecorded(in.Repositories, in.Selection, selection.SelectionInput{}, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// export is a mutable copy of one export's three files: its trace manifest, its bindings file, and
// its raw reference file's lines (the header first), each JSON object a map with its numbers kept
// exact.
type export struct {
	manifest map[string]any
	bindings map[string]any
	lines    []map[string]any
}

func decodeExact(t *testing.T, data []byte, v any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		t.Fatal(err)
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// fixtureExport is the hand-written export under testdata/.
func fixtureExport(t *testing.T) *export {
	t.Helper()
	e := &export{}
	decodeExact(t, testdata(t, "observations.json"), &e.manifest)
	decodeExact(t, testdata(t, "observation-bindings.json"), &e.bindings)
	for _, line := range bytes.Split(bytes.TrimSuffix(testdata(t, "reference.jsonl"), []byte("\n")), []byte("\n")) {
		var l map[string]any
		decodeExact(t, line, &l)
		e.lines = append(e.lines, l)
	}
	return e
}

func (e *export) clone(t *testing.T) *export {
	t.Helper()
	out := &export{}
	decodeExact(t, encode(t, e.manifest), &out.manifest)
	decodeExact(t, encode(t, e.bindings), &out.bindings)
	for _, l := range e.lines {
		var c map[string]any
		decodeExact(t, encode(t, l), &c)
		out.lines = append(out.lines, c)
	}
	return out
}

func number(v int64) json.Number { return json.Number(strconv.FormatInt(v, 10)) }

func seqOf(m map[string]any) string {
	switch v := m["request_seq"].(type) {
	case json.Number:
		return v.String()
	case string:
		return v
	}
	return ""
}

func (e *export) job(t *testing.T, trace string) map[string]any {
	t.Helper()
	for _, j := range e.manifest["jobs"].([]any) {
		if m := j.(map[string]any); m["trace_id"] == trace {
			return m
		}
	}
	t.Fatalf("the export holds no trace %s", trace)
	return nil
}

func (e *export) request(t *testing.T, trace string, seq int64) map[string]any {
	t.Helper()
	for _, r := range e.job(t, trace)["requests"].([]any) {
		if m := r.(map[string]any); seqOf(m) == strconv.FormatInt(seq, 10) {
			return m
		}
	}
	t.Fatalf("trace %s holds no request %d", trace, seq)
	return nil
}

func (e *export) binding(t *testing.T, trace string) map[string]any {
	t.Helper()
	for _, b := range e.bindings["jobs"].([]any) {
		if m := b.(map[string]any); m["trace_id"] == trace {
			return m
		}
	}
	t.Fatalf("the bindings hold no trace %s", trace)
	return nil
}

// line is the reference line of the event.
func (e *export) line(t *testing.T, trace string, seq int64, event string) map[string]any {
	t.Helper()
	for _, l := range e.lines[1:] {
		if l["trace_id"] == trace && seqOf(l) == strconv.FormatInt(seq, 10) && l["event"] == event {
			return l
		}
	}
	t.Fatalf("the reference holds no %s %d of trace %s", event, seq, trace)
	return nil
}

// linesOf is each reference line of trace.
func (e *export) linesOf(trace string) []map[string]any {
	var out []map[string]any
	for _, l := range e.lines[1:] {
		if l["trace_id"] == trace {
			out = append(out, l)
		}
	}
	return out
}

func without(items []any, drop func(map[string]any) bool) []any {
	out := []any{}
	for _, item := range items {
		if !drop(item.(map[string]any)) {
			out = append(out, item)
		}
	}
	return out
}

// dropRequest takes request seq out of trace's manifest job and its binding's request_steps.
func (e *export) dropRequest(t *testing.T, trace string, seq int64) {
	t.Helper()
	match := func(m map[string]any) bool { return seqOf(m) == strconv.FormatInt(seq, 10) }
	job, b := e.job(t, trace), e.binding(t, trace)
	job["requests"], b["request_steps"] = without(job["requests"].([]any), match), without(b["request_steps"].([]any), match)
}

// dropLines takes each reference line drop holds out of the file, its header kept.
func (e *export) dropLines(drop func(map[string]any) bool) {
	kept := e.lines[:1]
	for _, l := range e.lines[1:] {
		if !drop(l) {
			kept = append(kept, l)
		}
	}
	e.lines = kept
}

// dropTrace takes trace's job, binding and lines out of the export.
func (e *export) dropTrace(trace string) {
	match := func(m map[string]any) bool { return m["trace_id"] == trace }
	e.manifest["jobs"] = without(e.manifest["jobs"].([]any), match)
	e.bindings["jobs"] = without(e.bindings["jobs"].([]any), match)
	e.dropLines(match)
}

// setRequests makes requests trace's requests, each request's step __run.
func (e *export) setRequests(t *testing.T, trace string, requests []map[string]any) {
	t.Helper()
	var items, steps []any
	for _, r := range requests {
		items = append(items, r)
		steps = append(steps, map[string]any{"request_seq": r["request_seq"], "step_key": "__run"})
	}
	e.job(t, trace)["requests"], e.binding(t, trace)["request_steps"] = items, steps
}

// copyMap is a deep copy of one JSON object.
func copyMap(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	var out map[string]any
	decodeExact(t, encode(t, m), &out)
	return out
}

// stored is an instant as a stored six-fractional-digit UTC timestamp.
func stored(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000") + "Z" }

// files writes the export's three files to a directory of the test's, the bindings naming the
// manifest's SHA-256, and answers their paths.
func (e *export) files(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	manifest := encode(t, e.manifest)
	sum := sha256.Sum256(manifest)
	e.bindings["trace_manifest_digest"] = hex.EncodeToString(sum[:])
	var reference bytes.Buffer
	for _, l := range e.lines {
		reference.Write(encode(t, l))
		reference.WriteByte('\n')
	}
	paths := []string{filepath.Join(dir, "traces.json"), filepath.Join(dir, "trace-bindings.json"), filepath.Join(dir, "reference.jsonl")}
	for i, data := range [][]byte{manifest, encode(t, e.bindings), reference.Bytes()} {
		if err := os.WriteFile(paths[i], data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths[0], paths[1], paths[2]
}

// referenceFile writes the export's raw reference file alone and answers its path.
func (e *export) referenceFile(t *testing.T) string {
	t.Helper()
	_, _, reference := e.files(t)
	return reference
}

// read reads the export's three files with their own strict decoders, holds the reference to the
// others (compare.Pair), and answers them with the manifest's and the bindings file's digests.
func (e *export) read(t *testing.T) (compare.Observations, string, string) {
	t.Helper()
	manifestPath, bindingsPath, referencePath := e.files(t)
	m, manifestDigest, err := capacity.ReadTraceManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	b, bindingsDigest, err := capacity.ReadTraceBindings(bindingsPath, m, manifestDigest)
	if err != nil {
		t.Fatal(err)
	}
	r, err := compare.ReadReference(referencePath)
	if err != nil {
		t.Fatal(err)
	}
	o, err := compare.Pair(m, b, r)
	if err != nil {
		t.Fatal(err)
	}
	return o, manifestDigest, bindingsDigest
}

func (e *export) observations(t *testing.T) compare.Observations {
	t.Helper()
	o, _, _ := e.read(t)
	return o
}

// withAmbiguousJob adds trace-7001-test to the export: run 7001's `test` job, whose inventory join
// is ambiguous (two inventory jobs match it), so its trace is unbounded and its reference line names
// no I; its one request, a core read charged one unit, was made at 2026-11-23T10:00:04Z, a stored
// timestamp with a genuinely null raw offset.
func (e *export) withAmbiguousJob(t *testing.T) *export {
	t.Helper()
	request := copyMap(t, e.request(t, traceB, 1))
	request["offset_ns"], request["response_offset_ns"], request["route"] = nil, nil, "/repos/acme/widgets/pulls/5/files"
	job := map[string]any{"event_name": "pull_request", "job_duration_ns": nil, "job_key": "test", "matrix": map[string]any{}, "repository": repo,
		"requests": []any{request}, "selection_rule": "unbounded", "source_job_instance_id": uuidC, "source_run_attempt": number(1), "source_run_id": "7001",
		"trace_id": traceC, "workflow_path": ciWorkflow}
	binding := map[string]any{"clock_anchor": nil, "coverage": "complete", "inventory_job_id": nil, "inventory_job_started_at": nil, "job_name": nil,
		"job_started_at_source": nil, "join": "ambiguous", "request_steps": []any{map[string]any{"request_seq": number(1), "step_key": "__run"}},
		"run_attempt_started_at": nil, "run_attempt_started_at_source": nil, "trace_id": traceC,
		"timing": map[string]any{"bases": []any{"utc_fallback"}, "join": "ambiguous", "reasons": []any{"two inventory jobs of run 7001 attempt 1 match its rendered name, matrix and runner"},
			"status": "incomplete"}}
	line := copyMap(t, e.line(t, traceA, 3, compare.EventRequest))
	line["trace_id"], line["job_instance_id"], line["observation_id"], line["request_seq"] = traceC, uuidC, uuidC+"/1/start", "1"
	line["join"], line["inventory_job_id"], line["inventory_job_started_at"], line["inventory_job_started_at_precision_ns"] = "ambiguous", nil, nil, nil
	line["stored_at"] = "2026-11-23T10:00:04.000000Z"
	e.manifest["jobs"] = append(e.manifest["jobs"].([]any), job)
	e.bindings["jobs"] = append(e.bindings["jobs"].([]any), binding)
	e.lines = append(e.lines, line)
	return e
}

// playClock drives a job model on a clock of its own over the fixture week: it wakes the model at
// each moment it asks for, in order, and keeps each record it emits at that moment.
type playClock struct {
	now    time.Time
	wakes  []time.Time
	events []sim.CapacityEvent
	gaps   []string
}

func (c *playClock) Now() time.Time                             { return c.now }
func (c *playClock) WakeAt(at time.Time)                        { c.wakes = append(c.wakes, at) }
func (c *playClock) Resolve(string, sim.GroupResolution)        {}
func (c *playClock) Draw(sim.JobKey) *rand.Rand                 { return nil }
func (c *playClock) DrawOf(sim.DrawKind, sim.JobKey) *rand.Rand { return nil }
func (c *playClock) Incomplete(reason string)                   { c.gaps = append(c.gaps, reason) }

func (c *playClock) Emit(ev sim.CapacityEvent) int {
	ev.At = c.now
	c.events = append(c.events, ev)
	return len(c.events) - 1
}

// recordedReport is the product's recorded-schedule play of in over the fixture week: the runs
// capacity.RecordedSchedule plays, checked against their proven workflow revisions, played by
// jobs.Recorded at their recorded moments.
func recordedReport(t *testing.T, in capacity.Inputs) *sim.CapacityReport {
	t.Helper()
	play, err := capacity.RecordedSchedule(in, selectionOf(t, in), spanFrom, spanEnd)
	if err != nil {
		t.Fatal(err)
	}
	clock := &playClock{now: spanFrom}
	model := jobs.NewRecorded(play)
	model.Begin(clock)
	for len(clock.wakes) > 0 {
		slices.SortFunc(clock.wakes, time.Time.Compare)
		at := clock.wakes[0]
		clock.wakes = slices.DeleteFunc(clock.wakes, func(w time.Time) bool { return w.Equal(at) })
		if !at.Before(spanEnd) {
			break
		}
		clock.now = at
		model.Wake(clock)
	}
	return &sim.CapacityReport{Mode: sim.ModeRecordedSchedule, Events: clock.events, Incomplete: clock.gaps}
}

// account is the product's API accounting of contributions under mode at recorded load over the
// fixture week.
func account(t *testing.T, mode sim.CapacityMode, contributions []capacity.TraceContribution, bg capacity.BackgroundManifest, limits capacity.LimitManifest,
	cancels []capacity.SimulatedCancel, policy capacity.CancellationPolicy) capacity.Accounting {
	t.Helper()
	a, err := capacity.Account(capacity.AccountingInputs{Mode: string(mode), From: spanFrom, End: spanEnd, CohortFrom: spanFrom, CohortEnd: spanEnd,
		Contributions: contributions, Cancels: cancels, Background: bg, Limits: limits, Cancellation: policy})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// recordedStream is the product's recorded-schedule run of the fixture week over in: its recorded
// play (recordedReport), each traced job instance placed from templates, bound to in
// (capacity.BindTraces, capacity.TraceSet.Place), and the run's accounting under bg and limits.
func recordedStream(t *testing.T, in capacity.Inputs, templates *export, bg capacity.BackgroundManifest, limits capacity.LimitManifest) compare.Stream {
	t.Helper()
	report := recordedReport(t, in)
	o, manifestDigest, bindingsDigest := templates.read(t)
	set, err := capacity.BindTraces(in, o.Manifest, manifestDigest, o.Bindings, bindingsDigest, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	contributions, err := set.Place(string(sim.ModeRecordedSchedule), jobs.TracedInstances(report, map[string]bool{repo: true}))
	if err != nil {
		t.Fatal(err)
	}
	return compare.StreamOf(report, spanFrom, spanEnd, contributions, account(t, sim.ModeRecordedSchedule, contributions, bg, limits, nil, capacity.CancellationPolicy{}))
}

// play is one traced request a hand-built stream plays: its trace and sequence, its instant, and
// its response's (nil for none).
type play struct {
	trace    string
	seq      int64
	at       time.Time
	response *time.Time
}

func requestOf(t *testing.T, m capacity.TraceManifest, trace string, seq int64) capacity.TraceRequest {
	t.Helper()
	for _, job := range m.Jobs {
		for _, r := range job.Requests {
			if job.TraceID == trace && r.RequestSeq == seq {
				return r
			}
		}
	}
	t.Fatalf("the manifest holds no request %d of trace %s", seq, trace)
	return capacity.TraceRequest{}
}

// playedStream is a stream of mode over the fixture week that plays each request of plays, its
// charge as m holds it, and whose accounting under bg and limits (with cancels under policy) is the
// product's.
func playedStream(t *testing.T, mode sim.CapacityMode, m capacity.TraceManifest, plays []play, bg capacity.BackgroundManifest, limits capacity.LimitManifest,
	cancels []capacity.SimulatedCancel, policy capacity.CancellationPolicy) compare.Stream {
	t.Helper()
	var placed []capacity.PlacedRequest
	for _, p := range plays {
		placed = append(placed, capacity.PlacedRequest{TraceID: p.trace, RequestSeq: p.seq, At: p.at, ResponseAt: p.response, Request: requestOf(t, m, p.trace, p.seq)})
	}
	contributions := []capacity.TraceContribution{{Instance: "copy-1/build", Repository: repo, Status: capacity.ContributionComplete, Requests: placed}}
	return compare.StreamOf(&sim.CapacityReport{Mode: mode}, spanFrom, spanEnd, contributions, account(t, mode, contributions, bg, limits, cancels, policy))
}

// shifted is each request of the fixture's two traces played by after its recorded instant, its
// response the same, as an instance at a simulated start plays it.
func shifted(after time.Duration) []play {
	at := func(base time.Time, offset int64) time.Time { return base.Add(time.Duration(offset) + after) }
	response := func(base time.Time, offset int64) *time.Time { return new(at(base, offset)) }
	return []play{
		{traceA, 1, at(startA, 3000000123), response(startA, 3250000000)},
		{traceA, 2, at(startA, 3000000987), nil},
		{traceA, 3, at(startA, -750000000), response(startA, -600000000)},
		{traceB, 1, at(startB, 2000000000), response(startB, 2100000000)},
		{traceB, 2, at(startB, 60500000000), response(startB, 60900000000)},
	}
}

// simulatedStream is the product's simulated-historical play of the fixture's two traced jobs: one
// instance of job 71001 and one of job 72001, each started after its source's recorded start, each
// placed from templates on its own simulated clock (capacity.TraceSet.Place under simulated
// historical mode, its requests' parts from their steps), with the run's accounting under bg and
// limits.
func simulatedStream(t *testing.T, in capacity.Inputs, templates *export, after time.Duration, bg capacity.BackgroundManifest, limits capacity.LimitManifest) compare.Stream {
	t.Helper()
	report := &sim.CapacityReport{Mode: sim.ModeSimulatedHistorical}
	for _, source := range []struct {
		run, job      int64
		event         string
		revision      string
		recordedStart time.Time
	}{{7001, 71001, "pull_request", revisionA, startA}, {7002, 72001, "merge_group", revisionB, startB}} {
		id := "copy-1/run-" + strconv.FormatInt(source.run, 10)
		start := source.recordedStart.Add(after)
		report.Events = append(report.Events,
			sim.CapacityEvent{Kind: sim.EventWorkflowCreated, At: start.Add(-time.Minute), Repo: repo, Run: &sim.RunRecord{Run: id, Attempt: id + "/1", Number: 1,
				Event: source.event, Workflow: ciWorkflow, Revision: source.revision, SourceRun: source.run}},
			sim.CapacityEvent{Kind: sim.EventJobStarted, At: start, Repo: repo, Job: &sim.JobRecord{Instance: id + "/build", Attempt: id + "/1", Workflow: ciWorkflow,
				Key: "build", StartedAt: start, Source: &sim.JobSource{RunID: source.run, RunAttempt: 1, JobID: source.job}}})
	}
	o, manifestDigest, bindingsDigest := templates.read(t)
	set, err := capacity.BindTraces(in, o.Manifest, manifestDigest, o.Bindings, bindingsDigest, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	contributions, err := set.Place(string(sim.ModeSimulatedHistorical), jobs.TracedInstances(report, map[string]bool{repo: true}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range contributions {
		if c.Status != capacity.ContributionComplete {
			t.Fatalf("instance %s's simulated placement is %s: %v", c.Instance, c.Status, c.Reasons)
		}
	}
	return compare.StreamOf(report, spanFrom, spanEnd, contributions, account(t, sim.ModeSimulatedHistorical, contributions, bg, limits, nil, capacity.CancellationPolicy{}))
}

func fixtureLimits(t *testing.T) capacity.LimitManifest {
	t.Helper()
	m, _, err := capacity.ReadLimitManifest(filepath.Join("testdata", "limits.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// evidenceRef is a fixed evidence reference with its RFC 8785 digest.
const evidenceRef = `{"digest":"sha256:b9f7b32457be92db6d91f36146eb0b08b21370dfeea977b314b41315dec3e49c","files":[{"artifact":"acme/webhook-cancel-calls",` +
	`"digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","version":"3"}]}`

// coverage is one interval of observation coverage over [start, end) with its status and gaps.
func coverage(start, end, status string, gaps ...string) string {
	return fmt.Sprintf(`{"basis":"per_call_log","end":%q,"evidence_ref":%s,"gaps":[%s],"start":%q,"status":%q}`, end, evidenceRef, strings.Join(gaps, ","), start, status)
}

// weekCovered is coverage complete over the whole fixture week.
var weekCovered = "[" + coverage("2026-11-23T00:00:00Z", "2026-11-30T00:00:00Z", "complete") + "]"

// observed is one observed event of a caller at at: requests requests, each charged one unit.
func observed(at string, requests int64) string {
	return fmt.Sprintf(`{"at":%q,"charge_class":"charged_rest","charge_upper_bound":null,"charged_units":%d,"content_creation":false,"request_count":%d}`, at, requests, requests)
}

// callerSpec is one caller of a hand-written background manifest: its id and load relation, its
// budget (acme/widgets' core budget where owner is zero), its observed events, its
// observation_coverage member ("" for none), and, where given, its bound and arrival_mapping.
type callerSpec struct {
	id, relation string
	owner        [2]string
	events       []string
	coverage     string
	bound        string
	mapping      string
}

// openCopyMapping is a valid open_copy_per_hour arrival_mapping.
const openCopyMapping = `{"basis":"the busiest run of 7 observation windows of 600 s holds 2 units over 1 source-hour","content_creating_per_unit":"0.000000",` +
	`"evidence_ref":` + evidenceRef + `,"observed_resource_units":2,"observed_units":3600,"per_unit":"2.000000","unit":"open_copy_per_hour","window_seconds":600}`

// cancellationMapping is the webhook canceller's arrival_mapping, which the cancellation policy plays.
const cancellationMapping = `{"basis":"the replay's cancellation policy plays this caller's calls","content_creating_per_unit":null,"evidence_ref":` + evidenceRef +
	`,"observed_resource_units":null,"observed_units":null,"per_unit":null,"unit":"cancellation_policy","window_seconds":null}`

// weekBound is a bound over the whole fixture week.
const weekBound = `{"interval":{"end":"2026-11-30T00:00:00Z","start":"2026-11-23T00:00:00Z"},"justification":"at most 100 calls in the week","value":100}`

func (c callerSpec) json() string {
	kind, owner := "actions_repository", repo
	if c.owner != [2]string{} {
		kind, owner = c.owner[0], c.owner[1]
	}
	mapping, bound, content, cov := "null", "null", "", ""
	switch c.relation {
	case capacity.RelationArrivalDriven:
		mapping = openCopyMapping
	case capacity.RelationBounded:
		bound, content = weekBound, `"content_creating_units":0,`
	}
	if c.mapping != "" {
		mapping = c.mapping
	}
	if c.bound != "" {
		bound = c.bound
	}
	if c.coverage != "" {
		cov = `"observation_coverage":` + c.coverage + ","
	}
	return fmt.Sprintf(`{"arrival_mapping":%s,"bound":%s,"budget_owner_id":%q,"budget_owner_kind":%q,"caller_id":%q,%s"evidence_ref":%s,"load_relation":%q,%s`+
		`"observed_events":[%s],"rate_resource":"core"}`, mapping, bound, owner, kind, c.id, content, evidenceRef, c.relation, cov, strings.Join(c.events, ","))
}

// background is the background manifest of callers, read with its strict decoder.
func background(t *testing.T, callers ...callerSpec) capacity.BackgroundManifest {
	t.Helper()
	var items []string
	for _, c := range callers {
		items = append(items, c.json())
	}
	path := filepath.Join(t.TempDir(), "background.json")
	data := `{"callers":[` + strings.Join(items, ",") + `],"producer_revision":"acme-background-producer-1","schema_version":1,"source_digest":"sha256:` +
		strings.Repeat("4", 64) + `"}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, err := capacity.ReadBackgroundManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// inputsOf is what the comparison reads beside a stream of the fixture week: the capacity input
// in, its historical selection document, the recorded observations (nil for none) and the replay
// templates, each read with its strict decoders, and the background and limit manifests.
func inputsOf(t *testing.T, in capacity.Inputs, recorded, templates *export, bg capacity.BackgroundManifest, limits capacity.LimitManifest) compare.Inputs {
	t.Helper()
	out := compare.Inputs{Capacity: in, Selection: selectionOf(t, in), Templates: templates.observations(t), Background: bg, Limits: limits}
	if recorded != nil {
		o := recorded.observations(t)
		out.Recorded = &o
	}
	return out
}

func compared(t *testing.T, in compare.Inputs, s compare.Stream) compare.Report {
	t.Helper()
	r, err := compare.Compare(in, s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// rowOf is the row of class in the report's group.
func rowOf(t *testing.T, r compare.Report, group, class string) compare.Row {
	t.Helper()
	g, held := r.Group(group)
	if !held {
		t.Fatalf("the report has no %s group", group)
	}
	for _, row := range g.Rows {
		if row.Class == class {
			return row
		}
	}
	t.Fatalf("the %s group has no row %q; its rows:\n%s", group, class, rowsText(g.Rows))
	return compare.Row{}
}

func rowsText(rows []compare.Row) string {
	var b strings.Builder
	for _, row := range rows {
		fmt.Fprintf(&b, "  %s [%s] %s %s → %s (%s): %s\n", row.Class, row.Verdict, row.Unit, int64Text(row.Recorded), int64Text(row.Replayed), row.Sign, row.Reason)
	}
	return b.String()
}

func int64Text(v *int64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatInt(*v, 10)
}

// verdictRows are the rows of a group whose verdict is verdict.
func verdictRows(r compare.Report, group, verdict string) []compare.Row {
	g, _ := r.Group(group)
	var out []compare.Row
	for _, row := range g.Rows {
		if row.Verdict == verdict {
			out = append(out, row)
		}
	}
	return out
}

// requireRow fails unless the row has the verdict, the recorded and replayed values (nil for
// none) and a reason holding each of phrases.
func requireRow(t *testing.T, row compare.Row, verdict string, recorded, replayed *int64, phrases ...string) {
	t.Helper()
	if row.Verdict != verdict || !equalValue(row.Recorded, recorded) || !equalValue(row.Replayed, replayed) {
		t.Errorf("row %s is %s with %s → %s; want %s with %s → %s (%s)", row.Class, row.Verdict, int64Text(row.Recorded), int64Text(row.Replayed), verdict,
			int64Text(recorded), int64Text(replayed), row.Reason)
	}
	for _, phrase := range phrases {
		if !strings.Contains(row.Reason, phrase) {
			t.Errorf("row %s's reason does not name %q: %s", row.Class, phrase, row.Reason)
		}
	}
}

func equalValue(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func requireVerdict(t *testing.T, r compare.Report, group, verdict string) {
	t.Helper()
	g, held := r.Group(group)
	if !held || g.Verdict != verdict {
		t.Fatalf("the %s group is %s, want %s; its rows:\n%s", group, g.Verdict, verdict, rowsText(g.Rows))
	}
}

// requireNoRow fails where any row of the group has verdict.
func requireNoRow(t *testing.T, r compare.Report, group, verdict string) {
	t.Helper()
	if rows := verdictRows(r, group, verdict); len(rows) > 0 {
		t.Fatalf("the %s group has %s rows:\n%s", group, verdict, rowsText(rows))
	}
}

// The classes of the fixture's rows.
func replayed(event string, seq int64, trace string) string {
	return fmt.Sprintf("replayed %s %d of trace %s", event, seq, trace)
}

func translation(event string, seq int64, trace string) string {
	return fmt.Sprintf("translation of %s %d of trace %s", event, seq, trace)
}

func budgetRow(k capacity.BudgetKey, what string) string { return fmt.Sprintf("api %s %s", k, what) }

// The reset windows of the fixture's core budget, which its limit manifest observed reset at
// 10:00:03 and 11:00:03 on 2026-11-23.
const (
	firstReset  = "reset window [2026-11-23T09:00:03Z, 2026-11-23T10:00:03Z)"
	secondReset = "reset window [2026-11-23T10:00:03Z, 2026-11-23T11:00:03Z)"
)

// The raw instants of the fixture's events, hand-worked from its reference: job 71001's anchor maps
// its monotonic zero to W + (O - M) = 1795428006000000000 + (4000000000 - 7000000000) ns, 3 s after
// I = 10:00:00Z, so its raw offsets 123 ns and 987 ns give I + 3 000 000 123 ns and I + 3 000 000
// 987 ns, and its first response's 250 000 000 ns gives I + 3.25 s; its third request's stored
// timestamp 09:59:59.25 is I - 750 000 000 ns and its response's 09:59:59.4 is I - 600 000 000 ns.
// Job 72001's stored timestamps are I + 2 s and 2.1 s, and I + 60.5 s and 60.9 s, I = 09:30:00Z of
// the next day.
var (
	rawA1         = ns(startA) + 3000000123
	rawA1Response = ns(startA) + 3250000000
	rawA2         = ns(startA) + 3000000987
	rawA3         = ns(startA) - 750000000
	rawA3Response = ns(startA) - 600000000
	rawB1         = ns(startB) + 2000000000
	rawB2Response = ns(startB) + 60900000000
)

func TestTheFloorRoundsDownForNegativeValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ v, want int64 }{{-1, -1000}, {-1000, -1000}, {-1001, -2000}, {-999, -1000}, {0, 0}, {999, 0}, {1000, 1000}, {1001, 1000}} {
		if got := compare.FloorUS(row.v); got != row.want {
			t.Errorf("floor_us(%d) = %d, want %d", row.v, got, row.want)
		}
	}
	// The comparator's floor check uses the same floor: an anchored line of an unjoined job whose
	// W + (O - M) + m is -1 ns, 1 ns before the epoch, reproduces the stored timestamp
	// 1969-12-31T23:59:59.999999Z (-1000 ns); stored as the epoch itself, which a floor toward zero
	// would give, it fails the check.
	for _, row := range []struct {
		stored string
		known  bool
	}{{"1969-12-31T23:59:59.999999Z", true}, {"1970-01-01T00:00:00.000000Z", false}} {
		e := fixtureExport(t)
		e.lines = e.lines[:2]
		line := e.lines[1]
		line["join"], line["inventory_job_id"], line["inventory_job_started_at"], line["inventory_job_started_at_precision_ns"] = "none", nil, nil, nil
		line["utc_ns"], line["mono_ns"], line["offset_origin_mono_ns"], line["raw_offset_ns"], line["stored_at"] = "0", "1", "0", "0", row.stored
		ref, err := compare.ReadReference(e.referenceFile(t))
		if err != nil {
			t.Fatal(err)
		}
		resolved, err := compare.Resolve(ref, fixtureInput())
		if err != nil {
			t.Fatal(err)
		}
		ev := resolved.Events[0]
		if ev.Known != row.known || row.known && ev.Instant != -1 || !row.known && !strings.Contains(ev.Floor, "floor_us(-1) = -1000 ns") {
			t.Errorf("stored %s: the line's instant is %d (known %t, floor %q); want -1 known %t", row.stored, ev.Instant, ev.Known, ev.Floor, row.known)
		}
	}
}

func TestTheRecordedReferenceIsReadStrictly(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(e *export)
		want   string
	}{
		{"an unknown field", func(e *export) { e.lines[1]["recorded_instant_ns"] = "1795428003000000123" }, "recorded_instant_ns"},
		{"a schema_version other than 1", func(e *export) { e.lines[0]["schema_version"] = number(2) }, "schema_version 2"},
		{"an anchored line without W", func(e *export) { e.lines[1]["utc_ns"] = nil }, "anchored without"},
		{"an anchored line without M", func(e *export) { e.lines[1]["mono_ns"] = nil }, "anchored without"},
		{"an anchored line without O", func(e *export) { e.lines[1]["offset_origin_mono_ns"] = nil }, "anchored without"},
		{"an anchored line without m", func(e *export) { e.lines[1]["raw_offset_ns"] = nil }, "anchored without"},
		{"an unambiguous job's line without I", func(e *export) { e.lines[1]["inventory_job_started_at"] = nil }, "no inventory origin I"},
		{"an unambiguous job's line without I's precision", func(e *export) { e.lines[1]["inventory_job_started_at_precision_ns"] = nil }, "precision"},
		{"an ambiguous job's line that names an I", func(e *export) { e.lines[1]["join"], e.lines[1]["inventory_job_id"] = "ambiguous", nil }, "names an inventory job, an I"},
		{"an unjoined job's line that names an I", func(e *export) { e.lines[1]["join"], e.lines[1]["inventory_job_id"] = "none", nil }, "names an inventory job, an I"},
		{"an unmapped line without its reason", func(e *export) { e.lines[1]["basis"] = "unmapped" }, "unmapped without its reason"},
		{"a non-decimal integer string", func(e *export) { e.lines[1]["raw_offset_ns"] = "0123" }, "no canonical decimal"},
		{"a non-decimal sequence", func(e *export) { e.lines[1]["request_seq"] = "1.0" }, "request_seq"},
		{"two lines with one key", func(e *export) { e.lines = append(e.lines, e.lines[1]) }, "line 2 holds too"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := fixtureExport(t)
			row.change(e)
			_, err := compare.ReadReference(e.referenceFile(t))
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the reference reads with %v; want a refusal naming %q", err, row.want)
			}
		})
	}
	// A valid unmapped line is accepted, and makes its job's raw timing incomplete, naming it.
	e := fixtureExport(t)
	line := e.line(t, traceA, 1, compare.EventRequest)
	line["basis"], line["reason"], line["utc_ns"], line["mono_ns"], line["offset_origin_mono_ns"] = "unmapped", "no anchor", nil, nil, nil
	ref, err := compare.ReadReference(e.referenceFile(t))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := compare.Resolve(ref, fixtureInput())
	if err != nil {
		t.Fatal(err)
	}
	if ev, _ := resolved.Event(compare.EventKey{TraceID: traceA, RequestSeq: 1, Event: compare.EventRequest}); ev.Known ||
		!slices.ContainsFunc(resolved.Jobs[traceA].Incomplete, func(s string) bool {
			return strings.Contains(s, "reference line 2") && strings.Contains(s, "no anchor")
		}) {
		t.Fatalf("the unmapped line gives %+v, and its job's raw timing %v", ev, resolved.Jobs[traceA].Incomplete)
	}
	if len(resolved.Jobs[traceB].Incomplete) != 0 {
		t.Fatalf("job 72001's raw timing is incomplete: %v", resolved.Jobs[traceB].Incomplete)
	}
	// The lines of an ambiguous job (timestamp basis) and of an unjoined one (anchored basis) with
	// null I are accepted, their instants their raw values' own.
	e = fixtureExport(t)
	for trace, join := range map[string]string{traceB: "ambiguous", traceA: "none"} {
		for _, l := range e.linesOf(trace) {
			l["join"], l["inventory_job_id"], l["inventory_job_started_at"], l["inventory_job_started_at_precision_ns"] = join, nil, nil, nil
		}
	}
	if ref, err = compare.ReadReference(e.referenceFile(t)); err != nil {
		t.Fatal(err)
	}
	if resolved, err = compare.Resolve(ref, capacity.Inputs{}); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[compare.EventKey]int64{{TraceID: traceA, RequestSeq: 2, Event: compare.EventRequest}: rawA2,
		{TraceID: traceB, RequestSeq: 1, Event: compare.EventRequest}: rawB1} {
		if ev, _ := resolved.Event(key); !ev.Known || ev.Instant != want || resolved.Jobs[key.TraceID].Join == compare.JoinUnambiguous {
			t.Errorf("%s gives %+v under the join %s; want %d", key, ev, resolved.Jobs[key.TraceID].Join, want)
		}
	}
}

func TestTheReferenceReconstructsRawInstants(t *testing.T) {
	t.Parallel()
	ref, err := compare.ReadReference(filepath.Join("testdata", "reference.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := compare.Resolve(ref, fixtureInput())
	if err != nil {
		t.Fatal(err)
	}
	// The contract's example: an anchor whose implied UTC zero is 3 000 000 000 ns after I, raw
	// offsets 123 ns and 987 ns, each floored to the stored microsecond 10:00:03.000000; a timestamp
	// line 750 000 000 ns before I.
	for _, row := range []struct {
		seq  int64
		want int64
	}{{1, rawA1}, {2, rawA2}, {3, rawA3}} {
		ev, held := resolved.Event(compare.EventKey{TraceID: traceA, RequestSeq: row.seq, Event: compare.EventRequest})
		if !held || !ev.Known || ev.Instant != row.want || ev.Floor != "" {
			t.Errorf("request %d gives %+v, want %d", row.seq, ev, row.want)
		}
	}
	for _, seq := range []int64{1, 2} {
		ev, _ := resolved.Event(compare.EventKey{TraceID: traceA, RequestSeq: seq, Event: compare.EventRequest})
		if want := ns(startA.Add(3 * time.Second)); compare.FloorUS(ev.Instant) != want {
			t.Errorf("request %d's instant floors to %d, not the stored microsecond %d", seq, compare.FloorUS(ev.Instant), want)
		}
	}
	if rawA2-rawA1 != 864 {
		t.Fatalf("the two anchored requests are %d ns apart, want 864", rawA2-rawA1)
	}
	if len(resolved.Jobs[traceA].Incomplete) != 0 || len(resolved.Jobs[traceB].Incomplete) != 0 {
		t.Fatalf("the fixture's jobs are incomplete: %v, %v", resolved.Jobs[traceA].Incomplete, resolved.Jobs[traceB].Incomplete)
	}

	// An anchored line whose stored timestamp is 1 µs off fails the floor check, naming the line,
	// and leaves its job's raw timing incomplete.
	e := fixtureExport(t)
	e.line(t, traceA, 1, compare.EventRequest)["stored_at"] = "2026-11-23T10:00:03.000001Z"
	off, err := compare.ReadReference(e.referenceFile(t))
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err = compare.Resolve(off, fixtureInput()); err != nil {
		t.Fatal(err)
	}
	ev, _ := resolved.Event(compare.EventKey{TraceID: traceA, RequestSeq: 1, Event: compare.EventRequest})
	if ev.Known || !strings.Contains(ev.Floor, "is not its stored timestamp 2026-11-23T10:00:03.000001Z") || len(resolved.Jobs[traceA].Incomplete) == 0 {
		t.Fatalf("the line 1 µs off gives %+v and job timing %v", ev, resolved.Jobs[traceA].Incomplete)
	}
	in := fixtureInput()
	r := compared(t, inputsOf(t, in, e, e, background(t), fixtureLimits(t)), recordedStream(t, in, fixtureExport(t), background(t), fixtureLimits(t)))
	requireRow(t, rowOf(t, r, compare.GroupAPI, "trace reference reference line 2 (request 1 of trace trace-7001-build): floor check"), compare.VerdictFail, nil, nil,
		"floor_us(W + (O - M) + m)")

	// A line whose I is not the collected started_at of the job it names is refused.
	e = fixtureExport(t)
	for _, l := range e.linesOf(traceA) {
		l["inventory_job_started_at"] = "2026-11-23T10:00:01Z"
	}
	moved, err := compare.ReadReference(e.referenceFile(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compare.Resolve(moved, fixtureInput()); err == nil || !strings.Contains(err.Error(), "job 71001's collected started_at is 2026-11-23T10:00:00Z") {
		t.Fatalf("a line whose I is not the collected start resolves with %v", err)
	}
}

func TestRecordedScheduleApiEqualityUsesMultiRunObservations(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	stream := recordedStream(t, in, fixtureExport(t), bg, limits)
	r := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), stream)
	if r.Verdict != compare.VerdictPass {
		g, _ := r.Group(compare.GroupAPI)
		s, _ := r.Group(compare.GroupScheduling)
		t.Fatalf("the fixture week's recorded-schedule stream is %s:\n%s%s", r.Verdict, rowsText(s.Rows), rowsText(g.Rows))
	}
	// Each instant, reconstructed from the reference alone, is the instant the recorded-schedule
	// replay placed the request at, in both runs, at both revisions.
	for _, row := range []struct {
		class string
		want  int64
	}{
		{replayed("request", 1, traceA), rawA1}, {replayed("response", 1, traceA), rawA1Response}, {replayed("request", 2, traceA), rawA2},
		{replayed("request", 3, traceA), rawA3}, {replayed("response", 3, traceA), rawA3Response}, {replayed("request", 1, traceB), rawB1},
		{replayed("response", 2, traceB), rawB2Response},
	} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, row.class), compare.VerdictPass, new(row.want), new(row.want))
	}
	// The budgets' raw use, hand-worked: acme/widgets' core budget holds job 71001's three reads in
	// [09:59:59.25, 10:59:59.25), 3 units, and of its observed resets [09:00:03, 10:00:03) holds the
	// read at 09:59:59.25 alone (the first anchored read is 123 ns after 10:00:03) and [10:00:03,
	// 11:00:03) the two anchored reads; the GraphQL budget holds job 72001's query, 3 points.
	for _, row := range []struct {
		class string
		want  int64
	}{
		{budgetRow(coreBudget, "trace part busiest 60 minutes"), 3}, {budgetRow(coreBudget, "trace part "+firstReset), 1},
		{budgetRow(coreBudget, "trace part "+secondReset), 2}, {budgetRow(coreBudget, "combined busiest 60 minutes"), 3},
		{budgetRow(coreBudget, "combined "+firstReset), 1}, {budgetRow(coreBudget, "combined "+secondReset), 2},
		{budgetRow(graphQLBudget, "trace part busiest 60 minutes"), 3}, {budgetRow(graphQLBudget, "combined busiest 60 minutes"), 3},
	} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, row.class), compare.VerdictPass, new(row.want), new(row.want))
	}
	// The raw side reads no exported offset: recorded observations whose every offset_ns and
	// response_offset_ns is 0 give the same instants.
	zeroed := fixtureExport(t)
	for _, trace := range []string{traceA, traceB} {
		for _, q := range zeroed.job(t, trace)["requests"].([]any) {
			m := q.(map[string]any)
			m["offset_ns"], m["response_offset_ns"] = number(0), number(0)
		}
	}
	if r := compared(t, inputsOf(t, in, zeroed, fixtureExport(t), bg, limits), stream); r.Verdict != compare.VerdictPass {
		t.Fatalf("recorded observations with zeroed offsets make the stream %s", r.Verdict)
	}
	// The template input is no substitute for the reference: with no recorded observations the API
	// use is not compared, and with a recorded reference whose request 1 of job 71001 is 1 ns later
	// than the templates' own reference the instant fails.
	noRecord := compared(t, inputsOf(t, in, nil, fixtureExport(t), bg, limits), stream)
	requireRow(t, rowOf(t, noRecord, compare.GroupAPI, "api use against the recorded observations"), compare.VerdictIncomplete, nil, nil, "no recorded observations")
	later := fixtureExport(t)
	later.line(t, traceA, 1, compare.EventRequest)["raw_offset_ns"] = "124"
	requireRow(t, rowOf(t, compared(t, inputsOf(t, in, later, fixtureExport(t), bg, limits), stream), compare.GroupAPI, replayed("request", 1, traceA)),
		compare.VerdictFail, new(rawA1+1), new(rawA1))

	// A removed request, a changed start offset and a changed charged unit of the templates each
	// fail equality against the unchanged record.
	for _, row := range []struct {
		name   string
		change func(e *export)
		class  string
		values [2]int64
	}{
		{"a removed request", func(e *export) { e.dropRequest(t, traceA, 2) }, budgetRow(coreBudget, "trace part busiest 60 minutes"), [2]int64{3, 2}},
		{"a changed start offset", func(e *export) { e.request(t, traceA, 1)["offset_ns"] = number(3000000124) }, replayed("request", 1, traceA), [2]int64{rawA1, rawA1 + 1}},
		{"a changed charged unit", func(e *export) { e.request(t, traceA, 1)["charged_units"] = number(2) }, budgetRow(coreBudget, "trace part busiest 60 minutes"), [2]int64{3, 4}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			templates := fixtureExport(t)
			row.change(templates)
			r := compared(t, inputsOf(t, in, fixtureExport(t), templates, bg, limits), recordedStream(t, in, templates, bg, limits))
			requireRow(t, rowOf(t, r, compare.GroupAPI, row.class), compare.VerdictFail, new(row.values[0]), new(row.values[1]))
			if r.Verdict != compare.VerdictFail {
				t.Fatalf("the stream is %s", r.Verdict)
			}
		})
	}
	t.Run("the removed request is named", func(t *testing.T) {
		t.Parallel()
		templates := fixtureExport(t)
		templates.dropRequest(t, traceA, 2)
		r := compared(t, inputsOf(t, in, fixtureExport(t), templates, bg, limits), recordedStream(t, in, templates, bg, limits))
		requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 2, traceA)), compare.VerdictFail, new(rawA2), nil, "reference line 4", "dropped traffic")
	})
}

func TestRecordedScheduleModeFailsOnAnyDifference(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	stream := recordedStream(t, in, fixtureExport(t), bg, limits)
	inputs := inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits)
	base := compared(t, inputs, stream)
	requireVerdict(t, base, compare.GroupScheduling, compare.VerdictPass)
	requireRow(t, rowOf(t, base, compare.GroupScheduling, "runs of acme/widgets .github/workflows/ci.yaml on merge_group"), compare.VerdictPass, new(int64(1)), new(int64(1)))
	requireRow(t, rowOf(t, base, compare.GroupScheduling, "run 7002 of acme/widgets (.github/workflows/ci.yaml on merge_group) against its proven workflow revision"),
		compare.VerdictPass, nil, nil)
	lintStart := ns(utc("2026-11-23T10:00:10Z"))
	requireRow(t, rowOf(t, base, compare.GroupScheduling, "job 71002 of acme/widgets run 7001 attempt 1 start (started_at)"), compare.VerdictPass, new(lintStart),
		new(lintStart))

	t.Run("one raw job moved by 1 s", func(t *testing.T) {
		t.Parallel()
		moved := fixtureInput()
		lint := &moved.Repositories[repo].Jobs[7001][1]
		for _, at := range []**time.Time{&lint.Created, &lint.Started, &lint.Completed} {
			*at = new((*at).Add(time.Second))
		}
		inputs := inputsOf(t, moved, fixtureExport(t), fixtureExport(t), bg, limits)
		r := compared(t, inputs, stream)
		row := rowOf(t, r, compare.GroupScheduling, "job 71002 of acme/widgets run 7001 attempt 1 start (started_at)")
		requireRow(t, row, compare.VerdictFail, new(lintStart+int64(time.Second)), new(lintStart))
		if *row.Difference != -int64(time.Second) || row.Sign != "-" || r.Verdict != compare.VerdictFail {
			t.Fatalf("the moved job's start differs by %d (%s), and the stream is %s", *row.Difference, row.Sign, r.Verdict)
		}
	})
	t.Run("one run of a class missing", func(t *testing.T) {
		t.Parallel()
		s := stream
		s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(run compare.StreamRun) bool { return run.SourceRun == 7002 })
		r := compared(t, inputs, s)
		requireRow(t, rowOf(t, r, compare.GroupScheduling, "runs of acme/widgets .github/workflows/ci.yaml on merge_group"), compare.VerdictFail, new(int64(1)), new(int64(0)))
		if r.Verdict != compare.VerdictFail {
			t.Fatalf("the stream is %s", r.Verdict)
		}
	})
	t.Run("one request missing", func(t *testing.T) {
		t.Parallel()
		s := stream
		s.Requests = slices.DeleteFunc(slices.Clone(s.Requests), func(q compare.StreamRequest) bool {
			return q.TraceID == traceB && q.RequestSeq == 1 && q.Event == compare.EventRequest
		})
		r := compared(t, inputs, s)
		requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 1, traceB)), compare.VerdictFail, new(rawB1), nil, "reference line 7", "dropped traffic")
		if r.Verdict != compare.VerdictFail {
			t.Fatalf("the stream is %s", r.Verdict)
		}
	})
}

func TestAWallOnlyTranslationIsDetected(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	// The wall-only rule replaces each present offset with the stored microsecond: both 123 ns and
	// 987 ns collapse to 3 000 000 000 ns after I.
	templates := fixtureExport(t)
	for _, seq := range []int64{1, 2} {
		templates.request(t, traceA, seq)["offset_ns"] = number(3000000000)
	}
	r := compared(t, inputsOf(t, in, fixtureExport(t), templates, bg, limits), recordedStream(t, in, templates, bg, limits))
	wall := ns(startA) + 3000000000
	for seq, raw := range map[int64]int64{1: rawA1, 2: rawA2} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", seq, traceA)), compare.VerdictFail, new(raw), new(wall), fmt.Sprintf("reference line %d", 2*seq))
		requireRow(t, rowOf(t, r, compare.GroupAPI, translation("request", seq, traceA)), compare.VerdictFail, new(raw), new(wall))
	}
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the wall-only export's stream is %s", r.Verdict)
	}
}

func TestADiscardedNegativeOffsetIsDetected(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	zero := fixtureExport(t)
	zero.request(t, traceA, 3)["offset_ns"] = number(0)
	r := compared(t, inputsOf(t, in, fixtureExport(t), zero, bg, limits), recordedStream(t, in, zero, bg, limits))
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 3, traceA)), compare.VerdictFail, new(rawA3), new(ns(startA)), "reference line 5")
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the zeroed offset's stream is %s", r.Verdict)
	}
	dropped := fixtureExport(t)
	dropped.dropRequest(t, traceA, 3)
	r = compared(t, inputsOf(t, in, fixtureExport(t), dropped, bg, limits), recordedStream(t, in, dropped, bg, limits))
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 3, traceA)), compare.VerdictFail, new(rawA3), nil,
		"reference line 5 (request 3 of trace trace-7001-build) holds it, and the stream plays no such event: dropped traffic")
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the dropped request's stream is %s", r.Verdict)
	}
}

func TestAnInventedResponseIsDetected(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	invented := fixtureExport(t)
	invented.request(t, traceA, 2)["response_offset_ns"] = number(3100000000)
	r := compared(t, inputsOf(t, in, fixtureExport(t), invented, bg, limits), recordedStream(t, in, invented, bg, limits))
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("response", 2, traceA)), compare.VerdictFail, nil, new(ns(startA)+3100000000), "invented traffic")
	requireRow(t, rowOf(t, r, compare.GroupAPI, translation("response", 2, traceA)), compare.VerdictFail, nil, new(ns(startA)+3100000000), "an invented response")
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the invented response's stream is %s", r.Verdict)
	}
}

// unbounded makes trace-7001-build an unbounded trace whose timing is incomplete for reason, as the
// export writes a job whose mapping is not proven: no selection rule of a source job, no derived
// offset for its present raw offsets, and its anchored lines unmapped with reason.
func (e *export) unbounded(t *testing.T, reason string) *export {
	t.Helper()
	e.job(t, traceA)["selection_rule"] = "unbounded"
	for _, seq := range []int64{1, 2} {
		e.request(t, traceA, seq)["offset_ns"] = nil
	}
	e.request(t, traceA, 1)["response_offset_ns"] = nil
	b := e.binding(t, traceA)
	b["timing"] = map[string]any{"bases": []any{"unmapped", "utc_fallback"}, "join": "unambiguous", "reasons": []any{reason}, "status": "incomplete"}
	for _, l := range e.linesOf(traceA) {
		if l["basis"] == compare.BasisAnchored {
			l["basis"], l["reason"] = compare.BasisUnmapped, reason
		}
	}
	return e
}

func TestAnUnprovenMappingCannotPass(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	for _, row := range []struct {
		name   string
		export func(t *testing.T) *export
	}{
		{"a missing anchor", func(t *testing.T) *export {
			e := fixtureExport(t).unbounded(t, "no anchor")
			e.binding(t, traceA)["clock_anchor"] = nil
			for _, l := range e.linesOf(traceA) {
				if l["basis"] == compare.BasisUnmapped {
					l["utc_ns"], l["mono_ns"], l["offset_origin_mono_ns"] = nil, nil, nil
				}
			}
			return e
		}},
		{"two anchors", func(t *testing.T) *export {
			e := fixtureExport(t).unbounded(t, "two anchors")
			e.binding(t, traceA)["clock_anchor"] = nil
			e.line(t, traceA, 2, compare.EventRequest)["utc_ns"] = "1795428006000001000"
			return e
		}},
		{"an ambiguous join", func(t *testing.T) *export {
			e := fixtureExport(t)
			e.job(t, traceA)["selection_rule"] = "unbounded"
			b := e.binding(t, traceA)
			b["join"], b["inventory_job_id"], b["inventory_job_started_at"], b["job_name"], b["job_started_at_source"] = "ambiguous", nil, nil, nil, nil
			b["run_attempt_started_at"], b["run_attempt_started_at_source"] = nil, nil
			b["timing"] = map[string]any{"bases": []any{"anchor", "utc_fallback"}, "join": "ambiguous", "reasons": []any{"two inventory jobs match it"}, "status": "incomplete"}
			for _, l := range e.linesOf(traceA) {
				l["join"], l["inventory_job_id"], l["inventory_job_started_at"], l["inventory_job_started_at_precision_ns"] = "ambiguous", nil, nil, nil
			}
			return e
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := row.export(t)
			r := compared(t, inputsOf(t, in, e, e, bg, limits), recordedStream(t, in, e, bg, limits))
			requireVerdict(t, r, compare.GroupAPI, compare.VerdictIncomplete)
			if r.Verdict != compare.VerdictIncomplete {
				t.Fatalf("the stream is %s", r.Verdict)
			}
			requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictIncomplete,
				rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")).Recorded, new(int64(1)), "trace trace-7001-build")
			requireRow(t, rowOf(t, r, compare.GroupAPI, "translation of trace trace-7001-build"), compare.VerdictIncomplete, nil, nil, "unbounded")
			requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 3, traceA)), compare.VerdictIncomplete, new(rawA3), nil, "unbounded")
			requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(graphQLBudget, "combined busiest 60 minutes")), compare.VerdictPass, new(int64(3)), new(int64(3)))
		})
	}
	e := fixtureExport(t)
	e.line(t, traceA, 1, compare.EventRequest)["offset_origin_mono_ns"] = nil
	if _, err := compare.ReadReference(e.referenceFile(t)); err == nil || !strings.Contains(err.Error(), "anchored without") {
		t.Fatalf("a line anchored without O reads with %v", err)
	}
}

func TestOneJobHasOneAnchorInTheReference(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	// Request 2's line carries another anchor, W and M each 1 µs later: the same mapping, its floor
	// check held, and still a second anchor of one job, whose trace the export marks source_job.
	e := fixtureExport(t)
	line := e.line(t, traceA, 2, compare.EventRequest)
	line["utc_ns"], line["mono_ns"] = "1795428006000001000", "7000001000"
	r := compared(t, inputsOf(t, in, e, e, bg, limits), recordedStream(t, in, fixtureExport(t), bg, limits))
	if r.Verdict != compare.VerdictIncomplete {
		g, _ := r.Group(compare.GroupAPI)
		t.Fatalf("the stream is %s:\n%s", r.Verdict, rowsText(g.Rows))
	}
	requireNoRow(t, r, compare.GroupAPI, compare.VerdictFail)
	for _, class := range []string{replayed("request", 1, traceA), replayed("request", 2, traceA), translation("request", 2, traceA),
		budgetRow(coreBudget, "trace part busiest 60 minutes")} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, class), compare.VerdictIncomplete, rowOf(t, r, compare.GroupAPI, class).Recorded,
			rowOf(t, r, compare.GroupAPI, class).Replayed, "the job of trace trace-7001-build is incomplete", "2 different anchors")
	}
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 1, traceB)), compare.VerdictPass, new(rawB1), new(rawB1))
}

func TestAMutatedReferenceIsDetected(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	stream := recordedStream(t, in, fixtureExport(t), bg, limits)
	// W of request 1's line moved by 1 µs: its floor_us no longer reproduces its stored timestamp.
	w := fixtureExport(t)
	w.line(t, traceA, 1, compare.EventRequest)["utc_ns"] = "1795428006000001000"
	r := compared(t, inputsOf(t, in, w, w, bg, limits), stream)
	requireRow(t, rowOf(t, r, compare.GroupAPI, "trace reference reference line 2 (request 1 of trace trace-7001-build): floor check"), compare.VerdictFail, nil, nil,
		"floor_us(1795428003000001123) = 1795428003000001000 ns")
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the moved W's stream is %s", r.Verdict)
	}
	// m of request 2's line changed by 1 ns: the stored microsecond still holds, and the raw instant is
	// no longer the one the unchanged export replays.
	m := fixtureExport(t)
	m.line(t, traceA, 2, compare.EventRequest)["raw_offset_ns"] = "988"
	r = compared(t, inputsOf(t, in, m, m, bg, limits), stream)
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 2, traceA)), compare.VerdictFail, new(rawA2+1), new(rawA2), "reference line 4")
	requireRow(t, rowOf(t, r, compare.GroupAPI, translation("request", 2, traceA)), compare.VerdictFail, new(rawA2+1), new(rawA2), "reference line 4")
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the changed m's stream is %s", r.Verdict)
	}
}

func TestRawWindowMembershipIsDecidedBeforeFlooring(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	// X = I + 3 s, a whole microsecond. Job 71001 makes two requests, at X + 987 ns and at X + 60 min
	// + 500 ns, both anchored: by their integer instants one rolling hour [X + 987 ns, X + 60 min +
	// 987 ns) holds both, a raw peak of 2; floored to X and X + 60 min first, no half-open hour
	// holds both, a peak of 1.
	x := startA.Add(3 * time.Second)
	e := fixtureExport(t)
	first, second := copyMap(t, e.request(t, traceA, 2)), copyMap(t, e.request(t, traceA, 2))
	first["request_seq"], second["request_seq"], second["offset_ns"] = number(1), number(2), number(int64(time.Hour)+3000000500)
	e.setRequests(t, traceA, []map[string]any{first, second})
	lineOne, lineTwo := copyMap(t, e.line(t, traceA, 2, compare.EventRequest)), copyMap(t, e.line(t, traceA, 2, compare.EventRequest))
	lineOne["request_seq"], lineOne["observation_id"] = "1", uuidA+"/1/start"
	lineTwo["raw_offset_ns"], lineTwo["stored_at"] = strconv.FormatInt(int64(time.Hour)+500, 10), stored(x.Add(time.Hour))
	e.dropLines(func(l map[string]any) bool { return l["trace_id"] == traceA })
	e.lines = append(e.lines, lineOne, lineTwo)
	o := e.observations(t)
	resolved, err := compare.Resolve(o.Reference, in)
	if err != nil {
		t.Fatal(err)
	}
	for seq, want := range map[int64]int64{1: ns(x) + 987, 2: ns(x.Add(time.Hour)) + 500} {
		if ev, _ := resolved.Event(compare.EventKey{TraceID: traceA, RequestSeq: seq, Event: compare.EventRequest}); !ev.Known || ev.Instant != want {
			t.Fatalf("request %d gives %+v, want %d", seq, ev, want)
		}
	}
	// A simulated-historical replay that plays the same events at their floored instants holds a
	// peak of 1, below the raw 2, and fails.
	plays := []play{{traceA, 1, x, nil}, {traceA, 2, x.Add(time.Hour), nil}}
	r := compared(t, inputsOf(t, in, e, e, bg, limits), playedStream(t, sim.ModeSimulatedHistorical, o.Manifest, plays, bg, limits, nil, capacity.CancellationPolicy{}))
	for _, what := range []string{"trace part busiest 60 minutes", "combined busiest 60 minutes"} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, what)), compare.VerdictFail, new(int64(2)), new(int64(1)), "below the raw 2")
	}
	// Played at their integer instants, the same events hold 2 and pass.
	exact := []play{{traceA, 1, time.Unix(0, ns(x)+987).UTC(), nil}, {traceA, 2, time.Unix(0, ns(x.Add(time.Hour))+500).UTC(), nil}}
	r = compared(t, inputsOf(t, in, e, e, bg, limits), playedStream(t, sim.ModeSimulatedHistorical, o.Manifest, exact, bg, limits, nil, capacity.CancellationPolicy{}))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictPass, new(int64(2)), new(int64(2)))
}

func TestEveryTemplateOffsetMatchesItsRawInstant(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	candidate := func(t *testing.T, templates *export) compare.Report {
		o := templates.observations(t)
		var plays []play
		for _, job := range o.Manifest.Jobs {
			for _, q := range job.Requests {
				plays = append(plays, play{job.TraceID, q.RequestSeq, utc("2026-11-25T12:00:00Z").Add(time.Duration(q.RequestSeq) * time.Second), nil})
			}
		}
		return compared(t, inputsOf(t, in, fixtureExport(t), templates, bg, limits), playedStream(t, sim.ModeCandidate, o.Manifest, plays, bg, limits, nil,
			capacity.CancellationPolicy{}))
	}
	// The candidate export's I + d is each event's raw instant in its own reference. The candidate
	// plays every request on 2026-11-25 from 12:00:01, its request n at n s: job 71001's three reads
	// and job 72001's first in one hour, 4 units, reported beside the raw 3 with no claim.
	r := candidate(t, fixtureExport(t))
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictPass)
	requireRow(t, rowOf(t, r, compare.GroupAPI, translation("request", 2, traceA)), compare.VerdictPass, new(rawA2), new(rawA2))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictReported, new(int64(3)), new(int64(4)),
		"no equality or floor claim")

	collapsed := func(t *testing.T) *export {
		e := fixtureExport(t)
		for _, seq := range []int64{1, 2} {
			e.request(t, traceA, seq)["offset_ns"] = number(3000000000)
		}
		return e
	}
	wall := ns(startA) + 3000000000
	r = candidate(t, collapsed(t))
	for seq, raw := range map[int64]int64{1: rawA1, 2: rawA2} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, translation("request", seq, traceA)), compare.VerdictFail, new(raw), new(wall), fmt.Sprintf("reference line %d", 2*seq))
	}
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictFail)

	// A simulated-historical run whose template export carries the same collapse fails the same way,
	// although its replay places every request on its instance's simulated start, 1 s after its
	// source's recorded one, and its peaks hold the raw ones.
	templates := collapsed(t)
	sh := compared(t, inputsOf(t, in, fixtureExport(t), templates, bg, limits), simulatedStream(t, in, templates, time.Second, bg, limits))
	for seq, raw := range map[int64]int64{1: rawA1, 2: rawA2} {
		requireRow(t, rowOf(t, sh, compare.GroupAPI, translation("request", seq, traceA)), compare.VerdictFail, new(raw), new(wall))
	}
	requireRow(t, rowOf(t, sh, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictPass, new(int64(3)), new(int64(3)))

	// A response the candidate's own reference lacks, and a request its reference holds that the
	// export lacks, each fail the translation check, naming the event.
	response := fixtureExport(t)
	response.request(t, traceA, 2)["response_offset_ns"] = number(3100000000)
	requireRow(t, rowOf(t, candidate(t, response), compare.GroupAPI, translation("response", 2, traceA)), compare.VerdictFail, nil, new(ns(startA)+3100000000),
		"an invented response")
	missing := fixtureExport(t)
	missing.dropRequest(t, traceA, 3)
	r = candidate(t, missing)
	requireRow(t, rowOf(t, r, compare.GroupAPI, translation("request", 3, traceA)), compare.VerdictFail, new(rawA3), nil, "reference line 5", "a dropped request")
	requireRow(t, rowOf(t, r, compare.GroupAPI, translation("response", 3, traceA)), compare.VerdictFail, new(rawA3Response), nil, "reference line 6", "a dropped response")

	// The events of an ambiguous job (null I) and an unmapped line are no mismatch: each leaves its
	// job incomplete, named.
	mixed := fixtureExport(t).withAmbiguousJob(t)
	line := mixed.line(t, traceB, 1, compare.EventRequest)
	line["basis"], line["reason"], line["raw_offset_ns"] = compare.BasisUnmapped, "floor mismatch", "2000000000"
	r = candidate(t, mixed)
	requireNoRow(t, r, compare.GroupAPI, compare.VerdictFail)
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictIncomplete)
	requireRow(t, rowOf(t, r, compare.GroupAPI, "translation of trace trace-7001-test"), compare.VerdictIncomplete, nil, nil, "unbounded")
	for _, event := range []string{"request", "response"} {
		row := rowOf(t, r, compare.GroupAPI, translation(event, 1, traceB))
		requireRow(t, row, compare.VerdictIncomplete, row.Recorded, row.Replayed, "the raw timing of the job of trace trace-7002-build is incomplete", "floor mismatch")
	}
}

func TestUnmatchedReferenceLinesDoNotBlockSimulatedModes(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	m := fixtureExport(t).observations(t).Manifest
	// A simulated-historical stream whose instances replay the templates at simulated starts 1 s
	// after their sources' recorded ones: no replayed instant is a reference line's, every peak and
	// reset window holds the raw one, and the stream passes.
	r := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), simulatedStream(t, in, fixtureExport(t), time.Second, bg, limits))
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictPass)
	requireNoRow(t, r, compare.GroupAPI, compare.VerdictIncomplete)
	// Its peak falls below the raw peak where job 71001's anchored reads play 2 h apart from its
	// third, and only then does it fail.
	spread := shifted(time.Second)
	spread[0].at, spread[0].response = spread[0].at.Add(2*time.Hour), new(spread[0].response.Add(2*time.Hour))
	r = compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), playedStream(t, sim.ModeSimulatedHistorical, m, spread, bg, limits, nil,
		capacity.CancellationPolicy{}))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictFail, new(int64(3)), new(int64(2)))
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictFail)

	// A candidate stream whose requests come from the candidate's own traces, against the recorded
	// reference none of whose lines it plays, is not made incomplete by those lines.
	cand := fixtureExport(t)
	for old, renamed := range map[string]string{traceA: "candidate-7101-build", traceB: "candidate-7102-build"} {
		cand.job(t, old)["trace_id"], cand.binding(t, old)["trace_id"] = renamed, renamed
		for _, l := range cand.linesOf(old) {
			l["trace_id"] = renamed
		}
	}
	cm := cand.observations(t).Manifest
	var plays []play
	for _, job := range cm.Jobs {
		for _, q := range job.Requests {
			plays = append(plays, play{job.TraceID, q.RequestSeq, utc("2026-11-26T12:00:00Z").Add(time.Duration(q.RequestSeq) * time.Minute), nil})
		}
	}
	r = compared(t, inputsOf(t, in, fixtureExport(t), cand, bg, limits), playedStream(t, sim.ModeCandidate, cm, plays, bg, limits, nil, capacity.CancellationPolicy{}))
	requireVerdict(t, r, compare.GroupAPI, compare.VerdictPass)
	requireNoRow(t, r, compare.GroupAPI, compare.VerdictIncomplete)
}

func TestBackgroundIsComparedApartFromTraceRequests(t *testing.T) {
	t.Parallel()
	in, limits := fixtureInput(), fixtureLimits(t)
	// A fixed caller of acme/widgets' core budget, its coverage complete over the week: 5 requests at
	// 10:30 on 2026-11-23 and 1 at 08:00 on 2026-11-25, each charged one unit.
	fixed := callerSpec{id: "fixed-poller", relation: capacity.RelationFixed, events: []string{observed("2026-11-23T10:30:00Z", 5), observed("2026-11-25T08:00:00Z", 1)},
		coverage: weekCovered}
	bg := background(t, fixed)
	stream := recordedStream(t, in, fixtureExport(t), bg, limits)
	r := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), stream)
	if r.Verdict != compare.VerdictPass {
		g, _ := r.Group(compare.GroupAPI)
		t.Fatalf("the stream is %s:\n%s", r.Verdict, rowsText(g.Rows))
	}
	// The trace part equals the raw side's 3 alone; the caller's 6 requests are played as observed;
	// and the combined peak, reported, is [09:59:59.25, 10:59:59.25): job 71001's three reads and the
	// caller's five, 8 units, with the second reset window holding 7.
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictPass, new(int64(3)), new(int64(3)))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller fixed-poller")), compare.VerdictPass, new(int64(6)), new(int64(6)))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "combined busiest 60 minutes")), compare.VerdictPass, new(int64(8)), new(int64(8)))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "combined "+secondReset)), compare.VerdictPass, new(int64(7)), new(int64(7)))

	// A comparator stream built by hand, which no placement mode makes: in simulated historical mode
	// the caller's replayed events exceed its observed ones by 20, beside a trace part 1 below the
	// raw trace peak (job 71001's second read not played). The excess does not hide the trace part.
	s := stream
	s.Mode = string(sim.ModeSimulatedHistorical)
	s.Requests = slices.DeleteFunc(slices.Clone(s.Requests), func(q compare.StreamRequest) bool { return q.TraceID == traceA && q.RequestSeq == 2 })
	extra := bg.Callers[0].ObservedEvents[0]
	extra.RequestCount, extra.ChargedUnits = 20, new(int64(20))
	s.Background = append(slices.Clone(s.Background), compare.StreamActivity{CallerID: "fixed-poller", Budget: coreBudget, Event: extra})
	r = compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), s)
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictFail, new(int64(3)), new(int64(2)), "below the raw 3")
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller fixed-poller")), compare.VerdictReported, new(int64(6)), new(int64(26)))
	if r.Verdict != compare.VerdictFail {
		t.Fatalf("the hand-built stream is %s", r.Verdict)
	}
}

func TestAnAmbiguousJobCountsInTheRawPeak(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	e := fixtureExport(t).withAmbiguousJob(t)
	r := compared(t, inputsOf(t, in, e, e, bg, limits), recordedStream(t, in, e, bg, limits))
	// Job 71001's three reads and the ambiguous job's read at 10:00:04, all in [09:59:59.25,
	// 10:59:59.25): a raw peak of 4, which the replay, unable to place the ambiguous job, holds at 3.
	for _, what := range []string{"trace part busiest 60 minutes", "combined busiest 60 minutes"} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, what)), compare.VerdictIncomplete, new(int64(4)), new(int64(3)),
			"the job of trace trace-7001-test, whose inventory join is ambiguous, counts its raw instants in this use")
	}
	requireRow(t, rowOf(t, r, compare.GroupAPI, replayed("request", 1, traceC)), compare.VerdictIncomplete, new(ns(utc("2026-11-23T10:00:04Z"))), nil, "unbounded")
	for _, what := range []string{"trace part busiest 60 minutes", "combined busiest 60 minutes"} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(graphQLBudget, what)), compare.VerdictPass, new(int64(3)), new(int64(3)))
	}
	requireNoRow(t, r, compare.GroupAPI, compare.VerdictFail)
	if r.Verdict != compare.VerdictIncomplete {
		t.Fatalf("the stream is %s", r.Verdict)
	}
}

// burst is an export whose one trace, job 72001's, is a trace burst B of 40 core reads, one each
// second from I = 2026-11-24T09:30:00Z to 09:30:39Z, each a timestamp line.
func burst(t *testing.T) *export {
	t.Helper()
	e := fixtureExport(t)
	e.dropTrace(traceA)
	template, line := copyMap(t, e.request(t, traceB, 1)), copyMap(t, e.line(t, traceB, 1, compare.EventRequest))
	var requests []map[string]any
	e.dropLines(func(map[string]any) bool { return true })
	for k := range int64(40) {
		r := copyMap(t, template)
		r["request_seq"], r["offset_ns"], r["response_offset_ns"] = number(k+1), number(k*int64(time.Second)), nil
		requests = append(requests, r)
		l := copyMap(t, line)
		l["request_seq"], l["observation_id"], l["stored_at"] = strconv.FormatInt(k+1, 10), "5d2e8f90-1c3b-4a7d-8e6f-0a1b2c3d4e5f/"+strconv.FormatInt(k+1, 10)+"/start",
			stored(startB.Add(time.Duration(k)*time.Second))
		e.lines = append(e.lines, l)
	}
	e.setRequests(t, traceB, requests)
	return e
}

// burstPlays plays the burst's 40 reads each after its recorded instant.
func burstPlays(after time.Duration) []play {
	var plays []play
	for k := range int64(40) {
		plays = append(plays, play{traceB, k + 1, startB.Add(time.Duration(k)*time.Second + after), nil})
	}
	return plays
}

// The fixed caller F of the combined test: 30 requests in B's hour, 10 each at 09:40, 09:50 and
// 10:00, so that [09:30:00, 10:30:00) holds B's 40 and F's 30.
var fixedF = callerSpec{id: "fixed-F", relation: capacity.RelationFixed, coverage: weekCovered,
	events: []string{observed("2026-11-24T09:40:00Z", 10), observed("2026-11-24T09:50:00Z", 10), observed("2026-11-24T10:00:00Z", 10)}}

func TestTheCombinedBudgetPeakIsCompared(t *testing.T) {
	t.Parallel()
	in, limits := fixtureInput(), fixtureLimits(t)
	e := burst(t)
	m := e.observations(t).Manifest
	combined := budgetRow(coreBudget, "combined busiest 60 minutes")
	tracePart := budgetRow(coreBudget, "trace part busiest 60 minutes")
	historical := func(t *testing.T, bg capacity.BackgroundManifest, plays []play) compare.Report {
		return compared(t, inputsOf(t, in, e, e, bg, limits), playedStream(t, sim.ModeSimulatedHistorical, m, plays, bg, limits, nil, capacity.CancellationPolicy{}))
	}
	recorded := func(t *testing.T, compareBG, playBG capacity.BackgroundManifest) compare.Report {
		return compared(t, inputsOf(t, in, e, e, compareBG, limits), recordedStream(t, in, e, playBG, limits))
	}

	t.Run("a burst moved away from a fixed caller's hour", func(t *testing.T) {
		t.Parallel()
		bg := background(t, fixedF)
		// B whole moved 1 h 31 min later, from 11:01:00: its trace part stays 40 and F plays its
		// observed events, but no hour holds both, and the combined 40 is below the raw 70.
		r := historical(t, bg, burstPlays(91*time.Minute))
		requireRow(t, rowOf(t, r, compare.GroupAPI, tracePart), compare.VerdictPass, new(int64(40)), new(int64(40)))
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller fixed-F")), compare.VerdictPass, new(int64(30)), new(int64(30)))
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictFail, new(int64(70)), new(int64(40)), "below the raw 70")
	})
	t.Run("trace, fixed and arrival-driven callers in recorded-schedule mode", func(t *testing.T) {
		t.Parallel()
		arrival := func(events ...string) callerSpec {
			return callerSpec{id: "arrival-G", relation: capacity.RelationArrivalDriven, coverage: weekCovered, events: events}
		}
		// G's 2 requests at 09:35 and 09:45: the combined raw use is 72.
		bg := background(t, fixedF, arrival(observed("2026-11-24T09:35:00Z", 1), observed("2026-11-24T09:45:00Z", 1)))
		requireRow(t, rowOf(t, recorded(t, bg, bg), compare.GroupAPI, combined), compare.VerdictPass, new(int64(72)), new(int64(72)))
		below := background(t, fixedF, arrival(observed("2026-11-24T09:35:00Z", 1)))
		r := recorded(t, bg, below)
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictFail, new(int64(72)), new(int64(71)))
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller arrival-G")), compare.VerdictFail, new(int64(2)), new(int64(1)))
		above := background(t, fixedF, arrival(observed("2026-11-24T09:35:00Z", 1), observed("2026-11-24T09:45:00Z", 1), observed("2026-11-24T09:55:00Z", 1)))
		requireRow(t, rowOf(t, recorded(t, bg, above), compare.GroupAPI, combined), compare.VerdictFail, new(int64(72)), new(int64(73)))
	})
	t.Run("a bounded caller with complete coverage plays its observed events", func(t *testing.T) {
		t.Parallel()
		bounded := func(events ...string) callerSpec {
			return callerSpec{id: "bounded-H", relation: capacity.RelationBounded, coverage: weekCovered, events: events}
		}
		bg := background(t, bounded(observed("2026-11-24T09:55:00Z", 3)))
		requireRow(t, rowOf(t, recorded(t, bg, bg), compare.GroupAPI, combined), compare.VerdictPass, new(int64(43)), new(int64(43)))
		requireRow(t, rowOf(t, recorded(t, bg, background(t, bounded(observed("2026-11-24T09:55:00Z", 4)))), compare.GroupAPI, combined), compare.VerdictFail,
			new(int64(43)), new(int64(44)))
		requireRow(t, rowOf(t, recorded(t, bg, background(t, bounded(observed("2026-11-24T09:55:00Z", 2)))), compare.GroupAPI, combined), compare.VerdictFail,
			new(int64(43)), new(int64(42)))
	})
	t.Run("a partial interval with one listed gap", func(t *testing.T) {
		t.Parallel()
		gap := `{"end":"2026-11-24T13:00:00Z","reason":"the per-call log of that hour was not kept","start":"2026-11-24T12:00:00Z"}`
		bg := background(t, callerSpec{id: "partial-P", relation: capacity.RelationFixed, events: []string{observed("2026-11-24T09:40:00Z", 30)},
			coverage: "[" + coverage("2026-11-23T00:00:00Z", "2026-11-30T00:00:00Z", "partial", gap) + "]"})
		for mode, r := range map[string]compare.Report{"recorded-schedule": recorded(t, bg, bg), "simulated historical": historical(t, bg, burstPlays(0))} {
			for _, class := range []string{combined, budgetRow(coreBudget, "background caller partial-P")} {
				row := rowOf(t, r, compare.GroupAPI, class)
				requireRow(t, row, compare.VerdictIncomplete, row.Recorded, row.Replayed, "background caller partial-P",
					"missing [2026-11-24T12:00:00Z, 2026-11-24T13:00:00Z)")
			}
			if row := rowOf(t, r, compare.GroupAPI, combined); *row.Recorded != 70 {
				t.Errorf("%s: the partial caller's events are not shown as a lower bound: %s", mode, int64Text(row.Recorded))
			}
		}
	})
	t.Run("coverage unknown, uncovered or missing", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, coverage, want string
		}{
			{"an unknown-status interval", "[" + coverage("2026-11-23T00:00:00Z", "2026-11-30T00:00:00Z", "unknown") + "]",
				"[2026-11-23T00:00:00Z, 2026-11-30T00:00:00Z) is unknown"},
			{"an hour no interval covers", "[" + coverage("2026-11-23T00:00:00Z", "2026-11-24T11:00:00Z", "complete") + "," +
				coverage("2026-11-24T12:00:00Z", "2026-11-30T00:00:00Z", "complete") + "]", "[2026-11-24T11:00:00Z, 2026-11-24T12:00:00Z) is unknown"},
			{"no observation_coverage", "", "no observation_coverage"},
		} {
			bg := background(t, callerSpec{id: "uncovered-U", relation: capacity.RelationFixed, events: []string{observed("2026-11-24T09:40:00Z", 1)}, coverage: row.coverage})
			r := recorded(t, bg, bg)
			requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictIncomplete, new(int64(41)), new(int64(41)), "background caller uncovered-U", row.want)
		}
	})
	t.Run("a fully covered caller dropped from the replay", func(t *testing.T) {
		t.Parallel()
		r := recorded(t, background(t, fixedF), background(t))
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller fixed-F")), compare.VerdictFail, new(int64(30)), new(int64(0)),
			"no replayed counterpart")
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictFail, new(int64(70)), new(int64(40)))
	})
	t.Run("an unknown-relation caller with complete coverage", func(t *testing.T) {
		t.Parallel()
		bg := background(t, callerSpec{id: "unknown-V", relation: capacity.RelationUnknown, coverage: weekCovered, events: []string{observed("2026-11-24T09:45:00Z", 2)}})
		r := recorded(t, bg, bg)
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller unknown-V")), compare.VerdictPass, new(int64(2)), new(int64(2)))
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictPass, new(int64(42)), new(int64(42)))
		a := account(t, sim.ModeRecordedSchedule, nil, bg, limits, nil, capacity.CancellationPolicy{})
		if i := slices.IndexFunc(a.Budgets, func(b capacity.BudgetAccounting) bool { return b.Budget == coreBudget }); i < 0 || a.Budgets[i].Verdict != capacity.VerdictIncomplete {
			t.Fatalf("the accounting of the unknown-relation caller's budget is %+v", a.Budgets)
		}
	})
	t.Run("a complete interval with no events is an exact zero", func(t *testing.T) {
		t.Parallel()
		bg := background(t, callerSpec{id: "zero-Z", relation: capacity.RelationFixed, coverage: weekCovered})
		r := recorded(t, bg, bg)
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "background caller zero-Z")), compare.VerdictPass, new(int64(0)), new(int64(0)))
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictPass, new(int64(40)), new(int64(40)))
	})
	t.Run("the webhook canceller's per-event bound with no complete coverage", func(t *testing.T) {
		t.Parallel()
		id := "dispatch-webhook-canceller"
		bg := background(t, callerSpec{id: id, relation: capacity.RelationArrivalDriven, owner: [2]string{"app_installation", "100000002"}, mapping: cancellationMapping,
			events: []string{observed("2026-11-24T09:45:00Z", 2)}})
		policy := capacity.CancellationPolicy{CancellerCaller: &id, Acts: []capacity.CancelActPolicy{{Act: capacity.ActWebhook, APICalls: capacity.CancelCalls{
			Status: capacity.CallsBounded, Source: "acme/widgets#7310", Bound: &capacity.CallBound{Source: "acme/widgets#7310",
				PerEvent: []capacity.EventBound{{Event: "merge_group checks_requested", Calls: 3, CoreCalls: 3}}}}}}}
		cancels := []capacity.SimulatedCancel{{Repository: repo, Attempt: "run-1/1", Act: capacity.ActWebhook, Reason: sim.CancelGroupReplaced,
			At: utc("2026-11-24T09:45:00Z"), Stop: utc("2026-11-24T09:46:00Z")}}
		r := compared(t, inputsOf(t, in, e, e, bg, limits), playedStream(t, sim.ModeSimulatedHistorical, m, burstPlays(0), bg, limits, cancels, policy))
		row := rowOf(t, r, compare.GroupAPI, budgetRow(webhookBudget, "combined busiest 60 minutes"))
		requireRow(t, row, compare.VerdictIncomplete, new(int64(2)), new(int64(3)), "background caller "+id, "no observation_coverage")
		bound := rowOf(t, r, compare.GroupAPI, budgetRow(webhookBudget, "bounded contribution: the webhook canceller's calls for the cancel of run-1/1 at 2026-11-24T09:45:00Z"))
		requireRow(t, bound, compare.VerdictReported, nil, new(int64(3)), "enters the limit comparison")
	})
	t.Run("a combined use 5 above the raw one in simulated historical mode", func(t *testing.T) {
		t.Parallel()
		bg := background(t, fixedF)
		plays := append(burstPlays(0), burstPlays(time.Millisecond)[:5]...)
		r := historical(t, bg, plays)
		requireRow(t, rowOf(t, r, compare.GroupAPI, combined), compare.VerdictReported, new(int64(70)), new(int64(75)), "5 above the raw 70")
		requireVerdict(t, r, compare.GroupAPI, compare.VerdictPass)
	})
}

func TestReaderWindowsStayOutOfRecordedComparisons(t *testing.T) {
	t.Parallel()
	in, limits := fixtureInput(), fixtureLimits(t)
	fixed := callerSpec{id: "fixed-poller", relation: capacity.RelationFixed, events: []string{observed("2026-11-23T10:30:00Z", 5)}, coverage: weekCovered}
	reader := func(prefix, start, end, cov string) callerSpec {
		return callerSpec{id: prefix + start, relation: capacity.RelationBounded, owner: [2]string{"app_installation", "100000001"}, coverage: cov,
			bound: fmt.Sprintf(`{"interval":{"end":%q,"start":%q},"justification":"the reading's schedule: at most 40 reads","value":40}`, end, start)}
	}
	without := background(t, fixed)
	with := background(t, fixed, reader(capacity.ReaderReadingPrefix, "2026-11-23T08:00:00Z", "2026-11-23T09:00:00Z", ""),
		reader(capacity.ReaderResultsPrefix, "2026-11-24T08:00:00Z", "2026-11-24T09:00:00Z", "["+coverage("2026-11-24T08:00:00Z", "2026-11-24T09:00:00Z", "complete")+"]"))
	for _, row := range []struct {
		name   string
		stream func(bg capacity.BackgroundManifest) compare.Stream
	}{
		{"recorded-schedule", func(bg capacity.BackgroundManifest) compare.Stream {
			return recordedStream(t, in, fixtureExport(t), bg, limits)
		}},
		{"simulated historical", func(bg capacity.BackgroundManifest) compare.Stream {
			return simulatedStream(t, in, fixtureExport(t), time.Second, bg, limits)
		}},
	} {
		plain := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), without, limits), row.stream(without))
		windows := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), with, limits), row.stream(with))
		if !reflect.DeepEqual(plain, windows) {
			g, _ := windows.Group(compare.GroupAPI)
			t.Errorf("%s: the reader App's windows change the report from %s to %s:\n%s", row.name, plain.Verdict, windows.Verdict, rowsText(g.Rows))
		}
		if plain.Verdict != compare.VerdictPass {
			t.Errorf("%s: the stream is %s", row.name, plain.Verdict)
		}
	}
}
