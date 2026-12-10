package compare_test

//ci:reads packages/daemon/internal/sim/capacity/selection/testdata/provenance/* the historical-mode tests read cr-select's captured runs, jobs, workflow files and bounds
//ci:reads packages/daemon/internal/sim/raw/testdata/captured/github/timeline-6097.json TestARunWhoseWorkflowIsAbsentAtItsHeadPassesBothHistoricalModes reads the review that started run 46195915320

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
func (c *playClock) RequestIncomplete(reason string)            { c.gaps = append(c.gaps, reason) }

func (c *playClock) Emit(ev sim.CapacityEvent) int {
	ev.At = c.now
	c.events = append(c.events, ev)
	return len(c.events) - 1
}

// recordedRecords is the product's recorded-schedule play of in over the fixture week: the runs
// capacity.RecordedSchedule plays, checked against their proven workflow revisions, played by
// jobs.Recorded at their recorded moments, as the records it makes.
func recordedRecords(t *testing.T, in capacity.Inputs) []sim.CapacityEvent {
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
	return clock.events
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
// play (recordedRecords), each traced job instance placed from templates, bound to in
// (capacity.BindTraces, capacity.TraceSet.Place), and the run's accounting under bg and limits.
func recordedStream(t *testing.T, in capacity.Inputs, templates *export, bg capacity.BackgroundManifest, limits capacity.LimitManifest) compare.Stream {
	t.Helper()
	records := recordedRecords(t, in)
	o, manifestDigest, bindingsDigest := templates.read(t)
	set, err := capacity.BindTraces(in, o.Manifest, manifestDigest, o.Bindings, bindingsDigest, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	contributions, err := set.Place(string(sim.ModeRecordedSchedule), jobs.TracedInstances(records, map[string]bool{repo: true}))
	if err != nil {
		t.Fatal(err)
	}
	return compare.StreamOf(string(sim.ModeRecordedSchedule), records, spanFrom, spanEnd, contributions,
		account(t, sim.ModeRecordedSchedule, contributions, bg, limits, nil, capacity.CancellationPolicy{}))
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
	return compare.StreamOf(string(mode), nil, spanFrom, spanEnd, contributions, account(t, mode, contributions, bg, limits, cancels, policy))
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
// instance of job 71001 and one of job 72001, each ready and started after its source's recorded
// start and run for its source's recorded time (neither has a wait step), each placed from
// templates on its own simulated clock (capacity.TraceSet.Place under simulated historical mode,
// its requests' parts from their steps), with the run's accounting under bg and limits, and each
// record of extra after them, which a repository other than acme/widgets is the subject of where it
// names a job.
func simulatedStream(t *testing.T, in capacity.Inputs, templates *export, after time.Duration, bg capacity.BackgroundManifest, limits capacity.LimitManifest,
	extra ...sim.CapacityEvent) compare.Stream {
	t.Helper()
	var records []sim.CapacityEvent
	for _, source := range []struct {
		run, job      int64
		event         string
		revision      string
		name          string
		matrix        []sim.MatrixValue
		recordedStart time.Time
		recorded      time.Duration
	}{
		{7001, 71001, "pull_request", revisionA, "build", nil, startA, 5 * time.Minute},
		{7002, 72001, "merge_group", revisionB, "build (ubuntu-24.04)", []sim.MatrixValue{{Key: "os", Value: "ubuntu-24.04"}}, startB, 10 * time.Minute},
	} {
		id := "copy-1/run-" + strconv.FormatInt(source.run, 10)
		start := source.recordedStart.Add(after)
		job := func(ended time.Time) *sim.JobRecord {
			record := &sim.JobRecord{Instance: id + "/build", Attempt: id + "/1", Workflow: ciWorkflow, Key: "build", Name: source.name, Matrix: source.matrix,
				ReadyAt: start, StartedAt: start, EndedAt: ended, Source: &sim.JobSource{RunID: source.run, RunAttempt: 1, JobID: source.job}}
			if !ended.IsZero() {
				record.Outcome = "success"
			}
			return record
		}
		records = append(records,
			sim.CapacityEvent{Kind: sim.EventWorkflowCreated, At: start.Add(-time.Minute), Repo: repo, Run: &sim.RunRecord{Run: id, Attempt: id + "/1", Number: 1,
				Event: source.event, Workflow: ciWorkflow, Revision: source.revision, SourceRun: source.run}},
			sim.CapacityEvent{Kind: sim.EventJobReady, At: start, Repo: repo, Job: job(time.Time{})},
			sim.CapacityEvent{Kind: sim.EventJobStarted, At: start, Repo: repo, Job: job(time.Time{})},
			sim.CapacityEvent{Kind: sim.EventJobEnded, At: start.Add(source.recorded), Repo: repo, Job: job(start.Add(source.recorded))})
	}
	records = append(records, extra...)
	o, manifestDigest, bindingsDigest := templates.read(t)
	set, err := capacity.BindTraces(in, o.Manifest, manifestDigest, o.Bindings, bindingsDigest, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	contributions, err := set.Place(string(sim.ModeSimulatedHistorical), jobs.TracedInstances(records, map[string]bool{repo: true}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range contributions {
		if c.Status != capacity.ContributionComplete {
			t.Fatalf("instance %s's simulated placement is %s: %v", c.Instance, c.Status, c.Reasons)
		}
	}
	return compare.StreamOf(string(sim.ModeSimulatedHistorical), records, spanFrom, spanEnd, contributions,
		account(t, sim.ModeSimulatedHistorical, contributions, bg, limits, nil, capacity.CancellationPolicy{}))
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

// The historical modes' fixtures. legionRepo is the repository of cr-select's captured provenance
// fixtures (../selection/testdata/provenance/CAPTURED.md), whose runs, jobs, workflow files and
// bounds these tests read as the capacity input holds them.
const legionRepo = "cybermonklabs/legion"

func provenanceFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "selection", "testdata", "provenance", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func capturedRun(t *testing.T, id int64) raw.Run {
	t.Helper()
	run, err := raw.ParseRun(provenanceFile(t, fmt.Sprintf("run-%d.json", id)))
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// capturedJobs is every job of run id's captured jobs listing: one page, or `--paginate --slurp`'s
// array of pages.
func capturedJobs(t *testing.T, id int64) []raw.Job {
	t.Helper()
	data := bytes.TrimSpace(provenanceFile(t, fmt.Sprintf("jobs-%d.json", id)))
	pages := []json.RawMessage{data}
	if data[0] == '[' {
		pages = nil
		if err := json.Unmarshal(data, &pages); err != nil {
			t.Fatal(err)
		}
	}
	var out []raw.Job
	for _, page := range pages {
		_, jobs, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatalf("the jobs of run %d: %v", id, err)
		}
		out = append(out, jobs...)
	}
	return out
}

// capturedRepository is legionRepo, a project repository, holding each captured run named with its
// captured jobs.
func capturedRepository(t *testing.T, runs ...int64) *raw.CapacityRepository {
	t.Helper()
	r := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: legionRepo}, DefaultBranch: "main", Jobs: map[int64][]raw.Job{}}
	for _, id := range runs {
		r.Runs = append(r.Runs, capturedRun(t, id))
		r.Jobs[id] = capturedJobs(t, id)
	}
	return r
}

// withRepository is in with one more repository, its runs' provenance as given.
func withRepository(in capacity.Inputs, name string, r *raw.CapacityRepository, provenance ...selection.Provenance) capacity.Inputs {
	out := in
	out.Repositories, out.Selection = maps.Clone(in.Repositories), maps.Clone(in.Selection)
	out.Repositories[name] = r
	out.Selection[name] = &selection.Facts{Provenance: provenance, Paths: []selection.RunPaths{}}
	return out
}

// exactAt is the provenance of a run of repository whose workflow revision is proven exact.
func exactAt(repository string, run raw.Run, revision string) selection.Provenance {
	return selection.Provenance{Repository: repository, Run: run.ID, Attempt: run.Attempt, Event: run.Event, Workflow: run.Path, Status: selection.Exact,
		WorkflowRevision: &selection.Revision{Commit: revision, Source: "controlled"}}
}

// boundFixture is a real source-(4) row of cr-select's, written from a clone with CAPTURED.md's
// commands: the run, its event, the activity entries of its base and head branches, each candidate
// tip's merged tree, the blob of each input there and each blob's bytes.
type boundFixture struct {
	Run        int64          `json:"run"`
	Workflow   string         `json:"workflow"`
	Event      string         `json:"event"`
	Action     string         `json:"action"`
	Label      *string        `json:"label"`
	Number     int            `json:"number"`
	Head       string         `json:"head"`
	HeadBranch string         `json:"head_branch"`
	Branch     string         `json:"branch"`
	CreatedAt  time.Time      `json:"created_at"`
	Activity   []raw.Activity `json:"activity"`
	ForkPoint  *struct {
		MergeBase    string   `json:"merge_base"`
		FirstParents []string `json:"first_parents"`
	} `json:"fork_point"`
	Candidates []struct {
		Tip        string `json:"tip"`
		MergedTree string `json:"merged_tree"`
		Clean      bool   `json:"clean"`
	} `json:"candidates"`
	Files      map[string]map[string]string `json:"files"`
	Blobs      map[string]string            `json:"blobs"`
	Controlled bool                         `json:"controlled"`
}

func readBound(t *testing.T, name string) boundFixture {
	t.Helper()
	var f boundFixture
	if err := json.Unmarshal(provenanceFile(t, name), &f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

// boundRepository answers a proof's git questions from a bound fixture's captured answers alone.
type boundRepository struct{ f boundFixture }

var errNotCaptured = errors.New("the captured bound holds no answer to this")

func (b boundRepository) HasCommit(string) (bool, error)              { return false, errNotCaptured }
func (b boundRepository) Parents(string) ([]string, error)            { return nil, errNotCaptured }
func (b boundRepository) OnFirstParents(string, string) (bool, error) { return false, errNotCaptured }
func (b boundRepository) Tree(string) (string, error)                 { return "", errNotCaptured }
func (b boundRepository) ChangedPaths(string, string) ([]string, error) {
	return nil, errNotCaptured
}
func (b boundRepository) CommitTree(string, []string, string, time.Time) (string, error) {
	return "", errNotCaptured
}
func (b boundRepository) ReverseApply(string, string, string, string, time.Time) (string, bool, error) {
	return "", false, errNotCaptured
}
func (b boundRepository) ListTree(string, string) (map[string]string, bool, error) {
	return nil, false, errNotCaptured
}

func (b boundRepository) MergeBase(head, _ string) (string, bool, error) {
	if b.f.ForkPoint == nil || head != b.f.Head {
		return "", false, errNotCaptured
	}
	return b.f.ForkPoint.MergeBase, true, nil
}

func (b boundRepository) FirstParents(string, string, time.Time) ([]string, error) {
	if b.f.ForkPoint == nil {
		return nil, errNotCaptured
	}
	return b.f.ForkPoint.FirstParents, nil
}

func (b boundRepository) MergeTree(base, head string) (string, bool, error) {
	for _, c := range b.f.Candidates {
		if c.Tip == base && head == b.f.Head {
			return c.MergedTree, c.Clean, nil
		}
	}
	return "", false, errNotCaptured
}

func (b boundRepository) Blob(tree, path string) (string, bool, error) {
	files, held := b.f.Files[tree]
	if !held {
		return "", false, errNotCaptured
	}
	blob, held := files[path]
	return blob, held, nil
}

func (b boundRepository) Contents(blob string) ([]byte, error) {
	content, held := b.f.Blobs[blob]
	if !held {
		return nil, errNotCaptured
	}
	return []byte(content), nil
}

// provenOver is the provenance cr-select's source-(4) proof gives run from the bound fixture f, its
// captured answers alone: each candidate's selection is the workflow's for the run's labeled pull
// request event, and the bound opens at the head's push.
func provenOver(t *testing.T, run raw.Run, f boundFixture) selection.Provenance {
	t.Helper()
	ev := selection.Event{Repository: legionRepo, Name: f.Event, Action: f.Action, Ref: fmt.Sprintf("refs/pull/%d/merge", f.Number), SHA: f.Head,
		RunID: strconv.FormatInt(f.Run, 10), Attempt: 1, Branch: f.Branch, BranchRead: true,
		Payload: map[string]any{"action": f.Action, "repository": map[string]any{"default_branch": "main"},
			"pull_request": map[string]any{"number": float64(f.Number), "draft": false, "labels": []any{},
				"head": map[string]any{"repo": map[string]any{"id": float64(1)}}, "base": map[string]any{"repo": map[string]any{"id": float64(1)}},
				"changed_files": float64(1), "additions": float64(1), "deletions": float64(0)}}}
	if f.Label != nil {
		ev.Payload["label"] = map[string]any{"name": *f.Label}
	}
	req := selection.BoundRequest{Repository: legionRepo, Run: run, Workflow: f.Workflow, Kind: selection.BoundMergeRef, Branch: f.Branch, Head: f.Head,
		Closes: f.CreatedAt, Activity: f.Activity, Git: boundRepository{f}, Controlled: f.Controlled,
		Evaluate: func(files selection.Files, set selection.InputSet) selection.Selection {
			return selection.Select(selection.Request{Workflow: f.Workflow, Revision: set.Tree, Event: ev, Files: files})
		}}
	for i := range f.Activity {
		a := &f.Activity[i]
		if a.Ref == "refs/heads/"+f.HeadBranch && a.After == f.Head && !a.At.After(f.CreatedAt) {
			req.Opens, req.OpensBy, req.OpenedBy = a.At, selection.OpensAtHeadPush, a
		}
	}
	if req.OpenedBy == nil {
		req.OpensBy = selection.OpensAtForkPoint
	}
	proof := selection.ProveBound(req)
	p := selection.Provenance{Repository: legionRepo, Run: run.ID, Attempt: run.Attempt, Event: run.Event, Workflow: run.Path, Status: proof.Status,
		PullRequest: f.Number, PullRequestHead: &selection.Revision{Commit: run.HeadSHA, Source: selection.SourceHeadSHA}, Proof: &proof}
	if proof.Status == selection.Incomplete {
		p.Reason, p.Detail = proof.Reason, proof.Detail
	}
	return p
}

// controlledPositive is a controlled input built from captured raw inputs: the controlled bound of
// run 45766172009 (bound-controlled.json: its captured run and activity, with one controlled main
// tip at 06:05:00), whose controlled candidate's e2e.yaml is the real blob 61cc673f with one comment
// line added, a second, explicitly distinct input set whose selection is the real one's.
func controlledPositive(t *testing.T) boundFixture {
	t.Helper()
	f := readBound(t, "bound-controlled.json")
	observed := readBound(t, "bound-45766172009.json").Candidates[0].MergedTree
	real := f.Blobs[f.Files[observed][f.Workflow]]
	content := real + "# A controlled comment: this input set is distinct from the observed one and selects the same jobs.\n"
	blob := raw.BlobSHA([]byte(content))
	for _, c := range f.Candidates {
		if c.MergedTree != observed {
			delete(f.Blobs, f.Files[c.MergedTree][f.Workflow])
			f.Files[c.MergedTree][f.Workflow] = blob
		}
	}
	f.Blobs[blob] = content
	return f
}

// historicalStream is the simulated-historical stream of in, simulatedStream's instances 1 s after
// their sources with each record of extra.
func historicalStream(t *testing.T, in capacity.Inputs, extra ...sim.CapacityEvent) compare.Stream {
	t.Helper()
	return simulatedStream(t, in, fixtureExport(t), time.Second, background(t), fixtureLimits(t), extra...)
}

// historicalReport and scheduleReport are the comparisons of in's simulated-historical stream
// (historicalStream) and of its recorded-schedule stream (recordedStream) with in's raw record.
func historicalReport(t *testing.T, in capacity.Inputs, extra ...sim.CapacityEvent) compare.Report {
	t.Helper()
	return compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), background(t), fixtureLimits(t)), historicalStream(t, in, extra...))
}

func scheduleReport(t *testing.T, in capacity.Inputs) compare.Report {
	t.Helper()
	return compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), background(t), fixtureLimits(t)),
		recordedStream(t, in, fixtureExport(t), background(t), fixtureLimits(t)))
}

// arrivalOf is a copy's ready arrival of repository's pull request.
func arrivalOf(repository string, pull int, copyID string, at time.Time) sim.CapacityEvent {
	return sim.CapacityEvent{Kind: sim.EventReadyArrival, At: at, Repo: repository, Copy: copyID,
		Arrival: &sim.ArrivalRecord{SourcePR: repository + "#" + strconv.Itoa(pull), ReadyAt: at}}
}

// runOf is the creation of a stream run of repository, identity id, of copyID and group ("" for
// none), of workflow on event, following the recorded run source.
func runOf(repository, copyID, id, group, workflow, event string, source int64, at time.Time) sim.CapacityEvent {
	return sim.CapacityEvent{Kind: sim.EventWorkflowCreated, At: at, Repo: repository, Copy: copyID,
		Run: &sim.RunRecord{Run: id, Attempt: id + "|1", Number: 1, Group: group, Event: event, Workflow: workflow, SourceRun: source}}
}

func requireMode(t *testing.T, r compare.Report, verdict string) {
	t.Helper()
	if r.Verdict == verdict {
		return
	}
	var b strings.Builder
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "%s [%s]:\n%s", g.Name, g.Verdict, rowsText(g.Rows))
	}
	t.Fatalf("the mode is %s, want %s:\n%s", r.Verdict, verdict, b.String())
}

// groupRow is the row of class in g.
func groupRow(t *testing.T, g compare.Group, class string) compare.Row {
	t.Helper()
	for _, row := range g.Rows {
		if row.Class == class {
			return row
		}
	}
	t.Fatalf("the %s group has no row %q; its rows:\n%s", g.Name, class, rowsText(g.Rows))
	return compare.Row{}
}

// revisionsOf is the report's recorded-run counts of repository.
func revisionsOf(t *testing.T, r compare.Report, repository string) compare.RevisionCounts {
	t.Helper()
	i := slices.IndexFunc(r.Revisions, func(c compare.RevisionCounts) bool { return c.Repository == repository })
	if i < 0 {
		t.Fatalf("the report counts no recorded run of %s: %+v", repository, r.Revisions)
	}
	return r.Revisions[i]
}

// requireCounts fails unless c counts exact, content_proven, selection_determined and unproven runs
// as given, in mode.
func requireCounts(t *testing.T, c compare.RevisionCounts, mode sim.CapacityMode, exact, contentProven, selectionDetermined, unproven int) {
	t.Helper()
	if c.Mode != string(mode) || c.Exact != exact || c.ContentProven != contentProven || c.SelectionDetermined != selectionDetermined || c.Unproven != unproven {
		t.Fatalf("the counts of %s are %+v; want %s %d/%d/%d/%d", c.Repository, c, mode, exact, contentProven, selectionDetermined, unproven)
	}
}

// mergeGroupRun is a recorded merge group's run of acme/widgets' ci.yaml for pull request pull, on the
// queue branch over base, created at created.
func mergeGroupRun(id int64, pull int, base, head, created string) raw.Run {
	return raw.Run{ID: id, Name: "CI", Event: "merge_group", Path: ciWorkflow, HeadBranch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-%s", pull, base), HeadSHA: head,
		Status: "completed", Conclusion: "success", Attempt: 1, Created: utc(created), Started: utc(created), Updated: utc(created),
		Group: &raw.QueueGroup{Base: "main", PullRequest: pull, BaseSHA: base}}
}

func TestTheHistoricalModeFailsBelowTheRecord(t *testing.T) {
	t.Parallel()
	// Two more recorded merge groups of pull request 5, runs 7003 at 09:49:30 and 7004 at 10:09:30 on
	// 2026-11-24, beside run 7002's 09:29:30: the busiest hour of the class's run starts,
	// [09:29:30, 10:29:30), holds 3.
	in := fixtureInput()
	for i, created := range []string{"2026-11-24T09:49:30Z", "2026-11-24T10:09:30Z"} {
		run := mergeGroupRun(int64(7003+i), 5, strings.Repeat(strconv.Itoa(3+i), 40), strings.Repeat(strconv.Itoa(5+i), 40), created)
		in.Repositories[repo].Runs = append(in.Repositories[repo].Runs, run)
		in.Selection[repo].Provenance = append(in.Selection[repo].Provenance, exactAt(repo, run, revisionB))
	}
	inputs := compare.Inputs{Capacity: in, Selection: selectionOf(t, in)}
	// stream starts a run of copy-1's n-th group at each moment given, following run 7002, 7003 and
	// 7004 in turn and 7004 after them, beside the run of 7001's pull request event.
	stream := func(starts ...string) compare.Stream {
		s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd, Runs: []compare.StreamRun{{Repository: repo, Run: "copy-1/run-7001",
			Attempt: "copy-1/run-7001/1", Number: 1, Workflow: ciWorkflow, Event: "pull_request", At: utc("2026-11-23T09:59:30Z"), SourceRun: 7001}}}
		for i, start := range starts {
			id := fmt.Sprintf("copy-1/s1/g%d|%s", i+1, ciWorkflow)
			s.Runs = append(s.Runs, compare.StreamRun{Repository: repo, Run: id, Attempt: id + "|1", Number: 1, Copy: "copy-1", Group: fmt.Sprintf("copy-1/s1/g%d", i+1),
				Workflow: ciWorkflow, Event: "merge_group", At: utc(start), SourceRun: min(7002+int64(i), 7004)})
		}
		return s
	}
	class := "runs of acme/widgets .github/workflows/ci.yaml on merge_group (queue-created)"
	// The third run starts at 10:30:00: no hour holds more than 2 of the stream's starts, 1 below the
	// record, which fails, though the count is the record's.
	below := compare.HistoricalScheduling(inputs, stream("2026-11-24T09:29:30Z", "2026-11-24T09:49:30Z", "2026-11-24T10:30:00Z"))
	requireRow(t, groupRow(t, below, class+" busiest 60 minutes of run starts"), compare.VerdictFail, new(int64(3)), new(int64(2)), "below the record's 3")
	requireRow(t, groupRow(t, below, class), compare.VerdictPass, new(int64(3)), new(int64(3)))
	if below.Verdict != compare.VerdictFail {
		t.Fatalf("the group is %s:\n%s", below.Verdict, rowsText(below.Rows))
	}
	// A fourth run at 10:19:30 puts 4 starts in one hour, 1 above the record: a reported row, which
	// fails nothing, and so is the queue-created class's count.
	above := compare.HistoricalScheduling(inputs, stream("2026-11-24T09:29:30Z", "2026-11-24T09:49:30Z", "2026-11-24T10:09:30Z", "2026-11-24T10:19:30Z"))
	requireRow(t, groupRow(t, above, class+" busiest 60 minutes of run starts"), compare.VerdictReported, new(int64(3)), new(int64(4)), "1 above the record's 3")
	requireRow(t, groupRow(t, above, class), compare.VerdictReported, new(int64(3)), new(int64(4)), "reported, not held to the record")
	if row := groupRow(t, above, class+" busiest 60 minutes of run starts"); *row.Difference != 1 || row.Sign != "+" || row.Unit != compare.UnitRuns {
		t.Errorf("the excess row is %d (%s) %s", *row.Difference, row.Sign, row.Unit)
	}
	if above.Verdict != compare.VerdictPass {
		t.Fatalf("the group is %s:\n%s", above.Verdict, rowsText(above.Rows))
	}
}

func TestTheHistoricalModeFailsBelowTheRecordedAPIPeak(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	m := fixtureExport(t).observations(t).Manifest
	inputs := inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits)
	played := func(plays []play) compare.Report {
		return compared(t, inputs, playedStream(t, sim.ModeSimulatedHistorical, m, plays, bg, limits, nil, capacity.CancellationPolicy{}))
	}
	// Job 71001's first read played 2 h late: no hour holds more than its other two reads, 2, below
	// the raw 3, on the trace part and on the combined use alike.
	spread := shifted(time.Second)
	spread[0].at, spread[0].response = spread[0].at.Add(2*time.Hour), new(spread[0].response.Add(2*time.Hour))
	r := played(spread)
	for _, what := range []string{"trace part busiest 60 minutes", "combined busiest 60 minutes"} {
		requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, what)), compare.VerdictFail, new(int64(3)), new(int64(2)), "below the raw 3")
	}
	// Every request played 5 s late: job 71001's third read, at 09:59:59.25 in the record, falls at
	// 10:00:04.25, after the reset at 10:00:03, so the reset window [09:00:03, 10:00:03) holds none of
	// its raw 1 and fails, on the trace part and combined; the next window's 3, above the raw 2, is
	// reported; and the busiest hour keeps the raw 3.
	r = played(shifted(5 * time.Second))
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part "+firstReset)), compare.VerdictFail, new(int64(1)), new(int64(0)), "below the raw 1")
	if row := rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "combined "+firstReset)); row.Verdict != compare.VerdictFail || *row.Recorded != 1 {
		t.Errorf("the combined first reset window is %s with the raw %s: %s", row.Verdict, int64Text(row.Recorded), row.Reason)
	}
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part "+secondReset)), compare.VerdictReported, new(int64(2)), new(int64(3)), "above the raw 2")
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "trace part busiest 60 minutes")), compare.VerdictPass, new(int64(3)), new(int64(3)))

	// With no recorded observations no budget's use is compared, which the API group says, and the
	// mode is incomplete, never pass.
	stream := simulatedStream(t, in, fixtureExport(t), time.Second, bg, limits)
	none := compared(t, inputsOf(t, in, nil, fixtureExport(t), bg, limits), stream)
	requireRow(t, rowOf(t, none, compare.GroupAPI, "api use against the recorded observations"), compare.VerdictIncomplete, nil, nil, "no recorded observations")
	requireMode(t, none, compare.VerdictIncomplete)
	// A recorded reference whose line of job 71001's first read is unmapped: that job's raw timing is
	// incomplete, so each row of the core budget compares nothing and says why, the GraphQL budget's
	// compare as usual, and the mode is incomplete.
	unmapped := fixtureExport(t)
	line := unmapped.line(t, traceA, 1, compare.EventRequest)
	line["basis"], line["reason"], line["utc_ns"], line["mono_ns"], line["offset_origin_mono_ns"] = compare.BasisUnmapped, "no anchor", nil, nil, nil
	partial := compared(t, inputsOf(t, in, unmapped, fixtureExport(t), bg, limits), stream)
	for _, what := range []string{"trace part busiest 60 minutes", "combined busiest 60 minutes", "trace part " + firstReset, "combined " + secondReset} {
		row := rowOf(t, partial, compare.GroupAPI, budgetRow(coreBudget, what))
		requireRow(t, row, compare.VerdictIncomplete, row.Recorded, row.Replayed, "reference line 2 (request 1 of trace trace-7001-build) is unmapped: no anchor")
	}
	requireRow(t, rowOf(t, partial, compare.GroupAPI, budgetRow(graphQLBudget, "combined busiest 60 minutes")), compare.VerdictPass, new(int64(3)), new(int64(3)))
	requireNoRow(t, partial, compare.GroupAPI, compare.VerdictFail)
	requireMode(t, partial, compare.VerdictIncomplete)
}

// The two holds of the recorded workflows (capacity.WaitSteps), as the jobs' steps name them: ci.yaml
// ci-ok's, at holdRevision, a hand-written ci.yaml whose ci-ok job runs ci-ok-hold.sh; and
// large-pr-lanes.yaml ci-ok's at 2c439512, the captured file.
const (
	ciOkHold      = "Hold a failing verdict until this group is the front of the queue"
	largePRHold   = "Wait for the approval-time run's verdict and conclude as it did"
	lanesWorkflow = ".github/workflows/large-pr-lanes.yaml"
	lanesRevision = "2c439512d765dd64a910bdf2e45408e6a3942a1b"
)

var holdRevision = strings.Repeat("9", 40)

// holdInput is the fixture input with, for each hold, three recorded ci-ok jobs of runs at its
// workflow's revision, each its run's one job: one whose hold ran, one whose hold step was skipped,
// and one whose steps were not read. ci.yaml's (merge_group runs 9001 to 9003): job 91001 ran from
// 10:00:00 to 10:30:00 on 2026-11-25, 1800 s, its hold from 10:00:05 to 10:20:05, 1200 s, so its
// intrinsic time is 600 s; job 91002 ran 600 s with its hold skipped. large-pr-lanes.yaml's
// (pull_request_review runs 9101 to 9103): job 91101 ran from 12:00:00 to 12:50:00, 3000 s, its hold
// from 12:00:05 to 12:45:05, 2700 s, so its intrinsic time is 300 s; job 91102 ran 300 s with its
// hold skipped.
func holdInput(t *testing.T) capacity.Inputs {
	t.Helper()
	in := fixtureInput()
	r := in.Repositories[repo]
	ci := "on: [merge_group]\njobs:\n  ci-ok:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: " + ciOkHold + "\n        run: .github/scripts/ci-ok-hold.sh\n"
	lanes := string(provenanceFile(t, "large-pr-lanes-2c439512.yaml"))
	r.Sources = append(r.Sources, raw.SourceFile{Repository: repo, Revision: holdRevision, Path: ciWorkflow, Content: &ci},
		raw.SourceFile{Repository: repo, Revision: lanesRevision, Path: lanesWorkflow, Content: &lanes})
	success, skipped, runner := "success", "skipped", "runner-1"
	step := func(name, conclusion string, times ...string) raw.Step {
		s := raw.Step{Name: name, Status: "completed", Conclusion: &conclusion}
		if len(times) == 2 {
			s.Started, s.Completed = new(utc(times[0])), new(utc(times[1]))
		}
		return s
	}
	for _, row := range []struct {
		run, job        int64
		workflow, event string
		revision        string
		started, ended  string
		steps           []raw.Step
	}{
		{9001, 91001, ciWorkflow, "merge_group", holdRevision, "2026-11-25T10:00:00Z", "2026-11-25T10:30:00Z", []raw.Step{
			step("Set up job", success, "2026-11-25T10:00:00Z", "2026-11-25T10:00:05Z"), step(ciOkHold, success, "2026-11-25T10:00:05Z", "2026-11-25T10:20:05Z"),
			step("Complete job", success, "2026-11-25T10:20:05Z", "2026-11-25T10:30:00Z")}},
		{9002, 91002, ciWorkflow, "merge_group", holdRevision, "2026-11-25T11:00:00Z", "2026-11-25T11:10:00Z", []raw.Step{
			step("Set up job", success, "2026-11-25T11:00:00Z", "2026-11-25T11:00:05Z"), step(ciOkHold, skipped),
			step("Complete job", success, "2026-11-25T11:00:05Z", "2026-11-25T11:10:00Z")}},
		{9003, 91003, ciWorkflow, "merge_group", holdRevision, "2026-11-25T11:30:00Z", "2026-11-25T12:00:00Z", nil},
		{9101, 91101, lanesWorkflow, "pull_request_review", lanesRevision, "2026-11-25T12:00:00Z", "2026-11-25T12:50:00Z", []raw.Step{
			step("Set up job", success, "2026-11-25T12:00:00Z", "2026-11-25T12:00:05Z"), step(largePRHold, success, "2026-11-25T12:00:05Z", "2026-11-25T12:45:05Z"),
			step("Complete job", success, "2026-11-25T12:45:05Z", "2026-11-25T12:50:00Z")}},
		{9102, 91102, lanesWorkflow, "pull_request_review", lanesRevision, "2026-11-25T13:00:00Z", "2026-11-25T13:05:00Z", []raw.Step{
			step("Set up job", success, "2026-11-25T13:00:00Z", "2026-11-25T13:00:05Z"), step(largePRHold, skipped),
			step("Complete job", success, "2026-11-25T13:00:05Z", "2026-11-25T13:05:00Z")}},
		{9103, 91103, lanesWorkflow, "pull_request_review", lanesRevision, "2026-11-25T14:00:00Z", "2026-11-25T14:50:00Z", nil},
	} {
		started, ended := utc(row.started), utc(row.ended)
		run := raw.Run{ID: row.run, Name: "hold", Event: row.event, Path: row.workflow, HeadBranch: "main", HeadSHA: row.revision, Status: "completed", Conclusion: "success",
			Attempt: 1, Created: started, Started: started, Updated: ended}
		r.Runs = append(r.Runs, run)
		r.Jobs[row.run] = []raw.Job{{ID: row.job, Name: "ci-ok", RunID: row.run, Attempt: 1, Created: &started, Started: &started, Completed: &ended, Status: "completed",
			Conclusion: &success, RunnerName: &runner, Labels: []string{"ubuntu-24.04"}, Steps: row.steps}}
		in.Selection[repo].Provenance = append(in.Selection[repo].Provenance, exactAt(repo, run, row.revision))
	}
	return in
}

// heldInstance is a simulated job instance of source job id of run that starts at start and ends end
// later, outcome its conclusion, its hold reason waiting from each wait's first moment to its second,
// with a read every minute between them.
func heldInstance(id string, run, job int64, start time.Time, end time.Duration, outcome, reason string, waits ...[2]time.Duration) compare.StreamJob {
	ended := start.Add(end)
	in := compare.StreamJob{Repository: repo, Instance: id, Attempt: id + "|attempt", Name: "ci-ok", Source: &sim.JobSource{RunID: run, RunAttempt: 1, JobID: job},
		Ready: &start, Started: &start, Ended: &ended, Outcome: outcome}
	for _, w := range waits {
		for at := w[0]; at < w[1]; at += time.Minute {
			in.Waits = append(in.Waits, compare.StreamWait{Reason: reason, State: "behind_front", Waiting: true, At: start.Add(at)})
		}
		in.Waits = append(in.Waits, compare.StreamWait{Reason: reason, State: "at_front", Waiting: false, At: start.Add(w[1])})
	}
	return in
}

func TestIntrinsicWorkEqualsTheRecordedJobLessItsWaitSteps(t *testing.T) {
	t.Parallel()
	inputs := compare.Inputs{Capacity: holdInput(t)}
	for _, hold := range []struct {
		name          string
		runs, jobs    [3]int64
		step          string
		recorded, raw time.Duration
		wait          time.Duration
	}{
		{"ci.yaml ci-ok's hold", [3]int64{9001, 9002, 9003}, [3]int64{91001, 91002, 91003}, ciOkHold, 30 * time.Minute, 10 * time.Minute, 15 * time.Minute},
		{"large-pr-lanes.yaml ci-ok's hold", [3]int64{9101, 9102, 9103}, [3]int64{91101, 91102, 91103}, largePRHold, 50 * time.Minute, 5 * time.Minute, 20 * time.Minute},
	} {
		t.Run(hold.name, func(t *testing.T) {
			t.Parallel()
			start := utc("2026-11-26T10:00:00Z")
			wait := [2]time.Duration{5 * time.Second, 5*time.Second + hold.wait}
			// Each instance starts at 10:00:00 on 2026-11-26 and begins its hold 5 s in, as its source
			// did; one that waits does so for hold.wait, another length than the recorded hold.
			rows := []struct {
				name     string
				job      compare.StreamJob
				verdict  string
				replayed time.Duration
			}{
				{"its source's time less its hold, its wait modeled", heldInstance("modeled", hold.runs[0], hold.jobs[0], start, hold.raw+hold.wait, "success", hold.step, wait),
					compare.VerdictPass, hold.raw},
				{"the hold kept inside its intrinsic time and modeled again", heldInstance("twice", hold.runs[0], hold.jobs[0], start, hold.recorded+hold.wait, "success",
					hold.step, wait), compare.VerdictFail, hold.recorded},
				{"the hold taken as intrinsic work with no wait modeled", heldInstance("whole", hold.runs[0], hold.jobs[0], start, hold.recorded, "success", hold.step),
					compare.VerdictFail, hold.recorded},
				{"a source whose hold step was skipped, at its whole recorded time", heldInstance("skipped", hold.runs[1], hold.jobs[1], start, hold.raw, "success", hold.step),
					compare.VerdictPass, hold.raw},
				{"a cancelled instance within its source's time", heldInstance("cancelled", hold.runs[0], hold.jobs[0], start, hold.raw/2+hold.wait, "cancelled", hold.step, wait),
					compare.VerdictPass, hold.raw / 2},
				{"a cancelled instance past its source's time", heldInstance("overrun", hold.runs[0], hold.jobs[0], start, hold.raw+time.Minute, "cancelled", hold.step),
					compare.VerdictFail, hold.raw + time.Minute},
			}
			s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd}
			for _, row := range rows {
				s.Jobs = append(s.Jobs, row.job)
			}
			g := compare.Intrinsic(inputs, s)
			for i, row := range rows {
				class := fmt.Sprintf("intrinsic work of job instance %s of %s (source job %d of run %d attempt 1)", row.job.Instance, repo, row.job.Source.JobID, row.job.Source.RunID)
				got := groupRow(t, g, class)
				requireRow(t, got, row.verdict, new(int64(hold.raw)), new(int64(row.replayed)))
				if i == 0 && got.Unit != compare.UnitNanoseconds {
					t.Errorf("%s: the row's unit is %s", row.name, got.Unit)
				}
			}
			if g.Verdict != compare.VerdictFail {
				t.Fatalf("the group is %s:\n%s", g.Verdict, rowsText(g.Rows))
			}
			// The passing rows alone pass.
			s.Jobs = []compare.StreamJob{rows[0].job, rows[3].job, rows[4].job}
			if g := compare.Intrinsic(inputs, s); g.Verdict != compare.VerdictPass {
				t.Fatalf("the passing rows' group is %s:\n%s", g.Verdict, rowsText(g.Rows))
			}
			// One whose source job's steps were not read makes the group incomplete, naming it.
			s.Jobs = append(s.Jobs, heldInstance("unread", hold.runs[2], hold.jobs[2], start, hold.raw, "success", hold.step))
			g = compare.Intrinsic(inputs, s)
			class := fmt.Sprintf("intrinsic work of job instance unread of %s (source job %d of run %d attempt 1)", repo, hold.jobs[2], hold.runs[2])
			requireRow(t, groupRow(t, g, class), compare.VerdictIncomplete, nil, new(int64(hold.raw)), fmt.Sprintf("job %d", hold.jobs[2]), "its steps were not read")
			if g.Verdict != compare.VerdictIncomplete {
				t.Fatalf("the group is %s:\n%s", g.Verdict, rowsText(g.Rows))
			}
		})
	}
}

// pairedInput is acme/widgets with pull_request run 9201 of ci.yaml created 09:55:00 on 2026-11-24
// and its three jobs, each with a runner and one step: A (`alpha`) created 10:00:00, started
// 10:01:30 and completed 10:06:30; B (`beta`) 11:00:00, 11:02:00 and 11:10:00; C (`gamma`) 12:00:00,
// 12:01:00 and 12:05:00.
func pairedInput() capacity.Inputs {
	success, runner := "success", "runner-1"
	job := func(id int64, name, created, started, completed string) raw.Job {
		c, s, e := utc(created), utc(started), utc(completed)
		return raw.Job{ID: id, Name: name, RunID: 9201, Attempt: 1, Created: &c, Started: &s, Completed: &e, Status: "completed", Conclusion: &success,
			RunnerName: &runner, Labels: []string{"ubuntu-24.04"}, Steps: []raw.Step{{Number: 1, Name: "Run " + name, Status: "completed", Conclusion: &success, Started: &s, Completed: &e}}}
	}
	r := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: repo}, DefaultBranch: "main",
		Runs: []raw.Run{{ID: 9201, Name: "CI", Event: "pull_request", Path: ciWorkflow, HeadBranch: "feature", HeadSHA: strings.Repeat("a", 40), Status: "completed",
			Conclusion: "success", Attempt: 1, Created: utc("2026-11-24T09:55:00Z"), Started: utc("2026-11-24T09:55:00Z"), Updated: utc("2026-11-24T12:05:00Z")}},
		Jobs: map[int64][]raw.Job{9201: {
			job(92011, "alpha", "2026-11-24T10:00:00Z", "2026-11-24T10:01:30Z", "2026-11-24T10:06:30Z"),
			job(92012, "beta", "2026-11-24T11:00:00Z", "2026-11-24T11:02:00Z", "2026-11-24T11:10:00Z"),
			job(92013, "gamma", "2026-11-24T12:00:00Z", "2026-11-24T12:01:00Z", "2026-11-24T12:05:00Z"),
		}}}
	return capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{repo: r}}
}

// instanceOf is a simulated job instance named name of the stream run whose attempt is attempt, ready,
// started and ended at the moments given ("" for none), its intrinsic work from job 71001.
func instanceOf(attempt, name, ready, started, ended string) compare.StreamJob {
	moment := func(s string) *time.Time {
		if s == "" {
			return nil
		}
		return new(utc(s))
	}
	return compare.StreamJob{Repository: repo, Instance: attempt + "|" + name, Attempt: attempt, Workflow: ciWorkflow, Key: name, Name: name,
		Source: &sim.JobSource{RunID: 7001, RunAttempt: 1, JobID: 71001}, Ready: moment(ready), Started: moment(started), Ended: moment(ended), Outcome: "success"}
}

func TestTheJobReportPairsEachInstanceWithItsRawJob(t *testing.T) {
	t.Parallel()
	const attempt = "pr_event:copy-1/9201|.github/workflows/ci.yaml|1"
	s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd,
		Runs: []compare.StreamRun{{Repository: repo, Run: strings.TrimSuffix(attempt, "|1"), Attempt: attempt, Number: 1, Copy: "copy-1", Workflow: ciWorkflow,
			Event: "pull_request", At: utc("2026-11-24T09:55:00Z"), SourceRun: 9201}},
		// The instances of A, B and C, each sharing one template, which is no counterpart.
		Jobs: []compare.StreamJob{
			instanceOf(attempt, "alpha", "2026-11-24T10:00:30Z", "2026-11-24T10:03:30Z", "2026-11-24T10:08:00Z"),
			instanceOf(attempt, "beta", "2026-11-24T10:59:45Z", "2026-11-24T11:01:00Z", "2026-11-24T11:09:15Z"),
			instanceOf(attempt, "gamma", "2026-11-24T12:00:00Z", "2026-11-24T12:01:00Z", "2026-11-24T12:05:00Z"),
		}}
	report := compare.JobReportOf(compare.Inputs{Capacity: pairedInput()}, s)
	if len(report.Unmatched) != 0 || len(report.Pairs) != 3 {
		t.Fatalf("the report pairs %d instances and leaves %+v unmatched", len(report.Pairs), report.Unmatched)
	}
	type want struct {
		difference, raw, simulated time.Duration
		sign                       string
	}
	second := time.Second
	for i, row := range []struct {
		job      int64
		measures map[string]want
	}{
		// A: ready +30 s, start +120 s, effective end +90 s, wait +90 s (180 s against 90 s),
		// duration -30 s (270 s against 300 s).
		{92011, map[string]want{compare.MeasureReady: {30 * second, 0, 0, "+"}, compare.MeasureStart: {120 * second, 0, 0, "+"}, compare.MeasureEnd: {90 * second, 0, 0, "+"},
			compare.MeasureWait: {90 * second, 90 * second, 180 * second, "+"}, compare.MeasureDuration: {-30 * second, 300 * second, 270 * second, "-"}}},
		// B: ready -15 s, start -60 s, effective end -45 s, wait -45 s (75 s against 120 s),
		// duration +15 s (495 s against 480 s).
		{92012, map[string]want{compare.MeasureReady: {-15 * second, 0, 0, "-"}, compare.MeasureStart: {-60 * second, 0, 0, "-"}, compare.MeasureEnd: {-45 * second, 0, 0, "-"},
			compare.MeasureWait: {-45 * second, 120 * second, 75 * second, "-"}, compare.MeasureDuration: {15 * second, 480 * second, 495 * second, "+"}}},
		// C: every difference 0 s.
		{92013, map[string]want{compare.MeasureReady: {0, 0, 0, "0"}, compare.MeasureStart: {0, 0, 0, "0"}, compare.MeasureEnd: {0, 0, 0, "0"},
			compare.MeasureWait: {0, 60 * second, 60 * second, "0"}, compare.MeasureDuration: {0, 240 * second, 240 * second, "0"}}},
	} {
		pair := report.Pairs[i]
		if pair.Raw != (compare.RecordedJob{Repository: repo, Run: 9201, Attempt: 1, Job: row.job, Name: s.Jobs[i].Name}) || pair.Instance.Instance != s.Jobs[i].Instance ||
			pair.Instance.Event != "the pull_request event of recorded run 9201" || len(pair.Missing) != 0 {
			t.Fatalf("pair %d is %+v", i, pair)
		}
		for measure, w := range row.measures {
			d, held := pair.Difference(measure)
			if !held || d.Difference != w.difference || d.Sign != w.sign || d.Unit != compare.UnitSeconds {
				t.Errorf("job %d's %s difference is %+v; want %s %s s", row.job, measure, d, w.sign, w.difference)
			}
			if (measure == compare.MeasureWait || measure == compare.MeasureDuration) && (d.Raw != int64(w.raw) || d.Simulated != int64(w.simulated)) {
				t.Errorf("job %d's %s is %d ns against %d ns; want %s against %s", row.job, measure, d.Simulated, d.Raw, w.simulated, w.raw)
			}
		}
		// wait difference = start difference - ready difference, and duration difference = end
		// difference - start difference.
		ready, _ := pair.Difference(compare.MeasureReady)
		start, _ := pair.Difference(compare.MeasureStart)
		end, _ := pair.Difference(compare.MeasureEnd)
		wait, _ := pair.Difference(compare.MeasureWait)
		duration, _ := pair.Difference(compare.MeasureDuration)
		if wait.Difference != start.Difference-ready.Difference || duration.Difference != end.Difference-start.Difference {
			t.Errorf("job %d's differences do not add up: %+v", row.job, pair.Differences)
		}
	}
}

func TestTwoCopiesOfOneTemplateAreNotCollapsed(t *testing.T) {
	t.Parallel()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	// A candidate stream at the manifest multiplicity: copy-1 and copy-2 of pull request 5 each run
	// `build`, both drawn from job 71001's template, from 12:00:00 and 12:02:00 on 2026-11-25 for its
	// 300 s.
	var records []sim.CapacityEvent
	for i, copyID := range []string{"copy-1", "copy-2"} {
		id := "pr_event:" + copyID + "/7001|" + ciWorkflow
		start := utc("2026-11-25T12:00:00Z").Add(time.Duration(i) * 2 * time.Minute)
		job := func(ended time.Time) *sim.JobRecord {
			return &sim.JobRecord{Instance: id + "|1|build", Attempt: id + "|1", Workflow: ciWorkflow, Key: "build", Name: "build", ReadyAt: start, StartedAt: start,
				EndedAt: ended, Source: &sim.JobSource{RunID: 7001, RunAttempt: 1, JobID: 71001}}
		}
		records = append(records, runOf(repo, copyID, id, "", ciWorkflow, "pull_request", 0, start),
			sim.CapacityEvent{Kind: sim.EventJobStarted, At: start, Repo: repo, Copy: copyID, Job: job(time.Time{})},
			sim.CapacityEvent{Kind: sim.EventJobEnded, At: start.Add(5 * time.Minute), Repo: repo, Copy: copyID, Job: job(start.Add(5 * time.Minute))})
	}
	candidate := compare.StreamOf(string(sim.ModeCandidate), records, spanFrom, spanEnd, nil, capacity.Accounting{})
	if len(candidate.Jobs) != 2 || candidate.Jobs[0].Instance == candidate.Jobs[1].Instance {
		t.Fatalf("the stream holds %+v", candidate.Jobs)
	}
	// Each stays its own row of the intrinsic-work comparison, at job 71001's 300 s.
	g := compare.Intrinsic(compare.Inputs{Capacity: in}, candidate)
	for _, job := range candidate.Jobs {
		requireRow(t, groupRow(t, g, fmt.Sprintf("intrinsic work of job instance %s of %s (source job 71001 of run 7001 attempt 1)", job.Instance, repo)),
			compare.VerdictPass, new(int64(5*time.Minute)), new(int64(5*time.Minute)))
	}
	// Each holds a slot of the occupancy: both from 12:02:00 to 12:05:00.
	intervals, _ := compare.Occupancy(compare.Inputs{Capacity: in}, candidate)
	i := slices.IndexFunc(intervals, func(o compare.OccupancyInterval) bool { return o.From.Equal(utc("2026-11-25T12:02:00Z")) })
	if i < 0 || intervals[i].Simulated != 2 || intervals[i].Raw != 0 || !intervals[i].To.Equal(utc("2026-11-25T12:05:00Z")) {
		t.Fatalf("the occupancy is %+v", intervals)
	}
	// The job report pairs at multiplicity one alone: a candidate's comparison has none.
	if r := compared(t, inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits), candidate); r.Jobs != nil {
		t.Fatalf("the candidate stream's comparison has a job report: %+v", r.Jobs)
	}

	// At multiplicity one: copy-1 of pull request 5 builds two groups, the first taking its source's
	// one recorded group (run 7002), and an instance of each group's ci.yaml run runs `build
	// (ubuntu-24.04)` from job 72001's template. The first pairs with job 72001; the second's identity
	// matches no recorded event, so it is unmatched rather than paired by its template, and job 72001
	// pairs with one instance alone.
	s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd,
		Arrivals: []compare.StreamArrival{{Copy: "copy-1", Repository: repo, PullRequest: 5}}}
	for n, at := range []string{"2026-11-24T09:29:30Z", "2026-11-24T11:00:00Z"} {
		group := fmt.Sprintf("copy-1/s%d/g%d", n+1, n+1)
		id := group + "|" + ciWorkflow
		s.Groups = append(s.Groups, compare.StreamGroup{Group: group, Repository: repo, Copy: "copy-1", At: utc(at), ChecksVersion: "ruleset-1@1", ChecksDigest: "digest"})
		s.Runs = append(s.Runs, compare.StreamRun{Repository: repo, Run: id, Attempt: id + "|1", Number: 1, Copy: "copy-1", Group: group, Workflow: ciWorkflow,
			Event: "merge_group", At: utc(at), SourceRun: 7002})
		job := instanceOf(id+"|1", "build (ubuntu-24.04)", at, at, "")
		job.Source = &sim.JobSource{RunID: 7002, RunAttempt: 1, JobID: 72001}
		s.Jobs = append(s.Jobs, job)
	}
	jobs := compare.JobReportOf(compare.Inputs{Capacity: in}, s)
	if len(jobs.Pairs) != 1 || jobs.Pairs[0].Raw.Job != 72001 || jobs.Pairs[0].Instance.Instance != s.Jobs[0].Instance {
		t.Fatalf("the pairs are %+v", jobs.Pairs)
	}
	i = slices.IndexFunc(jobs.Unmatched, func(u compare.UnmatchedJob) bool {
		return u.Instance != nil && u.Instance.Instance == s.Jobs[1].Instance
	})
	if i < 0 || !strings.Contains(jobs.Unmatched[i].Reason, "the copy's group 2") || !strings.Contains(jobs.Unmatched[i].Reason, "had 1 recorded merge groups") {
		t.Fatalf("the second group's instance is not unmatched by its identity: %+v", jobs.Unmatched)
	}
	if slices.ContainsFunc(jobs.Unmatched, func(u compare.UnmatchedJob) bool { return u.Raw != nil && u.Raw.Job == 72001 }) {
		t.Fatal("job 72001 is both paired and unmatched")
	}
}

// lanesRepository is legionRepo holding run 46195915320, the pull_request_review run of
// large-pr-lanes.yaml created at 22:17:39 on 2026-11-28, with its jobs page; pull request 6097's
// captured timeline, whose review at 22:17:35 is the run's event, and the pull request as a record
// of it (open, its head the run's head branch, there since its timeline's first event, a review
// request at 21:02:06); and large-pr-lanes.yaml at 2c439512, captured, beside the contents read at
// the pull request head 0fd24ce0, which answered 404 because the file is absent there.
func lanesRepository(t *testing.T) *raw.CapacityRepository {
	t.Helper()
	r := capturedRepository(t, 46195915320)
	run := r.Runs[0]
	page, err := os.ReadFile(filepath.Join("..", "..", "raw", "testdata", "captured", "github", "timeline-6097.json"))
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := raw.ParseTimeline(page)
	if err != nil {
		t.Fatal(err)
	}
	var first []struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(page, &first); err != nil || len(first) == 0 || !first[0].CreatedAt.Before(run.Created.Add(-time.Hour)) {
		t.Fatalf("the timeline's first event %+v: %v", first, err)
	}
	r.Pulls = map[int]raw.PullRequest{6097: {Number: 6097, State: "open", HeadRef: run.HeadBranch, HeadSHA: run.HeadSHA, BaseRef: "main", BaseRepo: legionRepo,
		HeadRepo: legionRepo, DefaultBranch: "main", Created: first[0].CreatedAt.UTC(), Updated: run.Created}}
	r.Timelines = map[int][]raw.TimelineEvent{6097: timeline}
	lanes := string(provenanceFile(t, "large-pr-lanes-2c439512.yaml"))
	status, _, _ := strings.Cut(string(provenanceFile(t, "large-pr-lanes-at-0fd24ce0.http")), "\n")
	r.Sources = []raw.SourceFile{{Repository: legionRepo, Revision: lanesRevision, Path: lanesWorkflow, Content: &lanes},
		{Repository: legionRepo, Revision: run.HeadSHA, Path: lanesWorkflow, Unavailable: "the contents read answered " + strings.TrimSpace(status)}}
	return r
}

func TestARunWhoseWorkflowIsAbsentAtItsHeadPassesBothHistoricalModes(t *testing.T) {
	t.Parallel()
	r := lanesRepository(t)
	run := r.Runs[0]
	merge, err := selection.ParseCommit(provenanceFile(t, "commit-2c439512.json"))
	if err != nil {
		t.Fatal(err)
	}
	proven := selection.Prove(run, selection.Record{Repository: legionRepo, DefaultBranch: "main", Commits: map[string]selection.Commit{merge.SHA: merge}})
	if proven.Status != selection.Exact || proven.WorkflowRevision.Commit != lanesRevision {
		t.Fatalf("run 46195915320's provenance %+v", proven)
	}
	class := "runs of cybermonklabs/legion .github/workflows/large-pr-lanes.yaml on pull_request_review"
	trigger := "run 46195915320 of cybermonklabs/legion (.github/workflows/large-pr-lanes.yaml on pull_request_review) against its proven workflow revision"
	revision := "recorded run 46195915320 of cybermonklabs/legion (.github/workflows/large-pr-lanes.yaml on pull_request_review) at its proven workflow revision"
	// copyEvents are copy-6097's, of pull request 6097: its arrival, and its review event played at
	// its recorded offset, the run's creation, which starts the recorded run, its three jobs skipped.
	copyEvents := func() []sim.CapacityEvent {
		id := "pr_event:copy-6097/46195915320|" + lanesWorkflow
		events := []sim.CapacityEvent{arrivalOf(legionRepo, 6097, "copy-6097", utc("2026-11-28T22:00:00Z")),
			runOf(legionRepo, "copy-6097", id, "", lanesWorkflow, "pull_request_review", run.ID, run.Created)}
		for _, job := range r.Jobs[run.ID] {
			events = append(events, sim.CapacityEvent{Kind: sim.EventJobEnded, At: *job.Completed, Repo: legionRepo, Copy: "copy-6097", Job: &sim.JobRecord{
				Instance: id + "|1|" + job.Name, Attempt: id + "|1", Workflow: lanesWorkflow, Key: job.Name, Name: job.Name, EndedAt: *job.Completed, Outcome: "skipped"}})
		}
		return events
	}
	// Recorded-schedule mode plays the run, its trigger check passes at 2c439512, and its (workflow,
	// event) class counts it with no difference.
	in := withRepository(fixtureInput(), legionRepo, r, proven)
	rs := scheduleReport(t, in)
	requireRow(t, rowOf(t, rs, compare.GroupScheduling, class), compare.VerdictPass, new(int64(1)), new(int64(1)))
	requireRow(t, rowOf(t, rs, compare.GroupScheduling, trigger), compare.VerdictPass, nil, nil)
	requireMode(t, rs, compare.VerdictPass)
	requireCounts(t, revisionsOf(t, rs, legionRepo), sim.ModeRecordedSchedule, 1, 0, 0, 0)
	// Simulated historical mode keeps it as a recorded run of its source's copy and counts it.
	sh := historicalReport(t, in, copyEvents()...)
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, class+" (a copy's event)"), compare.VerdictPass, new(int64(1)), new(int64(1)))
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, revision), compare.VerdictPass, nil, nil)
	requireMode(t, sh, compare.VerdictPass)
	requireCounts(t, revisionsOf(t, sh, legionRepo), sim.ModeSimulatedHistorical, 1, 0, 0, 0)

	// Read at the pull request head 0fd24ce0 instead, the fixture's 404 leaves the trigger check
	// incomplete in both modes: never a pass, and never a fault.
	atHead := proven
	atHead.WorkflowRevision = &selection.Revision{Commit: run.HeadSHA, Source: selection.SourceHeadSHA}
	in = withRepository(fixtureInput(), legionRepo, lanesRepository(t), atHead)
	for mode, row := range map[string]struct {
		report compare.Report
		class  string
	}{"recorded-schedule": {scheduleReport(t, in), trigger}, "simulated historical": {historicalReport(t, in, copyEvents()...), revision}} {
		requireRow(t, rowOf(t, row.report, compare.GroupScheduling, row.class), compare.VerdictIncomplete, nil, nil, "workflow_file_unreadable", "404")
		requireNoRow(t, row.report, compare.GroupScheduling, compare.VerdictFail)
		if row.report.Verdict != compare.VerdictIncomplete {
			t.Errorf("%s mode is %s", mode, row.report.Verdict)
		}
	}
}

func TestASelectionDeterminedRunCountsInBothHistoricalModes(t *testing.T) {
	t.Parallel()
	const e2e = ".github/workflows/e2e.yaml"
	r := capturedRepository(t, 45724786186, 45766172009)
	first, second := r.Runs[0], r.Runs[1]
	// Each real run's proof over its captured bound, as cr-select measured it: content_proven.
	firstProof, secondProof := provenOver(t, first, readBound(t, "bound-45724786186.json")), provenOver(t, second, readBound(t, "bound-45766172009.json"))
	for _, p := range []selection.Provenance{firstProof, secondProof} {
		if p.Status != selection.ContentProven || p.Proof.Controlled {
			t.Fatalf("run %d's proof is %s %s: %s", p.Run, p.Status, p.Reason, p.Detail)
		}
	}
	// follow is a simulated-historical stream's runs of the two pull request events, each its own
	// event source's, at its recorded time.
	follow := []sim.CapacityEvent{runOf(legionRepo, "", "source:45724786186#1|"+e2e, "", e2e, "pull_request", first.ID, first.Created),
		runOf(legionRepo, "", "source:45766172009#1|"+e2e, "", e2e, "pull_request", second.ID, second.Created)}
	class := "runs of cybermonklabs/legion .github/workflows/e2e.yaml on pull_request"
	measured := withRepository(fixtureInput(), legionRepo, r, firstProof, secondProof)
	rs := scheduleReport(t, measured)
	requireRow(t, rowOf(t, rs, compare.GroupScheduling, class), compare.VerdictPass, new(int64(2)), new(int64(2)))
	for _, run := range []raw.Run{first, second} {
		row := rowOf(t, rs, compare.GroupScheduling, fmt.Sprintf("run %d of cybermonklabs/legion (%s on pull_request) against its proven workflow revision", run.ID, e2e))
		requireRow(t, row, compare.VerdictPass, nil, nil)
	}
	requireMode(t, rs, compare.VerdictPass)
	requireCounts(t, revisionsOf(t, rs, legionRepo), sim.ModeRecordedSchedule, 0, 2, 0, 0)
	sh := historicalReport(t, measured, follow...)
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, class+" (queue-independent)"), compare.VerdictPass, new(int64(2)), new(int64(2)))
	requireMode(t, sh, compare.VerdictPass)
	requireCounts(t, revisionsOf(t, sh, legionRepo), sim.ModeSimulatedHistorical, 0, 2, 0, 0)

	// The controlled positive: two explicitly distinct input sets with equal selections make run
	// 45766172009's proof selection_determined, counted so in both modes and named as controlled.
	positive := provenOver(t, second, controlledPositive(t))
	if positive.Status != selection.SelectionDetermined || !positive.Proof.Controlled || !positive.Proof.SameSelection || len(positive.Proof.InputSets) != 2 {
		t.Fatalf("the controlled positive's proof is %s %s (controlled %t, %d input sets): %s", positive.Status, positive.Reason, positive.Proof.Controlled,
			len(positive.Proof.InputSets), positive.Detail)
	}
	controlled := withRepository(fixtureInput(), legionRepo, capturedRepository(t, 45724786186, 45766172009), firstProof, positive)
	for mode, report := range map[sim.CapacityMode]compare.Report{sim.ModeRecordedSchedule: scheduleReport(t, controlled),
		sim.ModeSimulatedHistorical: historicalReport(t, controlled, follow...)} {
		requireMode(t, report, compare.VerdictPass)
		c := revisionsOf(t, report, legionRepo)
		requireCounts(t, c, mode, 0, 1, 1, 0)
		if len(c.Controlled) != 1 || c.Controlled[0] != "run 45766172009 attempt 1 (selection_determined): a controlled input, not an observed run" {
			t.Errorf("%s: the controlled runs are %q", mode, c.Controlled)
		}
	}
	// The controlled differing-selection case stays incomplete and names the ambiguity.
	negative := provenOver(t, second, readBound(t, "bound-controlled.json"))
	differing := withRepository(fixtureInput(), legionRepo, capturedRepository(t, 45724786186, 45766172009), firstProof, negative)
	for mode, report := range map[sim.CapacityMode]compare.Report{sim.ModeRecordedSchedule: scheduleReport(t, differing),
		sim.ModeSimulatedHistorical: historicalReport(t, differing, follow...)} {
		requireMode(t, report, compare.VerdictIncomplete)
		c := revisionsOf(t, report, legionRepo)
		requireCounts(t, c, mode, 0, 1, 0, 1)
		if !strings.Contains(c.UnprovenRuns[0], "run 45766172009 attempt 1: workflow_revision_ambiguous; the candidates give different selections") {
			t.Errorf("%s: the unproven runs are %q", mode, c.UnprovenRuns)
		}
	}
}

func TestUnmatchedJobsStayExplicit(t *testing.T) {
	t.Parallel()
	// Pull request 6's one recorded merge group: run 7005, created 13:00:00 on 2026-11-24, ran job
	// 75001 `build (ubuntu-24.04)`.
	in := fixtureInput()
	r := in.Repositories[repo]
	r.Runs = append(r.Runs, mergeGroupRun(7005, 6, strings.Repeat("6", 40), strings.Repeat("7", 40), "2026-11-24T13:00:00Z"))
	success, runner := "success", "runner-1"
	c, s, e := utc("2026-11-24T13:00:15Z"), utc("2026-11-24T13:00:30Z"), utc("2026-11-24T13:10:00Z")
	r.Jobs[7005] = []raw.Job{{ID: 75001, Name: "build (ubuntu-24.04)", RunID: 7005, Attempt: 1, Created: &c, Started: &s, Completed: &e, Status: "completed",
		Conclusion: &success, RunnerName: &runner, Labels: []string{"ubuntu-24.04"}, Steps: []raw.Step{{Number: 1, Name: "Run build", Status: "completed", Conclusion: &success, Started: &s, Completed: &e}}}}
	// copy-1 of pull request 5, whose source had one recorded group, builds two; copy-2 of pull
	// request 6 arrives, and the simulation builds none of its groups.
	stream := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd,
		Arrivals: []compare.StreamArrival{{Copy: "copy-1", Repository: repo, PullRequest: 5}, {Copy: "copy-2", Repository: repo, PullRequest: 6}}}
	for n, at := range []string{"2026-11-24T09:29:30Z", "2026-11-24T11:00:00Z"} {
		group := fmt.Sprintf("copy-1/s%d/g%d", n+1, n+1)
		id := group + "|" + ciWorkflow
		stream.Groups = append(stream.Groups, compare.StreamGroup{Group: group, Repository: repo, Copy: "copy-1", At: utc(at), ChecksVersion: "ruleset-1@1", ChecksDigest: "digest"})
		stream.Runs = append(stream.Runs, compare.StreamRun{Repository: repo, Run: id, Attempt: id + "|1", Number: 1, Copy: "copy-1", Group: group, Workflow: ciWorkflow,
			Event: "merge_group", At: utc(at), SourceRun: 7002})
		job := instanceOf(id+"|1", "build (ubuntu-24.04)", at, at, utc(at).Add(10*time.Minute).Format(time.RFC3339))
		job.Copy, job.Source = "copy-1", &sim.JobSource{RunID: 7002, RunAttempt: 1, JobID: 72001}
		stream.Jobs = append(stream.Jobs, job)
	}
	report := compare.JobReportOf(compare.Inputs{Capacity: in}, stream)
	// The instance of the group beyond its source's recorded groups is unmatched, by its identity.
	i := slices.IndexFunc(report.Unmatched, func(u compare.UnmatchedJob) bool {
		return u.Instance != nil && u.Instance.Instance == stream.Jobs[1].Instance
	})
	if i < 0 {
		t.Fatalf("the second group's instance is not unmatched: %+v", report.Unmatched)
	}
	if u := report.Unmatched[i]; !reflect.DeepEqual(*u.Instance, compare.InstanceIdentity{Repository: repo, Instance: stream.Jobs[1].Instance, Copy: "copy-1",
		Event: "the copy's group 2 (copy-1/s2/g2)", Workflow: ciWorkflow, Name: "build (ubuntu-24.04)", Attempt: 1}) ||
		!strings.Contains(u.Reason, "its source acme/widgets#5 had 1 recorded merge groups: no recorded event is its counterpart") {
		t.Errorf("the unmatched instance is %+v: %s", *u.Instance, u.Reason)
	}
	// The raw job of the recorded group the simulation never built is unmatched, by its identity.
	i = slices.IndexFunc(report.Unmatched, func(u compare.UnmatchedJob) bool { return u.Raw != nil && u.Raw.Job == 75001 })
	if i < 0 || *report.Unmatched[i].Raw != (compare.RecordedJob{Repository: repo, Run: 7005, Attempt: 1, Job: 75001, Name: "build (ubuntu-24.04)"}) ||
		!strings.Contains(report.Unmatched[i].Reason, "no simulated instance stands for it") {
		t.Fatalf("job 75001 is not unmatched: %+v", report.Unmatched)
	}
	// Neither enters a difference: the one pair is the first group's instance and job 72001.
	if len(report.Pairs) != 1 || report.Pairs[0].Raw.Job != 72001 || report.Pairs[0].Instance.Instance != stream.Jobs[0].Instance {
		t.Fatalf("the pairs are %+v", report.Pairs)
	}
}

func TestCombinedOccupancyOverCommonIntervals(t *testing.T) {
	t.Parallel()
	const ohMyPi = "cybermonklabs/oh-my-pi"
	at := func(clock string) time.Time { return utc("2026-11-24T" + clock + ":00Z") }
	success, cancelled, runner := "success", "cancelled", "runner-1"
	job := func(id int64, started, completed string, ran bool) raw.Job {
		s, e := at(started), at(completed)
		j := raw.Job{ID: id, Name: "build", RunID: id / 10, Attempt: 1, Created: &s, Started: &s, Completed: &e, Status: "completed", Conclusion: &cancelled,
			Labels: []string{"ubuntu-24.04"}}
		if ran {
			j.Conclusion, j.RunnerName = &success, &runner
			j.Steps = []raw.Step{{Number: 1, Name: "Run build", Status: "completed", Conclusion: &success, Started: &s, Completed: &e}}
		}
		return j
	}
	// A raw legion job over [10:00, 10:10), a legion job cancelled while queued at 10:03, which took
	// no runner, and a raw oh-my-pi job over [10:05, 10:15).
	in := compare.Inputs{Capacity: capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{
		legionRepo: {Coverage: &raw.CapacityCoverage{Repository: legionRepo}, Jobs: map[int64][]raw.Job{1: {job(11, "10:00", "10:10", true), job(12, "10:01", "10:03", false)}}},
		ohMyPi:     {Coverage: &raw.CapacityCoverage{Repository: ohMyPi, OccupancyOnly: true}, Jobs: map[int64][]raw.Job{2: {job(21, "10:05", "10:15", true)}}},
	}}}
	// The simulated legion job over [10:02, 10:12), and the same oh-my-pi job.
	s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd, Jobs: []compare.StreamJob{
		{Repository: legionRepo, Instance: "copy-1/s1/g1|ci|1|build", Attempt: "copy-1/s1/g1|ci|1", Started: new(at("10:02")), Ended: new(at("10:12"))},
		{Repository: ohMyPi, Instance: "occupancy|cybermonklabs/oh-my-pi|21", Recorded: true, Source: &sim.JobSource{RunID: 2, RunAttempt: 1, JobID: 21},
			Started: new(at("10:05")), Ended: new(at("10:15"))},
	}}
	intervals, total := compare.Occupancy(in, s)
	want := []struct {
		from, to             string
		raw, simulated, diff int
		sign                 string
	}{
		{"10:00", "10:02", 1, 0, -1, "-"}, {"10:02", "10:05", 1, 1, 0, "0"}, {"10:05", "10:10", 2, 2, 0, "0"}, {"10:10", "10:12", 1, 2, 1, "+"}, {"10:12", "10:15", 1, 1, 0, "0"},
	}
	if len(intervals) != len(want) {
		t.Fatalf("the occupancy is %+v", intervals)
	}
	for i, w := range want {
		got := intervals[i]
		if !got.From.Equal(at(w.from)) || !got.To.Equal(at(w.to)) || got.Raw != w.raw || got.Simulated != w.simulated || got.Difference != w.diff || got.Sign != w.sign ||
			got.Unit != compare.UnitSlots {
			t.Errorf("interval %d is %+v; want [%s, %s) %d and %d (%s%d slots)", i, got, w.from, w.to, w.raw, w.simulated, w.sign, w.diff)
		}
	}
	if total != (compare.SlotSeconds{Difference: 0, Sign: "0", Unit: compare.UnitSlotSeconds}) {
		t.Errorf("the span's difference is %+v, want 0 slot-seconds", total)
	}
}

func TestControlledCandidateDisagreementMakesModeIncomplete(t *testing.T) {
	t.Parallel()
	const e2e = ".github/workflows/e2e.yaml"
	r := capturedRepository(t, 45766172009)
	run := r.Runs[0]
	// The controlled fixture from cr-select, labelled controlled: its two candidates give two
	// selections, and no representative is chosen.
	f := readBound(t, "bound-controlled.json")
	p := provenOver(t, run, f)
	if !f.Controlled || p.Status != selection.Incomplete || p.Reason != selection.ReasonAmbiguous || !p.Proof.Controlled || p.Proof.SameSelection || len(p.Proof.InputSets) != 2 {
		t.Fatalf("the controlled fixture's proof is %s %s (controlled %t): %s", p.Status, p.Reason, p.Proof.Controlled, p.Detail)
	}
	in := withRepository(fixtureInput(), legionRepo, r, p)
	phrases := []string{"workflow_revision_ambiguous", "the candidates give different selections", "tips " + f.Candidates[0].Tip, "tips " + f.Candidates[1].Tip,
		"its proof is a controlled input, not an observed run"}
	rs := scheduleReport(t, in)
	requireRow(t, rowOf(t, rs, compare.GroupScheduling, fmt.Sprintf("run %d of cybermonklabs/legion (%s on pull_request) against its proven workflow revision", run.ID, e2e)),
		compare.VerdictIncomplete, nil, nil, phrases...)
	sh := historicalReport(t, in, runOf(legionRepo, "", "source:45766172009#1|"+e2e, "", e2e, "pull_request", run.ID, run.Created))
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, fmt.Sprintf("recorded run %d of cybermonklabs/legion (%s on pull_request) at its proven workflow revision", run.ID, e2e)),
		compare.VerdictIncomplete, nil, nil, phrases...)
	for mode, report := range map[sim.CapacityMode]compare.Report{sim.ModeRecordedSchedule: rs, sim.ModeSimulatedHistorical: sh} {
		requireNoRow(t, report, compare.GroupScheduling, compare.VerdictFail)
		requireMode(t, report, compare.VerdictIncomplete)
		c := revisionsOf(t, report, legionRepo)
		requireCounts(t, c, mode, 0, 0, 0, 1)
		if len(c.Controlled) != 1 {
			t.Errorf("%s: the controlled runs are %q", mode, c.Controlled)
		}
	}
}

func TestRecordedRevisionStatusCountsArePerModeAndPerRun(t *testing.T) {
	t.Parallel()
	const gadgets, workflow = "acme/gadgets", ".github/workflows/gadgets.yaml"
	revision := strings.Repeat("1", 40)
	content := "on: [push, pull_request]\njobs:\n  check:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo check\n"
	run := func(id int64, event, created string, pulls ...int) raw.Run {
		return raw.Run{ID: id, Name: "Gadgets", Event: event, Path: workflow, HeadBranch: "feature-x", HeadSHA: revision, Status: "completed", Conclusion: "success",
			Attempt: 1, Created: utc(created), Started: utc(created), Updated: utc(created), PullRequests: pulls}
	}
	// A fixture inventory of acme/gadgets: push run 6101 at an exact revision, and three pull_request
	// runs of pull request 7, content_proven 6102, selection_determined 6103 and ambiguous 6104.
	runs := []raw.Run{run(6101, "push", "2026-11-25T08:00:00Z"), run(6102, "pull_request", "2026-11-25T09:00:00Z", 7),
		run(6103, "pull_request", "2026-11-25T10:00:00Z", 7), run(6104, "pull_request", "2026-11-25T11:00:00Z", 7)}
	bounded := func(run raw.Run, status, reason, detail string) selection.Provenance {
		return selection.Provenance{Repository: gadgets, Run: run.ID, Attempt: 1, Event: run.Event, Workflow: workflow, Status: status, Reason: reason, Detail: detail,
			PullRequest: 7, Proof: &selection.Proof{Status: status, Reason: reason, Detail: detail}}
	}
	in := withRepository(fixtureInput(), gadgets, &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: gadgets}, DefaultBranch: "main", Runs: runs,
		Jobs: map[int64][]raw.Job{}, Sources: []raw.SourceFile{{Repository: gadgets, Revision: revision, Path: workflow, Content: &content}}},
		exactAt(gadgets, runs[0], revision), bounded(runs[1], selection.ContentProven, "", ""), bounded(runs[2], selection.SelectionDetermined, "", ""),
		bounded(runs[3], selection.Incomplete, selection.ReasonAmbiguous, "the candidates give different selections: tips "+strings.Repeat("2", 40)+" (no run); tips "+
			strings.Repeat("3", 40)+" (jobs check)"))
	// Recorded-schedule mode evaluates each run of the span once: 1/1/1/1 in its mode and scope, each
	// repository apart, the ambiguous run named with its reason, and the mode incomplete.
	rs := scheduleReport(t, in)
	c := revisionsOf(t, rs, gadgets)
	requireCounts(t, c, sim.ModeRecordedSchedule, 1, 1, 1, 1)
	if c.Scope != "each recorded run of acme/gadgets that the span [2026-11-23T00:00:00Z, 2026-11-30T00:00:00Z) plays" || len(c.UnprovenRuns) != 1 ||
		!strings.HasPrefix(c.UnprovenRuns[0], "run 6104 attempt 1: workflow_revision_ambiguous; the candidates give different selections") {
		t.Errorf("the recorded-schedule counts are %+v", c)
	}
	requireCounts(t, revisionsOf(t, rs, repo), sim.ModeRecordedSchedule, 2, 0, 0, 0)
	requireMode(t, rs, compare.VerdictIncomplete)
	// Simulated historical mode: copy-1 and copy-2 of pull request 7 arrive; copy-1 plays each of
	// its source's three events and copy-2 the first again; the push plays once. Run 6102, used by
	// both copies, counts once, and both generated runs of it remain: four runs of the class.
	pr := func(copyID string, source raw.Run) sim.CapacityEvent {
		return runOf(gadgets, copyID, fmt.Sprintf("pr_event:%s/%d|%s", copyID, source.ID, workflow), "", workflow, "pull_request", source.ID, source.Created)
	}
	events := []sim.CapacityEvent{arrivalOf(gadgets, 7, "copy-1", utc("2026-11-25T08:30:00Z")), arrivalOf(gadgets, 7, "copy-2", utc("2026-11-25T08:30:00Z")),
		runOf(gadgets, "", "source:6101#1|"+workflow, "", workflow, "push", 6101, runs[0].Created), pr("copy-1", runs[1]), pr("copy-1", runs[2]), pr("copy-1", runs[3]),
		pr("copy-2", runs[1])}
	sh := historicalReport(t, in, events...)
	c = revisionsOf(t, sh, gadgets)
	requireCounts(t, c, sim.ModeSimulatedHistorical, 1, 1, 1, 1)
	if !strings.HasPrefix(c.Scope, "each recorded run of acme/gadgets that a run of the stream created in [2026-11-23T00:00:00Z, 2026-11-30T00:00:00Z) follows") {
		t.Errorf("the simulated-historical scope is %q", c.Scope)
	}
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, "runs of acme/gadgets .github/workflows/gadgets.yaml on pull_request (a copy's event)"), compare.VerdictReported,
		new(int64(3)), new(int64(4)))
	requireRow(t, rowOf(t, sh, compare.GroupScheduling, "runs of acme/gadgets .github/workflows/gadgets.yaml on push (queue-independent)"), compare.VerdictPass,
		new(int64(1)), new(int64(1)))
	requireMode(t, sh, compare.VerdictIncomplete)
}

func TestTheModeVerdictIsIncompleteWhenAGroupCannotCompare(t *testing.T) {
	t.Parallel()
	in := fixtureInput()
	inputs := inputsOf(t, in, fixtureExport(t), fixtureExport(t), background(t), fixtureLimits(t))
	requireMode(t, compared(t, inputs, historicalStream(t, in)), compare.VerdictPass)
	// A capacity-purpose run given no request inputs: its api_projection is full all the same, and
	// its API group is incomplete, naming each input it lacks, never pass and never not_requested.
	missing := inputs
	missing.MissingInputs = []string{"--traces", "--trace-bindings", "--recorded-observations"}
	r := compared(t, missing, historicalStream(t, in))
	requireRow(t, rowOf(t, r, compare.GroupAPI, "api use of the capacity run"), compare.VerdictIncomplete, nil, nil, "--traces, --trace-bindings, --recorded-observations",
		"never relabelled not_requested")
	requireMode(t, r, compare.VerdictIncomplete)
	if report := compare.StreamReportOf(compare.Emitted{RunIdentity: "a", Seed: 1, Scenario: "fitted"}, missing, historicalStream(t, in), r); report.APIProjection !=
		compare.APIProjectionFull {
		t.Errorf("the capacity run's api_projection is %s", report.APIProjection)
	}
	// A performance-purpose run given none is not_requested: its report has no API group, budget or
	// modeled caller, so it makes no API count, peak, zero or pass claim.
	performance := inputs
	performance.APINotRequested = true
	stream := historicalStream(t, in)
	r = compared(t, performance, stream)
	report := compare.StreamReportOf(compare.Emitted{RunIdentity: "b", Seed: 1, Scenario: "fitted"}, performance, stream, r)
	if _, held := r.Group(compare.GroupAPI); held || report.APIProjection != compare.APIProjectionNotRequested || len(report.Budgets) != 0 || len(report.ModeledCallers) != 0 {
		t.Errorf("the performance run's report is %s with %d budgets and the API group %t", report.APIProjection, len(report.Budgets), held)
	}
	group := func(version, digest string, checks ...sim.RequiredCheckState) sim.CapacityEvent {
		return sim.CapacityEvent{Kind: sim.EventGroupCreated, At: utc("2026-11-25T10:00:00Z"), Repo: repo, Copy: "copy-9",
			Group: &sim.GroupRecord{Group: "copy-9/s1/g1", Stay: "copy-9/s1", Members: []string{"copy-9"}, ChecksVersion: version, ChecksDigest: digest, Checks: checks}}
	}
	runOut := sim.Contribution{Competitor: "cybermonklabs/oh-my-pi in pool-1", Kind: sim.CompetitorOccupancy, Status: sim.ContributionUnknown, From: utc("2026-11-29T17:00:00Z"), To: spanEnd}
	for _, row := range []struct {
		name    string
		event   sim.CapacityEvent
		class   string
		phrases []string
	}{
		{"an uncovered run-out", sim.CapacityEvent{Kind: sim.EventBoundarySnapshot, At: spanEnd, Boundary: &sim.BoundaryRecord{Contributions: []sim.Contribution{runOut}}},
			"competing occupancy cybermonklabs/oh-my-pi in pool-1 over [2026-11-29T17:00:00Z, 2026-11-30T00:00:00Z)",
			[]string{"competing coverage is missing inside the span", "leaves [2026-11-29T17:00:00Z, 2026-11-30T00:00:00Z) uncovered"}},
		{"an ambiguous required-check mapping", group("ruleset-1@1", "sha256:"+strings.Repeat("5", 64), sim.RequiredCheckState{Context: "build", AppID: 15368,
			Jobs: []string{"copy-9/s1/g1|ci|1|build", "copy-9/s1/g1|ci|1|build#2"}, Ambiguous: true, State: sim.CheckMissing, Report: -1}),
			`required context "build" of group copy-9/s1/g1 of acme/widgets`, []string{"an ambiguous required-check mapping", "copy-9/s1/g1|ci|1|build and copy-9/s1/g1|ci|1|build#2"}},
		{"a course not collected", group("", ""), "required checks of group copy-9/s1/g1 of acme/widgets", []string{capacity.RequiredChecksNotCollected}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := historicalStream(t, in, row.event)
			r := compared(t, inputs, s)
			requireRow(t, rowOf(t, r, compare.GroupScheduling, row.class), compare.VerdictIncomplete, nil, nil, row.phrases...)
			requireMode(t, r, compare.VerdictIncomplete)
			// A failing row beside it: the stream plays no run of run 7001's pull request event, a
			// queue-independent class's.
			s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(run compare.StreamRun) bool { return run.SourceRun == 7001 })
			r = compared(t, inputs, s)
			requireRow(t, rowOf(t, r, compare.GroupScheduling, "runs of acme/widgets .github/workflows/ci.yaml on pull_request (queue-independent)"), compare.VerdictFail,
				new(int64(1)), new(int64(0)))
			requireMode(t, r, compare.VerdictFail)
		})
	}
}

// nightly.yaml, a schedule of 03:00 each day at nightlyRevision, and withoutSchedule, a scratch copy
// of it with schedule removed from its triggers.
const (
	nightlyWorkflow = ".github/workflows/nightly.yaml"
	nightly         = "on:\n  schedule:\n    - cron: \"0 3 * * *\"\n  workflow_dispatch:\njobs:\n  sweep:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo sweep\n"
	withoutSchedule = "on:\n  workflow_dispatch:\njobs:\n  sweep:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo sweep\n"
)

var nightlyRevision = strings.Repeat("8", 40)

// nightlyInput is the fixture input with nightly.yaml's content at nightlyRevision, and its two
// scheduled runs of the week, 8001 at 03:00:07 on 2026-11-24 and 8002 at 03:00:05 on 2026-11-25,
// each proven exact at its head.
func nightlyInput(content string) capacity.Inputs {
	in := fixtureInput()
	r := in.Repositories[repo]
	r.Sources = append(r.Sources, raw.SourceFile{Repository: repo, Revision: nightlyRevision, Path: nightlyWorkflow, Content: &content})
	for i, created := range []string{"2026-11-24T03:00:07Z", "2026-11-25T03:00:05Z"} {
		run := raw.Run{ID: int64(8001 + i), Name: "Nightly", Event: "schedule", Path: nightlyWorkflow, HeadBranch: "main", HeadSHA: nightlyRevision, Status: "completed",
			Conclusion: "success", Attempt: 1, Created: utc(created), Started: utc(created), Updated: utc(created)}
		r.Runs = append(r.Runs, run)
		in.Selection[repo].Provenance = append(in.Selection[repo].Provenance, exactAt(repo, run, nightlyRevision))
	}
	return in
}

// scheduled is a simulated-historical stream's runs of the scheduled runs named, each its event
// source's, at its recorded time.
func scheduled(in capacity.Inputs, runs ...int64) []sim.CapacityEvent {
	var events []sim.CapacityEvent
	for _, run := range in.Repositories[repo].Runs {
		if slices.Contains(runs, run.ID) {
			events = append(events, runOf(repo, "", fmt.Sprintf("source:%d#1|%s", run.ID, nightlyWorkflow), "", nightlyWorkflow, "schedule", run.ID, run.Created))
		}
	}
	return events
}

func TestAQueueIndependentClassMustKeepItsCount(t *testing.T) {
	t.Parallel()
	in := nightlyInput(nightly)
	class := "runs of acme/widgets .github/workflows/nightly.yaml on schedule (queue-independent)"
	r := historicalReport(t, in, scheduled(in, 8001, 8002)...)
	requireRow(t, rowOf(t, r, compare.GroupScheduling, class), compare.VerdictPass, new(int64(2)), new(int64(2)))
	requireMode(t, r, compare.VerdictPass)
	// One schedule run fewer fails.
	r = historicalReport(t, in, scheduled(in, 8001)...)
	requireRow(t, rowOf(t, r, compare.GroupScheduling, class), compare.VerdictFail, new(int64(2)), new(int64(1)), "a queue-independent class keeps its recorded count")
	requireMode(t, r, compare.VerdictFail)
}

func TestARemovedHistoricalTriggerFailsBothHistoricalModes(t *testing.T) {
	t.Parallel()
	bg, limits := background(t), fixtureLimits(t)
	historical, scratch := nightlyInput(nightly), nightlyInput(withoutSchedule)
	// Recorded-schedule mode against the scratch copy of the historical workflows: the product
	// refuses the play, naming each of the schedule's runs, and the comparison of the record's play
	// names each and fails.
	if _, err := capacity.RecordedSchedule(scratch, selectionOf(t, scratch), spanFrom, spanEnd); err == nil || !strings.Contains(err.Error(), "run 8001") ||
		!strings.Contains(err.Error(), "run 8002") {
		t.Fatalf("the recorded play of the scratch workflows is refused with %v", err)
	}
	r := compared(t, inputsOf(t, scratch, fixtureExport(t), fixtureExport(t), bg, limits), recordedStream(t, historical, fixtureExport(t), bg, limits))
	for _, id := range []int64{8001, 8002} {
		requireRow(t, rowOf(t, r, compare.GroupScheduling, fmt.Sprintf("run %d of acme/widgets (%s on schedule) against its proven workflow revision", id, nightlyWorkflow)),
			compare.VerdictFail, nil, nil, "would not start it", "has no schedule trigger")
	}
	requireMode(t, r, compare.VerdictFail)

	// Simulated historical mode: play is the stream of the product's binding of in (jobs.Binding)
	// over its schedule's event source and copy-1 of pull request 5: each run a trigger of the
	// source starts, at its moment, and each run copy-1's first group, created at 09:29:30 on
	// 2026-11-24 as its counterpart was, starts.
	sources := capacity.EventSources{Sources: []capacity.EventSource{{SourceID: "acme/widgets nightly.yaml schedule", EventName: "schedule",
		SourceKind: new(capacity.SourceSchedule), ScalingRule: capacity.ScaleOnceAtRecordedTime, RuleParameters: capacity.RuleParameters{Repository: repo},
		SourceEventIDs: []string{"8001", "8002"}, RecordedCount: 2}}}
	play := func(in capacity.Inputs) (compare.Stream, jobs.Bound, []jobs.Run) {
		doc := selectionOf(t, in)
		b, err := jobs.Binding{Mode: sim.ModeSimulatedHistorical, Inputs: in, Sources: sources, Document: doc, From: spanFrom, End: spanEnd,
			Arrivals: []sim.CapacityArrival{{ID: "copy-1", Repo: repo, PullRequest: 5, Head: strings.Repeat("a", 40), ReadyAt: utc("2026-11-23T09:59:25Z")}}}.Bind()
		if err != nil {
			t.Fatal(err)
		}
		s := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd, Arrivals: []compare.StreamArrival{{Copy: "copy-1", Repository: repo, PullRequest: 5}}}
		for _, trigger := range b.Triggered {
			for _, plan := range trigger.Runs {
				id := trigger.ID + "|" + plan.Workflow
				s.Runs = append(s.Runs, compare.StreamRun{Repository: trigger.Repo, Run: id, Attempt: id + "|1", Number: 1, Copy: trigger.Copy, Workflow: plan.Workflow,
					Event: plan.Event, At: trigger.At, SourceRun: plan.SourceRun})
			}
		}
		g := sim.JobGroup{ID: "copy-1/s1/g1", Repo: repo, Copy: "copy-1", Created: utc("2026-11-24T09:29:30Z")}
		s.Groups = append(s.Groups, compare.StreamGroup{Group: g.ID, Repository: repo, Copy: g.Copy, At: g.Created, ChecksVersion: "ruleset-1@1", ChecksDigest: "digest"})
		plans, err := b.Runs(g)
		if err != nil {
			t.Fatal(err)
		}
		for _, plan := range plans {
			id := g.ID + "|" + plan.Workflow
			s.Runs = append(s.Runs, compare.StreamRun{Repository: repo, Run: id, Attempt: id + "|1", Number: 1, Copy: g.Copy, Group: g.ID, Workflow: plan.Workflow,
				Event: plan.Event, At: g.Created, SourceRun: plan.SourceRun})
		}
		return s, b, plans
	}
	scheduling := func(in capacity.Inputs, s compare.Stream) compare.Group {
		return compare.HistoricalScheduling(compare.Inputs{Capacity: in, Selection: selectionOf(t, in)}, s)
	}
	// With schedule removed from nightly.yaml the binding starts no run of the schedule's two
	// events, naming why, and the class's count falls below the record and fails.
	schedule := "runs of acme/widgets .github/workflows/nightly.yaml on schedule (queue-independent)"
	played, _, _ := play(historical)
	requireRow(t, groupRow(t, scheduling(historical, played), schedule), compare.VerdictPass, new(int64(2)), new(int64(2)))
	s, b, _ := play(scratch)
	if len(b.Triggered) != 2 || len(b.Triggered[0].Runs)+len(b.Triggered[1].Runs) != 0 ||
		!slices.ContainsFunc(b.Gaps, func(gap string) bool { return strings.Contains(gap, "would not start it") }) {
		t.Fatalf("the scratch workflows' binding triggers %+v with the gaps %q", b.Triggered, b.Gaps)
	}
	g := scheduling(scratch, s)
	requireRow(t, groupRow(t, g, schedule), compare.VerdictFail, new(int64(2)), new(int64(0)), "a queue-independent class keeps its recorded count")
	if g.Verdict != compare.VerdictFail {
		t.Fatalf("the group is %s", g.Verdict)
	}
	// A stream that starts both runs all the same is held to the scratch workflows too: neither
	// counts, and each start fails, named.
	g = scheduling(scratch, played)
	requireRow(t, groupRow(t, g, schedule), compare.VerdictFail, new(int64(2)), new(int64(0)))
	for _, id := range []int64{8001, 8002} {
		requireRow(t, groupRow(t, g, fmt.Sprintf("recorded run %d of acme/widgets (%s on schedule) at its proven workflow revision", id, nightlyWorkflow)),
			compare.VerdictFail, nil, nil, fmt.Sprintf("the stream starts source:%d#1|%s following it", id, nightlyWorkflow), "has no schedule trigger")
	}
	// With merge_group removed from ci.yaml at d…, the proven revision of run 7002, the counterpart
	// of copy-1's first group, the group starts no ci.yaml run, and the busiest hour of ci.yaml's
	// merge_group run starts falls below the record's 1 and fails.
	merge := "runs of acme/widgets .github/workflows/ci.yaml on merge_group (queue-created) busiest 60 minutes of run starts"
	s, _, plans := play(fixtureInput())
	if len(plans) != 1 || plans[0].SourceRun != 7002 {
		t.Fatalf("copy-1's first group starts %+v", plans)
	}
	requireRow(t, groupRow(t, scheduling(fixtureInput(), s), merge), compare.VerdictPass, new(int64(1)), new(int64(1)))
	queued := fixtureInput()
	for i, file := range queued.Repositories[repo].Sources {
		if file.Revision == revisionB {
			removed := strings.Replace(*file.Content, "on: [pull_request, merge_group]", "on: [pull_request]", 1)
			queued.Repositories[repo].Sources[i].Content = &removed
		}
	}
	s, _, plans = play(queued)
	g = scheduling(queued, s)
	if len(plans) != 0 {
		t.Fatalf("without merge_group copy-1's first group starts %+v", plans)
	}
	requireRow(t, groupRow(t, g, merge), compare.VerdictFail, new(int64(1)), new(int64(0)), "below the record's 1")
	if g.Verdict != compare.VerdictFail {
		t.Fatalf("the group is %s", g.Verdict)
	}
}

// The candidate-mode fixtures. candidateHead is the final workload commit of the candidate-mode
// tests, whose files each test gives the capacity input.
var candidateHead = strings.Repeat("f", 40)

// sourceFile is acme/widgets' file at path at revision, its content and its blob.
func sourceFile(revision, path, content string) raw.SourceFile {
	return raw.SourceFile{Repository: repo, Revision: revision, Path: path, BlobSHA: raw.BlobSHA([]byte(content)), Content: &content}
}

// headSelection is the final head's selection document of in (task cr-select, `capacity select
// --workload <candidateHead>`).
func headSelection(t *testing.T, in capacity.Inputs) selection.Document {
	t.Helper()
	doc, err := selection.SelectRecorded(in.Repositories, in.Selection, selection.SelectionInput{}, candidateHead)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// streamRun is a run of acme/widgets' stream, identity id of copyID and group ("" for none), of
// workflow on event, following the recorded run source (0 for none), created at at.
func streamRun(id, copyID, group, workflow, event string, source int64, at string) compare.StreamRun {
	return compare.StreamRun{Repository: repo, Run: id, Attempt: id + "|1", Number: 1, Copy: copyID, Group: group, Workflow: workflow, Event: event, At: utc(at),
		SourceRun: source}
}

// streamJob is the job instance of run named name.
func streamJob(run compare.StreamRun, name string) compare.StreamJob {
	return compare.StreamJob{Repository: repo, Instance: run.Attempt + "|" + name, Copy: run.Copy, Attempt: run.Attempt, Workflow: run.Workflow, Key: name, Name: name}
}

// sweepInput is nightlyInput(nightly) with each source file's blob, the job `sweep` recorded in
// each of the scheduled runs 8001 and 8002 (and in 8001 each job of extra beside it), and at
// candidateHead nightly.yaml as head gives it.
func sweepInput(head string, extra ...string) capacity.Inputs {
	in := nightlyInput(nightly)
	r := in.Repositories[repo]
	for i, f := range r.Sources {
		r.Sources[i].BlobSHA = raw.BlobSHA([]byte(*f.Content))
	}
	r.Sources = append(r.Sources, sourceFile(candidateHead, nightlyWorkflow, head))
	success, runner := "success", "runner-1"
	for i, run := range []int64{8001, 8002} {
		names := []string{"sweep"}
		if i == 0 {
			names = append(names, extra...)
		}
		for k, name := range names {
			at := r.Runs[slices.IndexFunc(r.Runs, func(x raw.Run) bool { return x.ID == run })].Created
			end := at.Add(time.Minute)
			r.Jobs[run] = append(r.Jobs[run], raw.Job{ID: run*10 + int64(k), Name: name, RunID: run, Attempt: 1, Created: &at, Started: &at, Completed: &end,
				Status: "completed", Conclusion: &success, RunnerName: &runner, Labels: []string{"ubuntu-24.04"},
				Steps: []raw.Step{{Number: 1, Name: "Run " + name, Status: "completed", Conclusion: &success, Started: &at, Completed: &end}}})
		}
	}
	return in
}

// sweepStreams are the scheduled runs' streams: the baseline's, which plays both recorded
// schedule runs of nightly.yaml with their job `sweep` at their recorded times, and the candidate's,
// which plays none.
func sweepStreams() (compare.Stream, compare.Stream) {
	baseline := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd}
	for _, source := range []struct {
		run int64
		at  string
	}{{8001, "2026-11-24T03:00:07Z"}, {8002, "2026-11-25T03:00:05Z"}} {
		run := streamRun(fmt.Sprintf("source:%d#1|%s", source.run, nightlyWorkflow), "", "", nightlyWorkflow, "schedule", source.run, source.at)
		baseline.Runs, baseline.Jobs = append(baseline.Runs, run), append(baseline.Jobs, streamJob(run, "sweep"))
	}
	return baseline, compare.Stream{Mode: string(sim.ModeCandidate), From: spanFrom, End: spanEnd}
}

// candidateInputs is what candidate mode reads of in beside a stream: the historical selection
// document, the final head's, the baseline, and no request inputs.
func candidateInputs(t *testing.T, in capacity.Inputs, c compare.Candidate) compare.Inputs {
	t.Helper()
	c.Head, c.Selection = candidateHead, headSelection(t, in)
	return compare.Inputs{Capacity: in, Selection: selectionOf(t, in), APINotRequested: true, Candidate: &c}
}

// The classes of the scheduled runs' rows.
const (
	sweepRuns = "runs of acme/widgets .github/workflows/nightly.yaml on schedule (queue-independent)"
	sweepJobs = `jobs named "sweep" of ` + sweepRuns
)

func TestACandidateDifferenceNamesItsWorkflowChange(t *testing.T) {
	t.Parallel()
	// The head removes nightly.yaml's schedule trigger: the baseline plays the record's two
	// scheduled runs, 8001 and 8002, and the candidate none.
	in := sweepInput(withoutSchedule)
	baseline, candidate := sweepStreams()
	r := compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline}), candidate)
	recorded, head := raw.BlobSHA([]byte(nightly)), raw.BlobSHA([]byte(withoutSchedule))
	// Two fewer runs, and two fewer `sweep` jobs, each kind (a): the file and both selections of
	// each delivery, the record's run with its recorded jobs and the head's no run.
	for class, unit := range map[string]string{sweepRuns: compare.UnitRuns, sweepJobs: compare.UnitJobs} {
		row := rowOf(t, r, compare.GroupScheduling, class)
		requireRow(t, row, compare.VerdictReported, new(int64(2)), new(int64(0)), "kind (a), a change of the final implementation",
			fmt.Sprintf("%s is blob %s at the recorded revision %s and %s at the head %s", nightlyWorkflow, recorded, nightlyRevision, head, candidateHead),
			fmt.Sprintf("git diff %s..%s -- %s", nightlyRevision, candidateHead, nightlyWorkflow),
			"the record has run 8001 with the jobs [sweep], and the head's selection no run of it",
			"the record has run 8002 with the jobs [sweep], and the head's selection no run of it",
			"give -2 "+unit)
		if row.Kind != compare.ExplainedByImplementation || *row.Difference != -2 || row.Sign != "-" || row.Unit != unit {
			t.Errorf("row %s is of kind %q, %d (%s) %s", class, row.Kind, *row.Difference, row.Sign, row.Unit)
		}
	}
	requireMode(t, r, compare.VerdictPass)

	// The same fewer runs with no change at the head explain nothing: the head's selection of each
	// delivery is the record's, and the difference fails.
	unchanged := compared(t, candidateInputs(t, sweepInput(nightly), compare.Candidate{Baseline: baseline}), candidate)
	requireRow(t, rowOf(t, unchanged, compare.GroupScheduling, sweepRuns), compare.VerdictFail, new(int64(2)), new(int64(0)), "no kind explains it",
		"the independent comparison shows no difference of its own")
	requireMode(t, unchanged, compare.VerdictFail)
}

func TestAFaultyTriggerEvaluationFails(t *testing.T) {
	t.Parallel()
	// GitHub recorded `sweep` and `audit` in run 8001, and nightly.yaml at its recorded revision
	// selects `sweep` alone: the evaluator's selection of the event under the recorded revision is
	// not the recorded jobs. The head's removed trigger, a changed file, would label the fewer runs
	// kind (a); the faulty evaluation fails them whatever the label.
	in := sweepInput(withoutSchedule, "audit")
	if doc := selectionOf(t, in); !slices.ContainsFunc(doc.Events, func(e selection.EventSelection) bool {
		return slices.ContainsFunc(e.Runs, func(r selection.RunSelection) bool {
			return r.Run == 8001 && r.Reproduced == selection.ReproducedDiffers
		})
	}) {
		t.Fatal("the evaluator reproduces run 8001's recorded jobs")
	}
	baseline, candidate := sweepStreams()
	r := compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline}), candidate)
	for _, class := range []string{sweepRuns, sweepJobs} {
		row := rowOf(t, r, compare.GroupScheduling, class)
		requireRow(t, row, compare.VerdictFail, new(int64(2)), new(int64(0)), "a faulty trigger evaluation",
			fmt.Sprintf("under its recorded revision %s the evaluator selects [sweep] of recorded run 8001", nightlyRevision), "GitHub recorded [audit sweep]",
			"whatever its label")
		if row.Kind != "" {
			t.Errorf("row %s is of kind %q", class, row.Kind)
		}
	}
	requireMode(t, r, compare.VerdictFail)
}

// copyRuns is a stream of mode with the pull_request run of ci.yaml of each of copies, each with
// its job `build`, each following the recorded run source.
func copyRuns(mode sim.CapacityMode, source int64, copies ...string) compare.Stream {
	s := compare.Stream{Mode: string(mode), From: spanFrom, End: spanEnd}
	for _, copyID := range copies {
		run := streamRun(fmt.Sprintf("pr_event:%s/7001|%s", copyID, ciWorkflow), copyID, "", ciWorkflow, "pull_request", source, "2026-11-23T09:59:30Z")
		s.Runs, s.Jobs = append(s.Runs, run), append(s.Jobs, streamJob(run, "build"))
	}
	return s
}

func TestALoadDifferenceIsReportedApart(t *testing.T) {
	t.Parallel()
	in := fixtureInput()
	in.Repositories[repo].Sources = append(in.Repositories[repo].Sources, sourceFile(candidateHead, ciWorkflow, "on: [pull_request]\njobs:\n  build:\n"+
		"    runs-on: ubuntu-24.04\n    steps:\n      - run: echo build\n"))
	// The candidate at the target load plays copy-1 and copy-2 of pull request 5; at the recorded
	// load, copy-1 alone, as the baseline does.
	baseline := copyRuns(sim.ModeSimulatedHistorical, 7001, "copy-1")
	recordedLoad := copyRuns(sim.ModeCandidate, 0, "copy-1")
	target := copyRuns(sim.ModeCandidate, 0, "copy-1", "copy-2")
	r := compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, Target: true, RecordedLoad: &recordedLoad}), target)
	class := "runs of acme/widgets .github/workflows/ci.yaml on pull_request (a copy's event)"
	// Against the baseline, the candidate's stream at the recorded load has no difference.
	if row := rowOf(t, r, compare.GroupScheduling, class); row.Verdict != compare.VerdictPass || row.Kind != "" || *row.Recorded != 1 || *row.Replayed != 1 {
		t.Errorf("the difference from the baseline is %+v", row)
	}
	// The second copy's run and job are the selected load's, kind (b), each in a row of its own.
	for what, unit := range map[string]string{class: compare.UnitRuns, `jobs named "build" of ` + class: compare.UnitJobs} {
		row := rowOf(t, r, compare.GroupScheduling, "at the target load against the recorded load: "+what)
		requireRow(t, row, compare.VerdictReported, new(int64(1)), new(int64(2)), "kind (b), the selected load", "+1 "+unit)
		if row.Kind != compare.ExplainedByLoad {
			t.Errorf("row %s is of kind %q", row.Class, row.Kind)
		}
	}
	requireMode(t, r, compare.VerdictPass)
	// Without the stream at the recorded load the target-load stream's differences from the
	// baseline are not compared, which leaves the mode incomplete.
	r = compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, Target: true}), target)
	requireRow(t, rowOf(t, r, compare.GroupScheduling, "differences from the simulated historical baseline"), compare.VerdictIncomplete, nil, nil,
		"no stream of the candidate at the recorded load was given")
	requireMode(t, r, compare.VerdictIncomplete)
}

func TestAHistoricalDiscrepancyIsReportedApart(t *testing.T) {
	t.Parallel()
	in := fixtureInput()
	// The baseline plays run 7001's pull request event and copy-1's two groups, the first following
	// run 7002, its source's one recorded merge group, the second beyond it: simulated historical
	// mode reports its merge_group runs 1 above the record's.
	group := func(n int, source int64, at string) compare.StreamRun {
		id := fmt.Sprintf("copy-1/s1/g%d", n)
		return streamRun(id+"|"+ciWorkflow, "copy-1", id, ciWorkflow, "merge_group", source, at)
	}
	pull := streamRun("source:7001#1|"+ciWorkflow, "", "", ciWorkflow, "pull_request", 7001, "2026-11-23T09:59:30Z")
	baseline := compare.Stream{Mode: string(sim.ModeSimulatedHistorical), From: spanFrom, End: spanEnd,
		Runs: []compare.StreamRun{pull, group(1, 7002, "2026-11-24T09:29:30Z"), group(2, 0, "2026-11-24T11:00:00Z")}}
	historical := compared(t, compare.Inputs{Capacity: in, Selection: selectionOf(t, in), APINotRequested: true}, baseline)
	class := "runs of acme/widgets .github/workflows/ci.yaml on merge_group (queue-created)"
	requireRow(t, rowOf(t, historical, compare.GroupScheduling, class), compare.VerdictReported, new(int64(1)), new(int64(2)), "reported, not held to the record")
	// The candidate's queue builds a third group: 1 merge_group run above the baseline, the same
	// class and sign simulated historical mode reported, kind (c), in a row of its own.
	pull.SourceRun = 0
	candidate := compare.Stream{Mode: string(sim.ModeCandidate), From: spanFrom, End: spanEnd,
		Runs: []compare.StreamRun{pull, group(1, 0, "2026-11-24T09:29:30Z"), group(2, 0, "2026-11-24T11:00:00Z"), group(3, 0, "2026-11-24T12:30:00Z")}}
	r := compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, BaselineReport: historical}), candidate)
	row := rowOf(t, r, compare.GroupScheduling, class)
	requireRow(t, row, compare.VerdictReported, new(int64(2)), new(int64(3)), "kind (c), a discrepancy simulated historical mode already reported of the same class and sign",
		class+", +1 runs against the record")
	if row.Kind != compare.ExplainedByHistorical {
		t.Errorf("row %s is of kind %q", class, row.Kind)
	}
	if row := rowOf(t, r, compare.GroupScheduling, "runs of acme/widgets .github/workflows/ci.yaml on pull_request (queue-independent)"); row.Verdict != compare.VerdictPass {
		t.Errorf("the pull request event's runs are %+v", row)
	}
	requireMode(t, r, compare.VerdictPass)
	// A difference of the other sign is no discrepancy simulated historical mode reported, and,
	// with no evidence of its own, it is not explained.
	candidate.Runs = candidate.Runs[:2]
	r = compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, BaselineReport: historical}), candidate)
	if row := rowOf(t, r, compare.GroupScheduling, class); row.Verdict == compare.VerdictReported || row.Verdict == compare.VerdictPass || row.Kind != "" {
		t.Errorf("the merge_group run below the baseline is %+v", row)
	}
}

// The API fixtures of candidate mode: job `build` of ci.yaml runs .github/scripts/build.sh, at
// run 7001's head a… (its trace's execution revision) and at candidateHead.
const (
	buildScript = ".github/scripts/build.sh"
	buildYAML   = "on: [pull_request, merge_group]\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: " + buildScript + "\n"
)

// scriptInput is the fixture input with ci.yaml and build.sh at run 7001's head and at
// candidateHead, build.sh being recorded at the first and head at the second.
func scriptInput(recorded, head string) capacity.Inputs {
	in := fixtureInput()
	r := in.Repositories[repo]
	execution := strings.Repeat("a", 40)
	r.Sources = append(r.Sources, sourceFile(execution, ciWorkflow, buildYAML), sourceFile(execution, buildScript, recorded),
		sourceFile(candidateHead, ciWorkflow, buildYAML), sourceFile(candidateHead, buildScript, head))
	return in
}

// The two versions of build.sh: the recorded one lists the pull request's files and reads two of
// them; the head's lists them alone.
const (
	listAndRead = "gh api repos/acme/widgets/pulls/5/files\ngh api repos/acme/widgets/contents/a\ngh api repos/acme/widgets/contents/b\n"
	listOnly    = "gh api repos/acme/widgets/pulls/5/files\n"
)

// headTrace is the candidate's own export of job `build`: the fixture's job 71001 trace renamed
// candidate-7101-build, with the requests of seqs alone and job 72001's trace left out.
func headTrace(t *testing.T, seqs ...int64) *export {
	t.Helper()
	e := fixtureExport(t)
	e.dropTrace(traceB)
	for _, seq := range []int64{1, 2, 3} {
		if !slices.Contains(seqs, seq) {
			e.dropRequest(t, traceA, seq)
			e.dropLines(func(l map[string]any) bool { return l["trace_id"] == traceA && seqOf(l) == strconv.FormatInt(seq, 10) })
		}
	}
	e.job(t, traceA)["trace_id"], e.binding(t, traceA)["trace_id"] = "candidate-7101-build", "candidate-7101-build"
	for _, l := range e.linesOf(traceA) {
		l["trace_id"] = "candidate-7101-build"
	}
	return e
}

// recordedTrace is the recorded observations of job `build`: the fixture's export with job 72001's
// trace left out, so trace-7001-build, with its three requests, is the job's one observation.
func recordedTrace(t *testing.T) *export {
	t.Helper()
	e := fixtureExport(t)
	e.dropTrace(traceB)
	return e
}

// buildStream is a stream of mode of copy-1's pull request event's ci.yaml run and its job
// `build`, ready at 2026-11-25T12:00:00Z, which plays each request of seqs of trace (of m) one
// second after another from 12:00:01, with the product's accounting of them.
func buildStream(t *testing.T, mode sim.CapacityMode, m capacity.TraceManifest, trace string, seqs ...int64) compare.Stream {
	t.Helper()
	const id = "pr_event:copy-1/7001|" + ciWorkflow
	at := utc("2026-11-25T12:00:00Z")
	records := []sim.CapacityEvent{runOf(repo, "copy-1", id, "", ciWorkflow, "pull_request", 0, at),
		{Kind: sim.EventJobReady, At: at, Repo: repo, Copy: "copy-1", Job: &sim.JobRecord{Instance: id + "|1|build", Attempt: id + "|1", Workflow: ciWorkflow, Key: "build",
			Name: "build", ReadyAt: at}}}
	var placed []capacity.PlacedRequest
	for i, seq := range seqs {
		placed = append(placed, capacity.PlacedRequest{TraceID: trace, RequestSeq: seq, At: at.Add(time.Duration(i+1) * time.Second), Request: requestOf(t, m, trace, seq)})
	}
	contributions := []capacity.TraceContribution{{Instance: id + "|1|build", Repository: repo, Status: capacity.ContributionComplete, Requests: placed}}
	return compare.StreamOf(string(mode), records, spanFrom, spanEnd, contributions, account(t, mode, contributions, background(t), fixtureLimits(t), nil, capacity.CancellationPolicy{}))
}

// scriptReport is the comparison of the candidate's stream of job `build`, which plays the head
// trace's requests of played, against the baseline, which plays the recorded observation's three:
// in's files, the head's trace of seqs and the recorded observations (nil for none).
func scriptReport(t *testing.T, in capacity.Inputs, head *export, recorded *export, played []int64, change func(*compare.Stream)) compare.Report {
	t.Helper()
	templates := head.observations(t)
	baseline := buildStream(t, sim.ModeSimulatedHistorical, recordedTrace(t).observations(t).Manifest, traceA, 1, 2, 3)
	candidate := buildStream(t, sim.ModeCandidate, templates.Manifest, "candidate-7101-build", played...)
	if change != nil {
		change(&candidate)
	}
	inputs := compare.Inputs{Capacity: in, Selection: selectionOf(t, in), Templates: templates, Background: background(t), Limits: fixtureLimits(t),
		Candidate: &compare.Candidate{Head: candidateHead, Selection: headSelection(t, in), Baseline: baseline}}
	if recorded != nil {
		o := recorded.observations(t)
		inputs.Recorded = &o
	}
	return compared(t, inputs, candidate)
}

// buildRequests is the class of the API rows of job `build`.
const buildRequests = "api requests of job build of acme/widgets .github/workflows/ci.yaml"

func TestAScriptOnlyAPIReductionIsExplained(t *testing.T) {
	t.Parallel()
	// build.sh changed between run 7001's head a… and the head, ci.yaml did not: the head's trace
	// of `build` makes 1 request, its recorded observation 3, and the candidate plays 1 against the
	// baseline's 3.
	r := scriptReport(t, scriptInput(listAndRead, listOnly), headTrace(t, 1), recordedTrace(t), []int64{1}, nil)
	execution := strings.Repeat("a", 40)
	row := rowOf(t, r, compare.GroupAPI, buildRequests)
	requireRow(t, row, compare.VerdictReported, new(int64(3)), new(int64(1)), "kind (a), a change of the final implementation",
		fmt.Sprintf("%s is blob %s at the recorded revision %s and %s at the head %s", buildScript, raw.BlobSHA([]byte(listAndRead)), execution, raw.BlobSHA([]byte(listOnly)),
			candidateHead),
		"over the 1 job instances both streams ran, the head's trace of job build of .github/workflows/ci.yaml against the recorded observation of the same job gives -2 requests: "+
			"candidate-7101-build (1 requests) against trace-7001-build (3 requests)")
	if row.Kind != compare.ExplainedByImplementation || strings.Contains(row.Reason, ciWorkflow+" is blob") {
		t.Errorf("row %s is of kind %q, naming the workflow file as changed: %s", row.Class, row.Kind, row.Reason)
	}
	requireMode(t, r, compare.VerdictPass)
	// The traces explain the size of a difference, not its direction alone: the head's trace of
	// `build` makes 2 requests, 1 fewer than the recorded observation's 3, and the candidate's
	// instance plays none of them, 3 fewer than the baseline's. The traces account for -1 of the
	// streams' -3, and the rest is unexplained, which fails.
	r = scriptReport(t, scriptInput(listAndRead, listOnly), headTrace(t, 1, 2), recordedTrace(t), nil, nil)
	requireRow(t, rowOf(t, r, compare.GroupAPI, buildRequests), compare.VerdictFail, new(int64(3)), new(int64(0)), "no kind explains it",
		"the independent comparison shows -1, and the streams differ by -3", "candidate-7101-build (2 requests) against trace-7001-build (3 requests)")
	requireMode(t, r, compare.VerdictFail)
}

func TestCandidateScriptDifferenceUsesRecordedJobObservations(t *testing.T) {
	t.Parallel()
	in := scriptInput(listAndRead, listOnly)
	// Kind (a) reads the final head's trace of the job and its matched historical job's
	// recorded-observation row: with it the reduction is explained.
	r := scriptReport(t, in, headTrace(t, 1), recordedTrace(t), []int64{1}, nil)
	requireRow(t, rowOf(t, r, compare.GroupAPI, buildRequests), compare.VerdictReported, new(int64(3)), new(int64(1)), "trace-7001-build (3 requests)")
	requireMode(t, r, compare.VerdictPass)
	// Without recorded observations, or with recorded observations that hold no trace of the job,
	// the reduction cannot pass as explained.
	noJob := recordedTrace(t)
	noJob.dropTrace(traceA)
	for name, recorded := range map[string]*export{"no recorded observations": nil, "no recorded observation of the job": noJob} {
		r := scriptReport(t, in, headTrace(t, 1), recorded, []int64{1}, nil)
		row := rowOf(t, r, compare.GroupAPI, buildRequests)
		requireRow(t, row, compare.VerdictIncomplete, new(int64(3)), new(int64(1)), "the recorded observations hold no trace")
		if row.Kind != "" || r.Verdict == compare.VerdictPass {
			t.Errorf("%s: the row is of kind %q and the mode %s", name, row.Kind, r.Verdict)
		}
	}
}

func TestAnUnexplainedReductionFails(t *testing.T) {
	t.Parallel()
	// Fewer requests, the head's trace making fewer than the recorded observation, with no file of
	// the job differing between the two revisions.
	r := scriptReport(t, scriptInput(listAndRead, listAndRead), headTrace(t, 1), recordedTrace(t), []int64{1}, nil)
	requireRow(t, rowOf(t, r, compare.GroupAPI, buildRequests), compare.VerdictFail, new(int64(3)), new(int64(1)), "no kind explains it",
		"no file it read differs between its recorded revision and the head")
	requireMode(t, r, compare.VerdictFail)
	// Fewer requests with build.sh changed, and the head's trace making as many as the recorded
	// observation: a changed file with no difference in the comparison explains nothing.
	r = scriptReport(t, scriptInput(listAndRead, listOnly), headTrace(t, 1, 2, 3), recordedTrace(t), []int64{1}, nil)
	requireRow(t, rowOf(t, r, compare.GroupAPI, buildRequests), compare.VerdictFail, new(int64(3)), new(int64(1)), "no kind explains it",
		"the independent comparison shows 0, and the streams differ by -2", buildScript+" is blob")
	requireMode(t, r, compare.VerdictFail)
}

func TestALabelledAccountingFaultFails(t *testing.T) {
	t.Parallel()
	// The script-only reduction, kind (a), with the core budget's busiest hour reported as 2, where
	// the stream's own one request gives 1.
	r := scriptReport(t, scriptInput(listAndRead, listOnly), headTrace(t, 1), recordedTrace(t), []int64{1}, func(s *compare.Stream) {
		i := slices.IndexFunc(s.Budgets, func(b compare.StreamBudget) bool { return b.Budget == coreBudget })
		if i < 0 || s.Budgets[i].RollingPeak.Units != 1 {
			t.Fatalf("the candidate's core budget is %+v", s.Budgets)
		}
		s.Budgets[i].RollingPeak.Units = 2
	})
	if row := rowOf(t, r, compare.GroupAPI, buildRequests); row.Kind != compare.ExplainedByImplementation {
		t.Fatalf("the reduction is %+v", row)
	}
	requireRow(t, rowOf(t, r, compare.GroupAPI, budgetRow(coreBudget, "busiest 60 minutes, as the stream's accounting reports it against its own requests and background events")),
		compare.VerdictFail, new(int64(1)), new(int64(2)), "an accounting fault, whatever kind explains its difference")
	requireMode(t, r, compare.VerdictFail)
}

func TestALabelledSchedulingFaultFails(t *testing.T) {
	t.Parallel()
	in := fixtureInput()
	// Each copy's pull_request run of ci.yaml runs `lint` in pool standard, of 360 slots, from
	// 12:00:00 on 2026-11-25 for job 71002's recorded 110 s. At the recorded load copy-1 alone, as the
	// baseline does; at the target load 361 copies, all at once.
	start, end := utc("2026-11-25T12:00:00Z"), utc("2026-11-25T12:01:50Z")
	copies := func(mode sim.CapacityMode, n int) compare.Stream {
		s := compare.Stream{Mode: string(mode), From: spanFrom, End: spanEnd}
		for k := range n {
			copyID := fmt.Sprintf("copy-%03d", k+1)
			run := streamRun(fmt.Sprintf("pr_event:%s/7001|%s", copyID, ciWorkflow), copyID, "", ciWorkflow, "pull_request", 0, "2026-11-25T11:59:00Z")
			job := streamJob(run, "lint")
			job.Pool, job.Source, job.Ready, job.Started, job.Ended, job.Outcome = "standard", &sim.JobSource{RunID: 7001, RunAttempt: 1, JobID: 71002}, &start, &start, &end, "success"
			s.Runs, s.Jobs = append(s.Runs, run), append(s.Jobs, job)
		}
		return s
	}
	baseline, recordedLoad := copies(sim.ModeSimulatedHistorical, 1), copies(sim.ModeCandidate, 1)
	for i := range baseline.Runs {
		baseline.Runs[i].SourceRun = 7001
	}
	pools := map[string]int{"standard": 360}
	r := compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, Target: true, RecordedLoad: &recordedLoad, Pools: pools}),
		copies(sim.ModeCandidate, 361))
	// Its 360 more runs carry the selected load's label, kind (b); the 361st start while all 360
	// slots are held fails all the same.
	load := rowOf(t, r, compare.GroupScheduling, "at the target load against the recorded load: runs of acme/widgets .github/workflows/ci.yaml on pull_request (a copy's event)")
	if load.Kind != compare.ExplainedByLoad || *load.Difference != 360 {
		t.Fatalf("the target load's runs are %+v", load)
	}
	requireRow(t, rowOf(t, r, compare.GroupScheduling, "slots of pool standard held at once"), compare.VerdictFail, new(int64(360)), new(int64(361)),
		"started at 2026-11-25T12:00:00Z while all 360 of the pool's slots were held: a scheduling fault, whatever kind explains its difference")
	requireMode(t, r, compare.VerdictFail)
	// At 360 copies the pool holds every start, and the stream passes.
	r = compared(t, candidateInputs(t, in, compare.Candidate{Baseline: baseline, Target: true, RecordedLoad: &recordedLoad, Pools: pools}), copies(sim.ModeCandidate, 360))
	requireRow(t, rowOf(t, r, compare.GroupScheduling, "slots of pool standard held at once"), compare.VerdictPass, new(int64(360)), new(int64(360)))
	requireMode(t, r, compare.VerdictPass)
}

// fixtureReport is the recorded-schedule comparison of the fixture week, which passes, and of the
// same stream with job 71001's second read dropped, which fails, with the inputs they read.
func fixtureReports(t *testing.T) (compare.Inputs, compare.Stream, compare.Report, compare.Report) {
	t.Helper()
	in, limits, bg := fixtureInput(), fixtureLimits(t), background(t)
	inputs := inputsOf(t, in, fixtureExport(t), fixtureExport(t), bg, limits)
	stream := recordedStream(t, in, fixtureExport(t), bg, limits)
	pass := compared(t, inputs, stream)
	requireMode(t, pass, compare.VerdictPass)
	dropped := stream
	dropped.Requests = slices.DeleteFunc(slices.Clone(stream.Requests), func(q compare.StreamRequest) bool { return q.TraceID == traceA && q.RequestSeq == 2 })
	fail := compared(t, inputs, dropped)
	requireMode(t, fail, compare.VerdictFail)
	return inputs, stream, pass, fail
}

// identityOf is the run_identity of the fixture's stream of seed and scenario.
func identityOf(t *testing.T, seed uint64, scenario string) string {
	t.Helper()
	id, err := capacity.RunIdentity(capacity.RunInputs{RuleIDs: capacity.RuleIDs{Admission: "main", Merge: "github-queue", Priority: "rank"},
		ArrivalManifestDigest: strings.Repeat("1", 64), ArrivalMultiplicity: "one", CancellationPolicyDigest: strings.Repeat("2", 64),
		RunnerInputDigest: strings.Repeat("3", 64), CohortEnd: spanEnd, CohortFrom: spanFrom, EventSourceManifestDigest: strings.Repeat("4", 64),
		Mode: string(sim.ModeRecordedSchedule), RecordedWindowDigest: strings.Repeat("5", 64), RunnerPolicyDigest: strings.Repeat("6", 64),
		CopyConflictScenario: scenario, Seed: strconv.FormatUint(seed, 10), SelectionInputDigest: strings.Repeat("7", 64), SimulationEnd: spanEnd,
		SimulationFrom: spanFrom, WorkloadRevision: selection.WorkloadHistorical})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// captures is the capture of the fixture's bindings file beside the replay templates and beside
// the recorded observations, each with its reader identity changed by change (nil for none).
func captures(t *testing.T, change func(map[string]any)) []compare.Capture {
	t.Helper()
	e := fixtureExport(t)
	if change != nil {
		change(e.bindings["reader_identity"].(map[string]any))
	}
	b := e.observations(t).Bindings
	return []compare.Capture{compare.CaptureOf(compare.CaptureTraces, b), compare.CaptureOf(compare.CaptureRecordedObservations, b)}
}

func TestEveryEmittedStreamMustPass(t *testing.T) {
	t.Parallel()
	inputs, stream, pass, fail := fixtureReports(t)
	scenarios := []string{string(sim.CopyScenarioFitted), string(sim.CopyScenarioAllConflict), string(sim.CopyScenarioNoConflict)}
	// run writes the report of each of three seeds and three scenarios into a directory of its own,
	// the stream of seed 2 under all_conflict failing where failing holds and given no report where
	// missing does, and the summary of them.
	run := func(t *testing.T, failing, missing bool) (string, compare.Summary, []string) {
		dir := t.TempDir()
		var entries []compare.SummaryStream
		var ids []string
		for seed := uint64(1); seed <= 3; seed++ {
			for _, scenario := range scenarios {
				e := compare.Emitted{RunIdentity: identityOf(t, seed, scenario), Seed: seed, Scenario: scenario}
				ids = append(ids, e.RunIdentity)
				report, odd := pass, seed == 2 && scenario == string(sim.CopyScenarioAllConflict)
				switch {
				case odd && missing:
					entries = append(entries, compare.Unreported(e))
					continue
				case odd && failing:
					report = fail
				}
				file, err := compare.WriteStreamReport(dir, compare.StreamReportOf(e, inputs, stream, report))
				if err != nil {
					t.Fatal(err)
				}
				entries = append(entries, compare.StreamReportOf(e, inputs, stream, report).Entry(file))
			}
		}
		s, err := compare.Summarize(compare.SummaryInputs{Mode: string(sim.ModeRecordedSchedule), Streams: entries, Captures: captures(t, nil)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := compare.WriteSummary(filepath.Join(dir, "summary.json"), s); err != nil {
			t.Fatal(err)
		}
		return dir, s, ids
	}
	// Nine streams, each with its own run_identity, nine reports in the events directory, each its
	// own stream's, and a summary that passes.
	dir, s, ids := run(t, false, false)
	if len(slices.Compact(slices.Sorted(slices.Values(ids)))) != 9 || len(s.Streams) != 9 || s.Verdict != compare.VerdictPass || s.Evidence != compare.EvidenceAcceptance {
		t.Fatalf("the summary of nine passing streams is %+v", s)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.report.json"))
	if err != nil || len(files) != 9 {
		t.Fatalf("the events directory holds %q (%v)", files, err)
	}
	for i, e := range s.Streams {
		var back compare.StreamReport
		if err := json.Unmarshal(testFile(t, filepath.Join(dir, *e.Report)), &back); err != nil {
			t.Fatal(err)
		}
		seed, scenario := strconv.Itoa(i/3+1), scenarios[i%3]
		if e.RunIdentity != ids[i] || *e.Report != ids[i]+".report.json" || back.RunIdentity != ids[i] || back.Seed != seed || back.Scenario != scenario ||
			e.Seed != seed || e.Scenario != scenario || back.Verdict != compare.VerdictPass || back.SchemaVersion != compare.ReportVersion {
			t.Errorf("stream %d of the summary is %+v, and its report names %s, seed %s, scenario %s, verdict %s", i, e, back.RunIdentity, back.Seed, back.Scenario, back.Verdict)
		}
	}
	// One failing row in one stream fails the summary, naming that stream's run_identity, and no
	// other stream's result stands for it.
	_, s, ids = run(t, true, false)
	odd := ids[4]
	if s.Verdict != compare.VerdictFail || len(s.Reasons) != 1 || !strings.Contains(s.Reasons[0], "stream "+odd+" (seed 2, scenario all_conflict) fails") ||
		!strings.Contains(s.Reasons[0], "api: "+replayed("request", 2, traceA)) || *s.Streams[4].Verdict != compare.VerdictFail {
		t.Fatalf("the summary with one failing stream is %s: %q", s.Verdict, s.Reasons)
	}
	// A stream with no report makes the summary incomplete.
	_, s, _ = run(t, false, true)
	if s.Verdict != compare.VerdictIncomplete || len(s.Streams) != 9 || s.Streams[4].Verdict != nil || s.Streams[4].Report != nil ||
		!strings.Contains(strings.Join(s.Reasons, "\n"), "stream "+odd+" (seed 2, scenario all_conflict) has no report") {
		t.Fatalf("the summary with a stream of no report is %s: %q", s.Verdict, s.Reasons)
	}
	// Two streams of one run_identity are refused: one seed's result never replaces another's.
	e := compare.StreamReportOf(compare.Emitted{RunIdentity: odd, Seed: 2, Scenario: "all_conflict"}, inputs, stream, pass).Entry("x.report.json")
	if _, err := compare.Summarize(compare.SummaryInputs{Mode: string(sim.ModeRecordedSchedule), Streams: []compare.SummaryStream{e, e}, Captures: captures(t, nil)}); err == nil {
		t.Fatal("a summary of two streams of one run_identity is not refused")
	}
}

// testFile is the bytes of path.
func testFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestADiagnosticCaptureCannotPass(t *testing.T) {
	t.Parallel()
	inputs, stream, pass, _ := fixtureReports(t)
	entry := compare.StreamReportOf(compare.Emitted{RunIdentity: identityOf(t, 1, "fitted"), Seed: 1, Scenario: "fitted"}, inputs, stream, pass).Entry("a.report.json")
	summary := func(c []compare.Capture) compare.Summary {
		s, err := compare.Summarize(compare.SummaryInputs{Mode: string(sim.ModeRecordedSchedule), Streams: []compare.SummaryStream{entry}, Captures: c})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The bindings files name another reader than the dedicated shared reader App: the summary's
	// evidence is diagnostic, with that identity and its reads, and it is not pass, though every
	// row of the stream passes.
	diagnostic := captures(t, func(identity map[string]any) {
		identity["app"], identity["dedicated_shared_reader"], identity["installation_id"] = "acme-diagnostic-reader", false, "100000009"
	})
	s := summary(diagnostic)
	if len(entry.Failing) != 0 || len(entry.Incomplete) != 0 || s.Evidence != compare.EvidenceDiagnostic || s.Verdict == compare.VerdictPass ||
		!strings.Contains(strings.Join(s.Reasons, "\n"), "the traces bindings file names the reader identity acme-diagnostic-reader (installation 100000009)") {
		t.Fatalf("the diagnostic summary is %s with evidence %s: %q", s.Verdict, s.Evidence, s.Reasons)
	}
	for _, c := range s.Captures {
		if c.ReaderIdentity != (capacity.ReaderIdentity{App: "acme-diagnostic-reader", InstallationID: "100000009"}) || fmt.Sprint(c.ReaderReads["archive_reads"]) != "2" {
			t.Errorf("the %s capture is %+v", c.Input, c)
		}
	}
	// The same inputs with the shared App's identity: acceptance, and pass.
	s = summary(captures(t, nil))
	if s.Evidence != compare.EvidenceAcceptance || s.Verdict != compare.VerdictPass || len(s.Reasons) != 0 {
		t.Fatalf("the acceptance summary is %s with evidence %s: %q", s.Verdict, s.Evidence, s.Reasons)
	}
}

// readerLimits is the limit manifest of the reader App's installation 100000001, its core primary
// limit 12,000 an hour.
func readerLimits(t *testing.T) capacity.LimitManifest {
	t.Helper()
	path := filepath.Join(t.TempDir(), "limits.json")
	data := `{"budgets":[{"budget_owner_id":"100000001","budget_owner_kind":"app_installation","content_hour_limit":500,"content_minute_limit":80,"evidence_ref":null,` +
		`"primary_hourly_limit":12000,"rate_resource":"core","reset_observations":[]}],"producer_revision":"acme-limit-producer-1","schema_version":1,` +
		`"source_digest":"sha256:` + strings.Repeat("3", 64) + `"}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, err := capacity.ReadLimitManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// readerReport is the reader report of a target-load run over the fixture week whose reader App
// reads value in its reading window over [08:00, 09:00) of 2026-11-24 and 1,000 in its result
// window over the same hour.
func readerReport(t *testing.T, value int64) *capacity.ReaderReport {
	t.Helper()
	window := func(prefix string, value int64) callerSpec {
		return callerSpec{id: prefix + "2026-11-24T08:00:00Z", relation: capacity.RelationBounded, owner: [2]string{"app_installation", "100000001"},
			bound: fmt.Sprintf(`{"interval":{"end":"2026-11-24T09:00:00Z","start":"2026-11-24T08:00:00Z"},"justification":"the reading's schedule","value":%d}`, value)}
	}
	a, err := capacity.Account(capacity.AccountingInputs{Mode: string(sim.ModeCandidate), Target: true, From: spanFrom, End: spanEnd, CohortFrom: spanFrom, CohortEnd: spanEnd,
		Background: background(t, window(capacity.ReaderReadingPrefix, value), window(capacity.ReaderResultsPrefix, 1000)), Limits: readerLimits(t),
		ReaderInstallation: "100000001"})
	if err != nil {
		t.Fatal(err)
	}
	r := capacity.BuildReaderReport(a)
	if r == nil {
		t.Fatal("the target-load run has no reader report")
	}
	return r
}

func TestTheSummaryCopiesTheReaderReport(t *testing.T) {
	t.Parallel()
	inputs, stream, pass, _ := fixtureReports(t)
	entry := compare.StreamReportOf(compare.Emitted{RunIdentity: identityOf(t, 1, "fitted"), Seed: 1, Scenario: "fitted"}, inputs, stream, pass).Entry("a.report.json")
	summary := func(windows bool, r *capacity.ReaderReport) compare.Summary {
		s, err := compare.Summarize(compare.SummaryInputs{Mode: string(sim.ModeCandidate), Streams: []compare.SummaryStream{entry}, ReaderWindows: windows, ReaderReport: r,
			Captures: captures(t, nil)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// At the target load the summary carries the reader report field for field: the reads of each
	// prefix, the last completion, and the reader resource's busiest hour, 7,000 of 12,000 (58.3%),
	// with its verdict, here pass.
	report := readerReport(t, 6000)
	if report.Resources[0].RollingPeak.UnitsOrBound != 7000 || *report.Resources[0].Ratio != "58.3%" || report.Resources[0].Verdict != compare.VerdictPass ||
		!report.LastCompletion.Equal(utc("2026-11-24T09:00:00Z")) || len(report.Reads) != 2 || report.Reads[0].PlacedReads != 6000 {
		t.Fatalf("the reader report is %+v", report)
	}
	s := summary(true, report)
	path := filepath.Join(t.TempDir(), "summary.json")
	if _, err := compare.WriteSummary(path, s); err != nil {
		t.Fatal(err)
	}
	readerPath := filepath.Join(t.TempDir(), "reader-report.json")
	if _, err := capacity.WriteReaderReport(readerPath, *report); err != nil {
		t.Fatal(err)
	}
	var written struct {
		ReaderReport json.RawMessage `json:"reader_report"`
	}
	if err := json.Unmarshal(testFile(t, path), &written); err != nil {
		t.Fatal(err)
	}
	var copied, own any
	decodeExact(t, written.ReaderReport, &copied)
	decodeExact(t, testFile(t, readerPath), &own)
	if !reflect.DeepEqual(copied, own) || !reflect.DeepEqual(*s.ReaderReport, *report) || s.Verdict != compare.VerdictPass {
		t.Fatalf("the summary is %s and carries the reader report %s, not the run's", s.Verdict, written.ReaderReport)
	}
	// A run at the recorded load writes no reader report, and the summary carries none.
	s = summary(false, nil)
	if s.ReaderReport != nil || s.Verdict != compare.VerdictPass {
		t.Fatalf("the recorded-load summary is %s with the reader report %+v", s.Verdict, s.ReaderReport)
	}
	// A target-load run with reader windows and no reader report is incomplete, naming it.
	s = summary(true, nil)
	if s.Verdict != compare.VerdictIncomplete || !strings.Contains(strings.Join(s.Reasons, "\n"), "wrote no reader report (--reader-report)") {
		t.Fatalf("the summary with no reader report is %s: %q", s.Verdict, s.Reasons)
	}
	// The reading window raised to 9,000: 10,000 of 12,000 in the busiest hour, 83.3%, which fails
	// the 80% criterion, and the summary fails.
	failing := readerReport(t, 9000)
	s = summary(true, failing)
	if failing.Resources[0].RollingPeak.UnitsOrBound != 10000 || *failing.Resources[0].Ratio != "83.3%" || s.Verdict != compare.VerdictFail ||
		!strings.Contains(strings.Join(s.Reasons, "\n"), "the reader report's busiest hour of core fails: 10000 of 83.3%") {
		t.Fatalf("the summary with a failing reader report is %s: %q (%+v)", s.Verdict, s.Reasons, failing.Resources)
	}
}
