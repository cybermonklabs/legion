package capacity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The controlled repository and revision of the placement fixtures: acme/widgets' ci.yaml, proven
// at revision c… for run 8001's attempt 1.
const (
	placeRepo     = "acme/widgets"
	placeWorkflow = ".github/workflows/ci.yaml"
)

var placeRevision = strings.Repeat("c", 40)

// tracedRequest is one request of a hand-written trace: its sequence, its offset and response
// offset from the inventory start in nanoseconds ("null" for none), its step_key (nil for null) and
// its route.
type tracedRequest struct {
	seq              int
	offset, response string
	key              *string
	route            string
}

// tracedJob is one hand-written trace: its id, the inventory job it binds, its job key, and its
// requests.
type tracedJob struct {
	trace    string
	job      string
	key      string
	requests []tracedRequest
	attempt  int
}

// placeRun is the traced run 8001 of the placement fixtures: its workflow's path, its event, the
// workflow's content at the proven revision c…, and the other files the revision holds.
type placeRun struct {
	path, event, workflow string
	files                 map[string]string
}

// traceSet writes the traces of run 8001 (attempt 1) in API-contract v18's shapes, each request a
// core REST read of acme/widgets charged one unit, and its bindings file with each request's
// step_key, reads both with the strict decoders and binds them to in.
func traceSet(t *testing.T, in capacity.Inputs, workload string, run placeRun, traces ...tracedJob) capacity.TraceSet {
	t.Helper()
	var jobsJSON, bindingsJSON []string
	for i, tr := range traces {
		attempt := tr.attempt
		if attempt == 0 {
			attempt = 1
		}
		var requests, steps []string
		for _, r := range tr.requests {
			route := r.route
			if route == "" {
				route = "/repos/acme/widgets/pulls/5"
			}
			requests = append(requests, fmt.Sprintf(`{"api_host":"api.github.com","budget_owner_id":"acme/widgets","budget_owner_kind":"actions_repository",`+
				`"charge_basis":null,"charge_class":"charged_rest","charge_upper_bound":null,"charged_units":1,"content_creation":false,"graphql_cost":null,`+
				`"method":"GET","offset_ns":%s,"rate_limit":15000,"rate_reset":null,"rate_resource":"core","request_count":1,"request_seq":%d,`+
				`"response_offset_ns":%s,"route":%q}`, r.offset, r.seq, r.response, route))
			stepKey := "null"
			if r.key != nil {
				stepKey = fmt.Sprintf("%q", *r.key)
			}
			steps = append(steps, fmt.Sprintf(`{"request_seq":%d,"step_key":%s}`, r.seq, stepKey))
		}
		jobsJSON = append(jobsJSON, fmt.Sprintf(`{"event_name":%q,"job_duration_ns":null,"job_key":%q,"matrix":{},"repository":"acme/widgets",`+
			`"requests":[%s],"selection_rule":"source_job","source_job_instance_id":"6e5d4c3b-2a19-4f08-9e7d-6c5b4a3928%02d","source_run_attempt":%d,`+
			`"source_run_id":"8001","trace_id":%q,"workflow_path":%q}`, run.event, tr.key, strings.Join(requests, ","), i, attempt, tr.trace, run.path))
		bindingsJSON = append(bindingsJSON, fmt.Sprintf(`{"clock_anchor":null,"coverage":"complete","inventory_job_id":%q,"inventory_job_started_at":"2026-11-23T10:00:00Z",`+
			`"job_name":null,"job_started_at_source":"inventory","join":"unambiguous","request_steps":[%s],"run_attempt_started_at":null,`+
			`"run_attempt_started_at_source":null,"timing":{"bases":["utc_fallback"],"join":"unambiguous","reasons":[],"status":"complete"},"trace_id":%q}`,
			tr.job, strings.Join(steps, ","), tr.trace))
	}
	manifest := []byte(`{"jobs":[` + strings.Join(jobsJSON, ",") + `],"producer_revision":"producer","schema_version":1,"source_digest":"sha256:` +
		strings.Repeat("5", 64) + `"}`)
	sum := sha256.Sum256(manifest)
	bindings := []byte(`{"jobs":[` + strings.Join(bindingsJSON, ",") + `],"producer_revision":"producer",` +
		`"reader_identity":{"app":"acme-shared-reader","dedicated_shared_reader":true,"installation_id":"100000001"},"reader_reads":{},"schema_version":1,` +
		`"trace_manifest_digest":"` + hex.EncodeToString(sum[:]) + `"}`)
	dir := t.TempDir()
	for name, data := range map[string][]byte{"traces.json": manifest, "trace-bindings.json": bindings} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, manifestDigest, err := capacity.ReadTraceManifest(filepath.Join(dir, "traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, bindingsDigest, err := capacity.ReadTraceBindings(filepath.Join(dir, "trace-bindings.json"), m, manifestDigest)
	if err != nil {
		t.Fatal(err)
	}
	set, err := capacity.BindTraces(in, m, manifestDigest, b, bindingsDigest, workload)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// recordedStep is one collected step of a job, at seconds from its start (to below 0 for none:
// skipped).
type recordedStep struct {
	name     string
	from, to float64
}

// placeInput is a capacity input of acme/widgets holding run 8001, at head a… proven at workflow
// revision c…, whose files at c… run gives, and the given jobs of its attempt 1, each started at
// 10:00:00Z with its collected steps (none where steps is nil).
func placeInput(run placeRun, jobs map[int64][]recordedStep) capacity.Inputs {
	started := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	success, skipped, runner := "success", "skipped", "runner-1"
	var collected []raw.Job
	for _, id := range slices.Sorted(func(yield func(int64) bool) {
		for id := range jobs {
			if !yield(id) {
				return
			}
		}
	}) {
		job := raw.Job{ID: id, Name: "ci-ok", RunID: 8001, Attempt: 1, Started: &started, Status: "completed", Conclusion: &success, RunnerName: &runner}
		if id != 81001 {
			job.Name = fmt.Sprintf("ci-ok %d", id)
		}
		for i, s := range jobs[id] {
			step := raw.Step{Number: i + 1, Name: s.name, Status: "completed", Conclusion: &success}
			if s.to < 0 {
				step.Conclusion = &skipped
			} else {
				from, to := started.Add(time.Duration(s.from*float64(time.Second))), started.Add(time.Duration(s.to*float64(time.Second)))
				step.Started, step.Completed = &from, &to
			}
			job.Steps = append(job.Steps, step)
		}
		collected = append(collected, job)
	}
	file := func(path, content string) raw.SourceFile {
		return raw.SourceFile{Repository: placeRepo, Revision: placeRevision, Path: path, BlobSHA: raw.BlobSHA([]byte(content)), Content: &content, Source: "git",
			ReadAt: started}
	}
	r := &raw.CapacityRepository{
		TracedRuns: []raw.Run{{ID: 8001, Name: "CI", Event: run.event, Path: run.path, HeadSHA: strings.Repeat("a", 40), Attempt: 1,
			Status: "completed", Conclusion: "success", Created: started.Add(-time.Minute), Updated: started.Add(time.Hour)}},
		TracedJobs: map[int64][]raw.Job{8001: collected},
		Sources:    []raw.SourceFile{file(run.path, run.workflow)},
	}
	for path, content := range run.files {
		r.Sources = append(r.Sources, file(path, content))
	}
	facts := &selection.Facts{Provenance: []selection.Provenance{{Repository: placeRepo, Run: 8001, Attempt: 1, Event: run.event, Workflow: run.path,
		Status: selection.Exact, WorkflowRevision: &selection.Revision{Commit: placeRevision, Source: "controlled"}}}}
	return capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{placeRepo: r}, Selection: map[string]*selection.Facts{placeRepo: facts}}
}

// verdictWorkflow is ci.yaml's ci-ok job as the simulated job test holds it: a verdict step (a run
// step with no id, `__run`), then its hold (`id: hold`, ci-ok-hold.sh).
const verdictWorkflow = `on: merge_group
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: Reach the verdict
        run: echo verdict
      - name: Hold
        id: hold
        run: .github/scripts/ci-ok-hold.sh
`

// simulatedTraceSet is one trace of acme/widgets' ci-ok job 81001 (run 8001, attempt 1), collected
// started at 10:00:00Z with its verdict step from 0 s to 70 s and its hold from 70 s to 100 s: two
// requests of the verdict step, at +2 s answered at +3 s and at +65.5 s with no response, and the
// hold's REST read at +70.4 s, bound to the job through its bindings file.
func simulatedTraceSet(t *testing.T) capacity.TraceSet {
	t.Helper()
	run := placeRun{path: placeWorkflow, event: "merge_group", workflow: verdictWorkflow}
	in := placeInput(run, map[int64][]recordedStep{81001: {{"Reach the verdict", 0, 70}, {"Hold", 70, 100}}})
	return traceSet(t, in, selection.WorkloadHistorical, run, tracedJob{trace: "trace-8001-ci-ok", job: "81001", key: "ci-ok", requests: []tracedRequest{
		{seq: 1, offset: "2000000000", response: "3000000000", key: new("__run")},
		{seq: 2, offset: "65500000000", response: "null", key: new("__run")},
		{seq: 3, offset: "70400000000", response: "70500000000", key: new("hold")},
	}})
}

// simulatedRecords is a run's records of one job instance of acme/widgets whose intrinsic work came
// from job 81001, started at 10:07:30Z and, where stop is set, cancelled with that effective stop,
// or else holding from 10:09:00Z to 10:12:00Z; beside it, a competing repository's recorded job,
// which plays no attempt of the run's own, and an instance of a repository whose jobs take no
// trace.
func simulatedRecords(stop time.Time) []sim.CapacityEvent {
	start := time.Date(2026, 11, 23, 10, 7, 30, 0, time.UTC)
	source := &sim.JobSource{RunID: 8001, RunAttempt: 1, JobID: 81001}
	run := &sim.RunRecord{Run: "run-1", Attempt: "run-1/1", Number: 1, Event: "merge_group", Workflow: placeWorkflow}
	events := []sim.CapacityEvent{
		{Kind: sim.EventWorkflowCreated, At: start.Add(-time.Minute), Repo: placeRepo, Run: run},
		{Kind: sim.EventJobStarted, At: start, Repo: placeRepo, Job: &sim.JobRecord{Instance: "copy-1/ci-ok", Attempt: "run-1/1", StartedAt: start, Source: source}},
		{Kind: sim.EventJobStarted, At: start, Repo: "acme/other", Job: &sim.JobRecord{Instance: "competing", StartedAt: start, Source: source}},
		{Kind: sim.EventJobStarted, At: start, Repo: "acme/untraced", Job: &sim.JobRecord{Instance: "untraced/build", Attempt: "run-2/1", StartedAt: start, Source: source}},
	}
	reason := placeWorkflow + "#ci-ok#Hold"
	if stop.IsZero() {
		events = append(events,
			sim.CapacityEvent{Kind: sim.EventJobWaitChanged, At: start.Add(90 * time.Second), Repo: placeRepo, Wait: &sim.WaitRecord{Instance: "copy-1/ci-ok",
				Reason: reason, State: "behind_front", Waiting: true}},
			sim.CapacityEvent{Kind: sim.EventJobWaitChanged, At: start.Add(270 * time.Second), Repo: placeRepo, Wait: &sim.WaitRecord{Instance: "copy-1/ci-ok",
				Reason: reason, State: "at_front"}})
	} else {
		events = append(events, sim.CapacityEvent{Kind: sim.EventJobEnded, At: stop, Repo: placeRepo, Job: &sim.JobRecord{Instance: "copy-1/ci-ok",
			Attempt: "run-1/1", StartedAt: start, EndedAt: stop, Source: source, CancelClass: "replaced", Outcome: "cancelled"}})
	}
	return events
}

func at(t *testing.T, clock string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, "2026-11-23T"+clock+"Z")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestASimulatedJobPlaysItsTraceFromItsSimulatedStart: a trace whose inventory start was 10:00:00Z,
// with requests at +2 s and +65.5 s and a response at +3 s, played for an instance whose simulated
// start is 10:07:30Z, places its requests at 10:07:32Z and 10:08:35.5Z and the response at
// 10:07:33Z; with that instance cancelled at an effective stop of 10:08:00Z, the second request is
// not played. The hold's read, a state-driven request recorded at +70.4 s (0.4 s into the hold
// step), is generated once by the modeled hold, which begins at 10:09:00Z, at 10:09:00.4Z, not at
// its recorded offset (10:08:40.4Z); the cancelled instance models no hold, and its read is not
// generated. The run's instances are read from its records (jobs.TracedInstances).
func TestASimulatedJobPlaysItsTraceFromItsSimulatedStart(t *testing.T) {
	t.Parallel()
	set := simulatedTraceSet(t)
	keep := map[string]bool{placeRepo: true}
	place := func(t *testing.T, stop time.Time) capacity.TraceContribution {
		t.Helper()
		instances := jobs.TracedInstances(simulatedRecords(stop), keep)
		if len(instances) != 1 || instances[0].Instance != "copy-1/ci-ok" {
			t.Fatalf("the run's traced instances are %+v, want copy-1/ci-ok alone", instances)
		}
		contributions, err := set.Place("simulated_historical", instances)
		if err != nil {
			t.Fatal(err)
		}
		return contributions[0]
	}

	t.Run("rebased onto the simulated start", func(t *testing.T) {
		c := place(t, time.Time{})
		if c.Status != capacity.ContributionComplete || len(c.Requests) != 3 || c.AfterStop != 0 {
			t.Fatalf("the instance contributes %+v", c)
		}
		first, second := c.Requests[0], c.Requests[1]
		if !first.At.Equal(at(t, "10:07:32")) || first.ResponseAt == nil || !first.ResponseAt.Equal(at(t, "10:07:33")) {
			t.Errorf("request 1 at %s answered at %v, want 10:07:32Z and 10:07:33Z", first.At, first.ResponseAt)
		}
		if !second.At.Equal(at(t, "10:08:35.5")) || second.ResponseAt != nil {
			t.Errorf("request 2 at %s answered at %v, want 10:08:35.5Z and no response", second.At, second.ResponseAt)
		}
	})

	t.Run("a state-driven segment is generated once by its modeled wait", func(t *testing.T) {
		c := place(t, time.Time{})
		var reads []capacity.PlacedRequest
		for _, p := range c.Requests {
			if p.RequestSeq == 3 {
				reads = append(reads, p)
			}
		}
		if len(reads) != 1 || reads[0].Part != capacity.PartStateDriven || !reads[0].At.Equal(at(t, "10:09:00.4")) || !reads[0].ResponseAt.Equal(at(t, "10:09:00.5")) {
			t.Fatalf("the hold's read plays as %+v, want once at 10:09:00.4Z answered at 10:09:00.5Z", reads)
		}
	})

	t.Run("no request after the effective stop", func(t *testing.T) {
		c := place(t, at(t, "10:08:00"))
		if len(c.Requests) != 1 || c.AfterStop != 1 || c.Ungenerated != 1 || c.Requests[0].RequestSeq != 1 || !c.Requests[0].ResponseAt.Equal(at(t, "10:07:33")) {
			t.Fatalf("the cancelled instance contributes %+v, want request 1 alone with its response, request 2 not played and the hold's read not generated", c)
		}
	})
}

// segmentWorkflow is the hand-written ci.yaml of TestARequestTakesTheSegmentOfItsStep: its ci-ok job
// builds (`id: build`), checks out (actions/checkout with no id, whose key is
// `__actions_checkout`), holds (`id: hold`, running ci-ok-hold.sh), uploads (a run step with no
// id, `__run`) and reports (the ci-ok-report post, whose one inner step is `id: post`).
const segmentWorkflow = `on: merge_group
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: build
        id: build
        run: make build
      - name: checkout
        uses: actions/checkout@v4
      - name: hold
        id: hold
        run: .github/scripts/ci-ok-hold.sh
      - name: upload
        run: make upload
      - name: report
        uses: ./.github/actions/ci-ok-report
`

// keyWorkflow is the ci.yaml of the step-key rows: its steps have no ids, so build is `__run` and
// the hold `__run_2`, and its upload step uses the local composite action upload, whose two run
// steps are `__run` and `__run_2` too, each an inner step of the intrinsic upload.
const keyWorkflow = `on: merge_group
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: build
        run: make build
      - name: hold
        run: .github/scripts/ci-ok-hold.sh
      - name: upload
        uses: ./.github/actions/upload
      - name: report
        uses: ./.github/actions/ci-ok-report
`

// segmentActions are the local actions' definitions at the proven revision: ci-ok-report's one
// step, `id: post`, and upload's two run steps.
var segmentActions = map[string]string{
	".github/actions/ci-ok-report/action.yml": "runs:\n  using: composite\n  steps:\n    - id: post\n      run: \"$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh\"\n      shell: bash\n",
	".github/actions/upload/action.yml":       "runs:\n  using: composite\n  steps:\n    - run: make upload\n      shell: bash\n    - run: make publish\n      shell: bash\n",
}

// TestARequestTakesTheSegmentOfItsStep: against segmentWorkflow, whose job's steps are recorded
// with one-second precision as build 0-10 s, hold 10-100 s, upload 100-110 s and report 110-115 s,
// each request takes the part of the step its step_key names, a null-key request the part its time
// gives by more than a second from each end of every state-driven step's interval, and every other
// request is timing-incomplete and named. A key's candidates are the job's steps and the inner
// steps of the local composite actions they use: candidates of one part give it, and between
// candidates of different parts only time decides (keyWorkflow). An intrinsic request plays on the
// instance's own clock: the upload request recorded at 105 s (answered at 105.5 s) is past the
// hold's recorded 90 s, so it plays at 15 s for an instance whose modeled hold is 0 s and at 135 s
// for one whose hold is 120 s, and at its recorded 105 s in recorded-schedule mode.
func TestARequestTakesTheSegmentOfItsStep(t *testing.T) {
	t.Parallel()
	steps := []recordedStep{{"build", 0, 10}, {"hold", 10, 100}, {"upload", 100, 110}, {"report", 110, 115}}
	skipped := []recordedStep{{"build", 0, 10}, {"hold", 0, -1}, {"upload", 10, 20}, {"report", 20, 25}}
	run := placeRun{path: placeWorkflow, event: "merge_group", workflow: segmentWorkflow, files: segmentActions}
	in := placeInput(run, map[int64][]recordedStep{81001: steps, 81002: nil, 81003: skipped})
	seconds := func(s float64) string { return fmt.Sprintf("%d", int64(s*float64(time.Second))) }
	set := traceSet(t, in, selection.WorkloadHistorical, run,
		tracedJob{trace: "steps", job: "81001", key: "ci-ok", requests: []tracedRequest{
			{seq: 1, offset: seconds(10.2), response: "null", key: new("hold")},
			{seq: 2, offset: seconds(5), response: seconds(5.5), key: new("build")},
			{seq: 3, offset: seconds(20), response: "null", key: new("deploy")},
			{seq: 4, offset: seconds(8), response: "null", key: new("__actions_checkout")},
			{seq: 5, offset: seconds(50), response: "null"},
			{seq: 6, offset: seconds(112.5), response: "null"},
			{seq: 7, offset: seconds(5), response: "null"},
			{seq: 8, offset: seconds(10.4), response: "null"},
			{seq: 9, offset: seconds(105), response: seconds(105.5)},
		}},
		tracedJob{trace: "unread", job: "81002", key: "ci-ok", requests: []tracedRequest{{seq: 1, offset: seconds(5), response: "null"}}},
		tracedJob{trace: "skipped", job: "81003", key: "ci-ok", requests: []tracedRequest{{seq: 1, offset: seconds(15), response: "null"}}},
	)
	keyRun := placeRun{path: placeWorkflow, event: "merge_group", workflow: keyWorkflow, files: segmentActions}
	keys := traceSet(t, placeInput(keyRun, map[int64][]recordedStep{81001: steps}), selection.WorkloadHistorical, keyRun,
		tracedJob{trace: "keys", job: "81001", key: "ci-ok", requests: []tracedRequest{
			{seq: 1, offset: seconds(5), response: "null", key: new("__run")},
			{seq: 2, offset: seconds(40), response: "null", key: new("__run_2")},
			{seq: 3, offset: seconds(10.5), response: "null", key: new("__run_2")},
		}})
	trace := func(id string) capacity.BoundTrace {
		for _, s := range []capacity.TraceSet{set, keys} {
			if i := slices.IndexFunc(s.Traces, func(bt capacity.BoundTrace) bool { return bt.Job.TraceID == id }); i >= 0 && s.Traces[i].Status == capacity.TraceBound {
				return s.Traces[i]
			}
		}
		t.Fatalf("trace %s is not bound: %+v %+v", id, set.Traces, keys.Traces)
		return capacity.BoundTrace{}
	}

	for _, row := range []struct {
		name       string
		trace      string
		seq        int64
		part, says string
	}{
		{"a request with step_key hold is state-driven", "steps", 1, capacity.PartStateDriven, `"hold" names the state-driven step "hold"`},
		{"one with step_key build is intrinsic", "steps", 2, capacity.PartIntrinsic, `"build" names the intrinsic step "build"`},
		{"one whose step_key names no step is timing-incomplete", "steps", 3, capacity.PartTimingIncomplete, `"deploy" names no step`},
		{"a uses step with no id is keyed __<owner>_<repo>", "steps", 4, capacity.PartIntrinsic, `"__actions_checkout" names the intrinsic step "checkout"`},
		{"a null-key request at 50 s, inside hold, is state-driven", "steps", 5, capacity.PartStateDriven, `inside the recorded interval of "hold"`},
		{"a null-key request at 112.5 s, inside report, is state-driven", "steps", 6, capacity.PartStateDriven, `inside the recorded interval of "report"`},
		{"a null-key request at 5 s is intrinsic", "steps", 7, capacity.PartIntrinsic, "outside every state-driven step"},
		{"a null-key request at 10.4 s, within a second of hold's start, is timing-incomplete", "steps", 8, capacity.PartTimingIncomplete, `within 1s of an end of the recorded interval of "hold"`},
		{"a null-key request at 105 s, inside upload, is intrinsic", "steps", 9, capacity.PartIntrinsic, "outside every state-driven step"},
		{"a null-key request of a job whose steps were not read is timing-incomplete", "unread", 1, capacity.PartTimingIncomplete, "steps were not read"},
		{"__run naming build and an inner step of the action upload uses is intrinsic", "keys", 1, capacity.PartIntrinsic, `"__run" names the intrinsic step "build", "upload"`},
		{"__run_2 naming hold and an intrinsic inner step, 30 s inside hold, is state-driven", "keys", 2, capacity.PartStateDriven, `lies inside "hold" alone`},
		{"__run_2 at 0.5 s from hold's start is timing-incomplete", "keys", 3, capacity.PartTimingIncomplete, `within 1s of an end of "hold"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			bt := trace(row.trace)
			i := slices.IndexFunc(bt.Segments, func(s capacity.Segment) bool { return s.RequestSeq == row.seq })
			if i < 0 || bt.Segments[i].Part != row.part || !strings.Contains(bt.Segments[i].Reason, row.says) {
				t.Fatalf("request %d's segment is %+v, want %s saying %q", row.seq, bt.Segments, row.part, row.says)
			}
		})
	}

	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	sec := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	instance := func(hold time.Duration, stop *time.Time) capacity.TracedInstance {
		end := sec(10).Add(hold)
		return capacity.TracedInstance{Instance: "copy-1/ci-ok", Repository: placeRepo, RunID: 8001, RunAttempt: 1, JobID: 81001, Start: start, Stop: stop,
			Waits: []capacity.ModeledWait{{Reason: placeWorkflow + "#ci-ok#hold", Start: sec(10), End: &end}}}
	}
	played := func(t *testing.T, mode string, inst capacity.TracedInstance) capacity.TraceContribution {
		t.Helper()
		contributions, err := set.Place(mode, []capacity.TracedInstance{inst})
		if err != nil {
			t.Fatal(err)
		}
		return contributions[0]
	}
	request := func(c capacity.TraceContribution, seq int64) []capacity.PlacedRequest {
		var out []capacity.PlacedRequest
		for _, p := range c.Requests {
			if p.RequestSeq == seq {
				out = append(out, p)
			}
		}
		return out
	}
	recordedStart := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name            string
		mode            string
		inst            capacity.TracedInstance
		upload, respond time.Time
		build           time.Time
	}{
		{"with a modeled hold of 0 s, the upload plays at 15 s", "simulated_historical", instance(0, nil), sec(15), sec(15.5), sec(5)},
		{"with a modeled hold of 120 s, the upload plays at 135 s", "simulated_historical", instance(120*time.Second, nil), sec(135), sec(135.5), sec(5)},
		{"in recorded-schedule mode the upload plays at its recorded 105 s", "recorded_schedule", instance(0, nil), recordedStart.Add(105 * time.Second),
			recordedStart.Add(105500 * time.Millisecond), recordedStart.Add(5 * time.Second)},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := played(t, row.mode, row.inst)
			upload, build := request(c, 9), request(c, 2)
			if len(upload) != 1 || !upload[0].At.Equal(row.upload) || !upload[0].ResponseAt.Equal(row.respond) {
				t.Fatalf("the upload request plays as %+v, want at %s answered at %s", upload, row.upload, row.respond)
			}
			if len(build) != 1 || !build[0].At.Equal(row.build) {
				t.Fatalf("the build request plays as %+v, want at %s", build, row.build)
			}
		})
	}

	t.Run("with the 0 s hold and an effective stop at 14 s, the upload is not played", func(t *testing.T) {
		stop := sec(14)
		c := played(t, "simulated_historical", instance(0, &stop))
		if len(request(c, 9)) != 0 || c.AfterStop == 0 {
			t.Fatalf("the stopped instance plays %+v", c)
		}
	})

	t.Run("an instance that models a hold its source job skipped leaves the upload timing-incomplete", func(t *testing.T) {
		inst := instance(30*time.Second, nil)
		inst.JobID = 81003
		c := played(t, "simulated_historical", inst)
		if len(c.Requests) != 0 || c.Status != capacity.ContributionIncomplete || len(c.Reasons) != 1 || !strings.Contains(c.Reasons[0], "which its source job skipped") {
			t.Fatalf("the instance of the skipped hold contributes %+v", c)
		}
	})

	t.Run("no request is counted in both parts", func(t *testing.T) {
		c := played(t, "simulated_historical", instance(120*time.Second, nil))
		seen := map[int64]string{}
		for _, p := range c.Requests {
			if part, held := seen[p.RequestSeq]; held && part != p.Part {
				t.Fatalf("request %d plays in the %s part and the %s part", p.RequestSeq, part, p.Part)
			}
			seen[p.RequestSeq] = p.Part
		}
		// The hold's two requests play from the modeled hold; the report's request has no modeled post
		// to make it; the keyed request that names no step and the one near the hold's start are
		// named, never placed.
		if got := len(c.Requests) + c.Unplaced + c.Ungenerated; got != 9 || c.Unplaced != 2 || c.Ungenerated != 1 || seen[1] != capacity.PartStateDriven ||
			seen[5] != capacity.PartStateDriven || seen[2] != capacity.PartIntrinsic || seen[4] != capacity.PartIntrinsic {
			t.Fatalf("the trace's 9 requests play as %d placed, %d unplaced and %d not generated: %+v", len(c.Requests), c.Unplaced, c.Ungenerated, c)
		}
	})
}

// incrementalPlay drives the actual run and its boundary, retaining only these small test runs'
// events. All expected request instants and counters below are worked out independently.
func incrementalPlay(t *testing.T, mode sim.CapacityMode, from, end time.Time, model sim.JobModel, arrivals ...sim.CapacityArrival) (*sim.EventLog, *jobs.Played, *sim.CapacityReport) {
	t.Helper()
	if len(arrivals) == 0 {
		// Capacity requires a population. This entry is outside the half-open run so the
		// independent-trigger and recorded-play rows start no unrelated queue work.
		arrivals = []sim.CapacityArrival{{ID: "outside-window", Repo: placeRepo, PullRequest: 5, Head: "h5", ReadyAt: end}}
	}
	params := window.QueueParams{MaxEntriesToBuild: 5, MaxEntriesToMerge: 1, MinEntriesToMerge: 1, CheckResponseTimeoutMinutes: 240}
	w := window.Window{Format: window.Format, Project: "ACME", From: from, To: end, TickInterval: window.Duration(time.Minute),
		Issues: map[string]*window.Issue{}, Repositories: map[string]*window.Repository{placeRepo: {
			BaseBranch: "main", BaseCommits: []window.BaseCommit{{SHA: strings.Repeat("b", 40), At: from.Add(-time.Hour), PathSet: -1}},
			QueueSettings: []window.QueueSettings{{From: from.Add(-time.Hour), Params: &params, Source: "history"}},
			PullRequests: []window.PullRequest{
				{Number: 5, Base: "main", State: "open", Heads: []window.PRHead{{SHA: "h5", At: from.Add(-time.Hour), PathSet: -1}}},
				{Number: 6, Base: "main", State: "open", Heads: []window.PRHead{{SHA: "h6", At: from.Add(-time.Hour), PathSet: -1}}},
			},
		}}}
	log, played := &sim.EventLog{}, jobs.NewPlayed(map[string]bool{placeRepo: true})
	got, err := sim.Run(w, sim.Options{Admission: "main", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: mode, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted, Conflicts: &sim.ConflictModel{Stretches: 10},
			Jobs: model, Events: []sim.EventSink{log, played}}})
	if err != nil {
		t.Fatal(err)
	}
	return log, played, got.Capacity
}

func incrementalJob(workflow, key string) jobs.Job {
	return jobs.Job{JobSelection: selection.JobSelection{Key: key, Name: key, Workflow: workflow, Revision: placeRevision, Status: selection.JobSelected}}
}

func incrementalTemplate(cfg *jobs.Config, plan jobs.Run, name string, id int64, work time.Duration, steps []capacity.TemplateStep, outcome string) {
	cfg.Durations.(jobs.RecordedDurations)[capacity.TemplateKey{Repository: placeRepo, Workflow: plan.Workflow, Event: plan.Event, Revision: placeRevision, Name: name}] =
		[]capacity.JobTemplate{{RunID: 8001, RunAttempt: 1, JobID: id, Name: name, Intrinsic: work, Steps: steps, Labels: []string{"ubuntu-24.04"}}}
	counts := capacity.JobOutcomes{}
	switch outcome {
	case "failure":
		counts.Failure = 1
	case "cancelled":
		counts.IndependentCancels = 1
	default:
		counts.Success = 1
	}
	cfg.Outcomes.(jobs.FittedOutcomes)[[3]string{placeRepo, plan.Workflow, name}] = counts
}

func incrementalConfig(set *capacity.TraceSet, plan jobs.Run) jobs.Config {
	return jobs.Config{Mode: sim.ModeSimulatedHistorical, Traces: set,
		Pools:     []jobs.Pool{{PoolDeclaration: capacity.PoolDeclaration{PoolID: "controlled", Capacity: 8, Labels: []string{"ubuntu-24.04"}, Repositories: []string{placeRepo}}}},
		Runs:      func(sim.JobGroup) ([]jobs.Run, error) { return []jobs.Run{plan}, nil },
		Durations: jobs.RecordedDurations{}, Outcomes: jobs.FittedOutcomes{}}
}

func incrementalContribution(t *testing.T, contributions []capacity.TraceContribution, trace string) capacity.TraceContribution {
	t.Helper()
	for _, c := range contributions {
		if c.TraceID == trace {
			return c
		}
	}
	t.Fatalf("no contribution for %s: %+v", trace, contributions)
	return capacity.TraceContribution{}
}

func incrementalStarts(t *testing.T, log *sim.EventLog, trace, copyID string, want map[int64]time.Time) {
	t.Helper()
	count := 0
	for _, ev := range log.Events {
		if ev.Kind != sim.EventRequestStarted || ev.Request.TraceID != trace || copyID != "" && ev.Copy != copyID {
			continue
		}
		count++
		at, held := want[ev.Request.RequestSeq]
		if !held || !ev.At.Equal(at) {
			t.Errorf("request %d at %s, want %s (expected=%t)", ev.Request.RequestSeq, ev.At, at, held)
		}
	}
	if count != len(want) {
		t.Errorf("%s emitted %d requests, want %d", trace, count, len(want))
	}
}

func incrementalBoundary(t *testing.T, log *sim.EventLog) *sim.BoundaryRecord {
	t.Helper()
	var boundary *sim.BoundaryRecord
	for _, ev := range log.Events {
		if ev.Kind == sim.EventBoundarySnapshot {
			if boundary != nil {
				t.Fatal("more than one boundary snapshot")
			}
			boundary = ev.Boundary
		}
	}
	if boundary == nil {
		t.Fatal("no boundary snapshot")
	}
	return boundary
}

func TestIncrementalRequestPlacementMatchesRecordedSemantics(t *testing.T) {
	t.Parallel()
	start := at(t, "11:00:00")
	sec := func(n float64) time.Time { return start.Add(time.Duration(n * float64(time.Second))) }
	arrivals := []sim.CapacityArrival{
		{ID: "first", Repo: placeRepo, PullRequest: 5, Head: "h5", ReadyAt: start},
		{ID: "second", Repo: placeRepo, PullRequest: 6, Head: "h6", ReadyAt: start},
	}
	frontModel := func(t *testing.T, skipped, cancel bool) (*jobs.Model, string) {
		t.Helper()
		run := placeRun{path: placeWorkflow, event: "merge_group", workflow: segmentWorkflow, files: segmentActions}
		holdTo, uploadFrom := float64(100), float64(100)
		if skipped {
			holdTo, uploadFrom = -1, 10
		}
		in := placeInput(run, map[int64][]recordedStep{81001: {{"build", 0, 10}, {"hold", 10, holdTo}, {"upload", uploadFrom, uploadFrom + 10}}})
		reqs := []tracedRequest{{seq: 1, offset: "5000000000", response: "5500000000", key: new("build")}}
		if skipped {
			reqs = append(reqs, tracedRequest{seq: 2, offset: "15000000000", response: "null", key: new("__run")})
		} else {
			reqs = append(reqs,
				tracedRequest{seq: 2, offset: "10400000000", response: "10500000000", key: new("hold")},
				tracedRequest{seq: 3, offset: "30000000000", response: "null", key: new("hold")},
				tracedRequest{seq: 4, offset: "105000000000", response: "105500000000", key: new("__run")},
				tracedRequest{seq: 5, offset: "106000000000", response: "null", key: new("__run")})
		}
		set := traceSet(t, in, selection.WorkloadHistorical, run, tracedJob{trace: "front", job: "81001", key: "ci-ok", requests: reqs})
		verdict := incrementalJob(placeWorkflow, "ci-ok")
		verdict.WaitStep, verdict.Needs = "hold", []string{"build"}
		plan := jobs.Run{Workflow: placeWorkflow, Revision: placeRevision, RevisionStatus: selection.Exact, Event: "merge_group",
			Jobs: []jobs.Job{incrementalJob(placeWorkflow, "build"), verdict}}
		blocker := jobs.Run{Workflow: ".github/workflows/blocker.yaml", Revision: placeRevision, RevisionStatus: selection.Exact, Event: "merge_group",
			Jobs: []jobs.Job{incrementalJob(".github/workflows/blocker.yaml", "blocker")}}
		cfg := incrementalConfig(&set, plan)
		incrementalTemplate(&cfg, plan, "build", 81002, 0, nil, "failure")
		incrementalTemplate(&cfg, plan, "ci-ok", 81001, 20*time.Second, []capacity.TemplateStep{{Name: "hold", From: 10 * time.Second, To: 10 * time.Second}}, "success")
		incrementalTemplate(&cfg, blocker, "blocker", 81999, time.Hour, nil, "success")
		if cancel {
			plan.Concurrency = &selection.Group{Group: "front-hold", CancelInProgress: true}
			newer := plan
			newer.Jobs = nil
			cfg.Triggered = []jobs.Trigger{{At: sec(30), Repo: placeRepo, ID: "newer", Runs: []jobs.Run{newer}}}
			cfg.Cancellation = &capacity.CancellationPolicy{
				Revisions: []capacity.RevisionActs{{Repository: placeRepo, Revision: placeRevision, Acts: []capacity.ActPresence{{Act: capacity.ActConcurrency}}}},
				Acts:      []capacity.CancelActPolicy{{Act: capacity.ActConcurrency, Timing: capacity.TimingMeasured, Observations: []capacity.StopObservation{{DelaySeconds: 5}}}},
			}
		}
		cfg.Runs = func(g sim.JobGroup) ([]jobs.Run, error) {
			if g.Copy == "first" {
				return []jobs.Run{blocker}, nil
			}
			return []jobs.Run{plan}, nil
		}
		model, err := jobs.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return model, "front"
	}

	t.Run("skipped source hold preserves the intrinsic request before planned begin", func(t *testing.T) {
		model, trace := frontModel(t, true, false)
		log, played, _ := incrementalPlay(t, sim.ModeSimulatedHistorical, start, sec(60), model, arrivals...)
		if model.Err() != nil {
			t.Fatal(model.Err())
		}
		incrementalStarts(t, log, trace, "second", map[int64]time.Time{1: sec(15)})
		c := incrementalContribution(t, model.Contributions(played.EmittedRequests()), trace)
		if len(c.Requests) != 1 || c.Unplaced != 1 || c.Status != capacity.ContributionIncomplete {
			t.Fatalf("skipped source hold contribution: %+v", c)
		}
	})

	t.Run("concurrency cancellation closes the wait without extending its stop", func(t *testing.T) {
		model, trace := frontModel(t, false, true)
		log, played, _ := incrementalPlay(t, sim.ModeSimulatedHistorical, start, sec(60), model, arrivals...)
		incrementalStarts(t, log, trace, "second", map[int64]time.Time{1: sec(15), 2: sec(20.4), 4: sec(35)})
		c := incrementalContribution(t, model.Contributions(played.EmittedRequests()), trace)
		if len(c.Requests) != 3 || c.AfterStop != 1 || c.Ungenerated != 1 || c.Unreached != 0 {
			t.Fatalf("cancelled front hold contribution: %+v", c)
		}
		closed, ended, response := false, false, false
		for _, ev := range log.Events {
			if ev.Copy != "second" {
				continue
			}
			if ev.Kind == sim.EventJobWaitChanged && !ev.Wait.Waiting && ev.At.Equal(sec(30)) {
				closed = true
			}
			if ev.Kind == sim.EventJobEnded && ev.Job.Source.JobID == 81001 && ev.At.Equal(sec(35)) && ev.Job.SlotReleased {
				ended = true
			}
			if ev.Kind == sim.EventResponseReceived && ev.Request.RequestSeq == 4 && ev.At.Equal(sec(35.5)) {
				response = true
			}
		}
		if !closed || !ended || !response {
			t.Fatalf("wait closed at cancellation=%t, slot released at effective stop=%t, response after stop=%t", closed, ended, response)
		}
	})

	t.Run("approval timeout releases post-wait intrinsic requests at but not after stop", func(t *testing.T) {
		const path = ".github/workflows/large-pr-lanes.yaml"
		run := placeRun{path: path, event: "pull_request_review", workflow: "on: pull_request_review\njobs:\n  ci-ok:\n    runs-on: ubuntu-24.04\n    steps:\n      - id: build\n        name: build\n        run: echo build\n      - id: hold\n        name: hold\n        run: .github/scripts/large-pr-lanes.sh hold\n      - id: upload\n        name: upload\n        run: echo upload\n"}
		in := placeInput(run, map[int64][]recordedStep{81001: {{"build", 0, 10}, {"hold", 10, 100}, {"upload", 100, 110}}})
		set := traceSet(t, in, selection.WorkloadHistorical, run, tracedJob{trace: "timeout", job: "81001", key: "ci-ok", requests: []tracedRequest{
			{seq: 1, offset: "100000000000", response: "102000000000", key: new("upload")},
			{seq: 2, offset: "101000000000", response: "null", key: new("upload")},
		}})
		hold := incrementalJob(path, "ci-ok")
		hold.WaitStep = "hold"
		build := incrementalJob(placeWorkflow, "approval/build")
		build.Name = "approval / build"
		verdict := incrementalJob(placeWorkflow, "approval/ci-ok")
		verdict.Name, verdict.Needs = "approval / ci-ok", []string{"approval/build"}
		plan := jobs.Run{Workflow: path, Event: run.event, Revision: placeRevision, RevisionStatus: selection.Exact, Jobs: []jobs.Job{build, verdict, hold}}
		cfg := incrementalConfig(&set, plan)
		cfg.Runs = func(sim.JobGroup) ([]jobs.Run, error) { return nil, nil }
		cfg.Triggered = []jobs.Trigger{{At: start, Repo: placeRepo, ID: "approval", Runs: []jobs.Run{plan}}}
		incrementalTemplate(&cfg, plan, hold.Name, 81001, 20*time.Second, []capacity.TemplateStep{{Name: "hold", From: 10 * time.Second, To: 10 * time.Second}}, "success")
		incrementalTemplate(&cfg, plan, build.Name, 81002, 4*time.Hour, nil, "success")
		incrementalTemplate(&cfg, plan, verdict.Name, 81003, time.Second, nil, "success")
		model, err := jobs.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		log, played, _ := incrementalPlay(t, sim.ModeSimulatedHistorical, start, sec(10804), model)
		incrementalStarts(t, log, "timeout", "", map[int64]time.Time{1: sec(10800)})
		c := incrementalContribution(t, model.Contributions(played.EmittedRequests()), "timeout")
		if c.AfterStop != 1 || len(c.Requests) != 1 || c.Requests[0].ResponseAt == nil || !c.Requests[0].ResponseAt.Equal(sec(10802)) {
			t.Fatalf("timeout contribution: %+v", c)
		}
		released := false
		for _, ev := range log.Events {
			if ev.Kind == sim.EventJobEnded && ev.Job.Source != nil && ev.Job.Source.JobID == 81001 {
				released = ev.At.Equal(sec(10800)) && ev.Job.SlotReleased && ev.Job.Outcome == "cancelled" && ev.Job.CancelClass == "independent"
			}
		}
		if !released {
			t.Fatal("approval timeout did not release its slot at 180 minutes with its own cancelled outcome")
		}
	})

	plain := placeRun{path: ".github/workflows/plain.yaml", event: "push", workflow: "on: push\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - id: build\n        name: build\n        run: echo build\n"}
	t.Run("independent cancellation and scheduled request run-out", func(t *testing.T) {
		in := placeInput(plain, map[int64][]recordedStep{81001: {{"build", 0, 100}}})
		in.Repositories[placeRepo].TracedJobs[8001][0].Name = "build"
		set := traceSet(t, in, selection.WorkloadHistorical, plain, tracedJob{trace: "plain", job: "81001", key: "build", requests: []tracedRequest{
			{seq: 1, offset: "5000000000", response: "25000000000", key: new("build")},
			{seq: 2, offset: "10000000000", response: "11000000000", key: new("build")},
			{seq: 3, offset: "11000000000", response: "null", key: new("build")},
		}})
		for _, row := range []struct {
			name, outcome        string
			duration, end        time.Duration
			afterStop, unreached int
		}{
			{"independent cancel includes the stop and retains later responses", "cancelled", 10 * time.Second, 30 * time.Second, 1, 0},
			{"exact End and later starts are unreached, with an emitted request open", "success", 100 * time.Second, 10 * time.Second, 0, 2},
		} {
			t.Run(row.name, func(t *testing.T) {
				plan := jobs.Run{Workflow: plain.path, Event: plain.event, Revision: placeRevision, RevisionStatus: selection.Exact,
					Jobs: []jobs.Job{incrementalJob(plain.path, "build")}}
				cfg := incrementalConfig(&set, plan)
				cfg.Triggered = []jobs.Trigger{{At: start, Repo: placeRepo, ID: "plain", Runs: []jobs.Run{plan}}}
				incrementalTemplate(&cfg, plan, "build", 81001, row.duration, nil, row.outcome)
				model, err := jobs.New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				log, played, _ := incrementalPlay(t, sim.ModeSimulatedHistorical, start, start.Add(row.end), model)
				want := map[int64]time.Time{1: sec(5)}
				if row.afterStop > 0 {
					want[2] = sec(10)
				}
				incrementalStarts(t, log, "plain", "", want)
				all := model.Contributions(played.EmittedRequests())
				c := incrementalContribution(t, all, "plain")
				if c.AfterStop != row.afterStop || c.Unreached != row.unreached || c.Unplaced != 0 || c.Ungenerated != 0 {
					t.Fatalf("request accounting: %+v", c)
				}
				a, err := capacity.Account(capacity.AccountingInputs{Mode: string(sim.ModeSimulatedHistorical), From: start, End: start.Add(row.end), Contributions: all})
				if err != nil || len(a.Budgets) != 1 || a.Budgets[0].RawRequests != int64(len(want)) || a.Budgets[0].RollingPeak.Units != int64(len(want)) {
					t.Fatalf("in-window API count/peak: %+v, error %v", a, err)
				}
				boundary := incrementalBoundary(t, log)
				if row.unreached > 0 {
					if boundary == nil || len(boundary.Requests) != 1 || boundary.Requests[0].RequestSeq != 1 ||
						!boundary.Requests[0].StartedAt.Equal(sec(5)) || !boundary.Requests[0].ResponseAt.Equal(sec(25)) {
						t.Fatalf("run-out boundary: %+v", boundary)
					}
				} else {
					if boundary == nil || len(boundary.Requests) != 0 || c.Requests[0].ResponseAt == nil || !c.Requests[0].ResponseAt.Equal(sec(25)) {
						t.Fatalf("completed post-stop response: contribution %+v, boundary %+v", c, boundary)
					}
				}
			})
		}
	})

	t.Run("recorded overlap filters irrelevant reruns and never invents carry-in starts", func(t *testing.T) {
		in := placeInput(plain, map[int64][]recordedStep{81001: {{"build", 0, 120}}})
		r := in.Repositories[placeRepo]
		job := &r.TracedJobs[8001][0]
		job.Name, job.Attempt, job.Created = "build", 2, new(*job.Started)
		job.Completed = new(job.Started.Add(120 * time.Second))
		recordedStart := *job.Started
		from, end := recordedStart.Add(10*time.Second), recordedStart.Add(70*time.Second)
		old := *job
		old.ID, old.Attempt, old.Started, old.Created, old.Completed = 81000, 1, new(recordedStart.Add(-time.Minute)), new(recordedStart.Add(-time.Minute)), new(recordedStart.Add(-time.Second))
		future, later := *job, *job
		future.ID, future.Attempt, future.Started, future.Created, future.Completed = 81002, 3, &end, &end, new(end.Add(time.Minute))
		later.ID, later.Attempt, later.Started, later.Created, later.Completed = 81003, 3, new(end.Add(time.Second)), new(end.Add(time.Second)), new(end.Add(time.Minute))
		r.TracedJobs[8001] = []raw.Job{old, *job, future, later}
		r.TracedRuns[0].Attempt, r.TracedRuns[0].Started = 3, end
		set := traceSet(t, in, selection.WorkloadHistorical, plain, tracedJob{trace: "recorded", job: "81001", key: "build", attempt: 2, requests: []tracedRequest{
			{seq: 1, offset: "5000000000", response: "12000000000", key: new("build")},
			{seq: 2, offset: "15000000000", response: "16000000000", key: new("build")},
			{seq: 3, offset: "20000000000", response: "null", key: new("build")},
			{seq: 4, offset: "70000000000", response: "71000000000", key: new("build")},
			{seq: 5, offset: "80000000000", response: "null", key: new("build")},
			{seq: 6, offset: "1000000000", response: "null", key: new("build")},
		}})
		play := capacity.RecordedPlay{Runs: []capacity.RecordedRun{{Repository: placeRepo, Run: r.TracedRuns[0], Jobs: r.TracedJobs[8001],
			Provenance: &in.Selection[placeRepo].Provenance[0]}}}
		model := jobs.NewRecorded(play).WithWindow(from, end).WithRequests(&set, nil, nil, "")
		log, played, _ := incrementalPlay(t, sim.ModeRecordedSchedule, from, end, model)
		incrementalStarts(t, log, "recorded", "", map[int64]time.Time{2: recordedStart.Add(15 * time.Second), 3: recordedStart.Add(20 * time.Second)})
		cs := model.Contributions(played.EmittedRequests())
		if len(cs) != 1 || cs[0].Status != capacity.ContributionComplete || len(cs[0].Requests) != 2 || cs[0].Unreached != 2 {
			t.Fatalf("irrelevant jobs leaked gaps or run-out requests disappeared: %+v", cs)
		}
		response := false
		for _, ev := range log.Events {
			if ev.Kind == sim.EventResponseReceived && ev.Request.RequestSeq == 1 {
				response = ev.At.Equal(recordedStart.Add(12*time.Second)) && ev.Provenance == sim.ProvenanceRecorded && ev.Cause == nil && ev.Source != ""
			}
		}
		boundary := incrementalBoundary(t, log)
		if !response || boundary == nil || len(boundary.Requests) != 1 || boundary.Requests[0].RequestSeq != 3 {
			t.Fatalf("carry-in response=%t, boundary must contain only emitted request 3: %+v", response, boundary)
		}
		a, err := capacity.Account(capacity.AccountingInputs{Mode: string(sim.ModeRecordedSchedule), From: from, End: end, Contributions: cs})
		if err != nil || len(a.Budgets) != 1 || a.Budgets[0].RawRequests != 2 {
			t.Fatalf("recorded in-window accounting: %+v, %v", a, err)
		}
	})

	t.Run("positive check-post offset reports its actual negative placement delta", func(t *testing.T) {
		run := placeRun{path: placeWorkflow, event: "merge_group", files: segmentActions,
			workflow: "on: merge_group\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - id: build\n        name: build\n        run: echo build\n      - name: report\n        uses: ./.github/actions/ci-ok-report\n"}
		in := placeInput(run, map[int64][]recordedStep{81001: {{"build", 0, 10}, {"report", 10, 15}}})
		in.Repositories[placeRepo].TracedJobs[8001][0].Name = "build"
		set := traceSet(t, in, selection.WorkloadHistorical, run, tracedJob{trace: "post", job: "81001", key: "build", requests: []tracedRequest{
			{seq: 1, offset: "11000000000", response: "11500000000", key: new("post")},
		}})
		job := incrementalJob(placeWorkflow, "build")
		job.EarlyPost = &jobs.EarlyPost{Context: "ci-ok", Step: "report"}
		plan := jobs.Run{Workflow: placeWorkflow, Event: run.event, Revision: placeRevision, RevisionStatus: selection.Exact, Jobs: []jobs.Job{job}}
		cfg := incrementalConfig(&set, plan)
		incrementalTemplate(&cfg, plan, "build", 81001, 20*time.Second, []capacity.TemplateStep{{Name: "report", From: 10 * time.Second, To: 10 * time.Second}}, "failure")
		model, err := jobs.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		log, played, report := incrementalPlay(t, sim.ModeSimulatedHistorical, start, sec(60), model, arrivals[0])
		incrementalStarts(t, log, "post", "", map[int64]time.Time{})
		c := incrementalContribution(t, model.Contributions(played.EmittedRequests()), "post")
		reasons := strings.Join(report.Incomplete, "; ")
		if c.Unplaced != 1 || !strings.Contains(reasons, "placed-minus-cause delta -4000000000 ns") ||
			!strings.Contains(reasons, "raw offset 11000000000 ns") || *set.Traces[0].Job.Requests[0].OffsetNS != 11000000000 {
			t.Fatalf("causal-time accounting: %+v, diagnostics %s", c, reasons)
		}
	})

	t.Run("a response before its request stays explicitly unrepresentable", func(t *testing.T) {
		in := placeInput(plain, map[int64][]recordedStep{81001: {{"build", 0, 100}}})
		in.Repositories[placeRepo].TracedJobs[8001][0].Name = "build"
		set := traceSet(t, in, selection.WorkloadHistorical, plain, tracedJob{trace: "early-response", job: "81001", key: "build", requests: []tracedRequest{
			{seq: 1, offset: "5000000000", response: "4000000000", key: new("build")},
		}})
		for _, mode := range []sim.CapacityMode{sim.ModeSimulatedHistorical, sim.ModeRecordedSchedule} {
			t.Run(string(mode), func(t *testing.T) {
				from, end := start, sec(10)
				var model sim.JobModel
				var contributions func(map[string][]capacity.PlacedRequest) []capacity.TraceContribution
				if mode == sim.ModeRecordedSchedule {
					job := in.Repositories[placeRepo].TracedJobs[8001][0]
					job.Created, job.Completed = job.Started, new(job.Started.Add(time.Minute))
					from, end = *job.Started, job.Started.Add(10*time.Second)
					recorded := jobs.NewRecorded(capacity.RecordedPlay{Runs: []capacity.RecordedRun{{Repository: placeRepo,
						Run: in.Repositories[placeRepo].TracedRuns[0], Jobs: []raw.Job{job}}}}).WithWindow(from, end).WithRequests(&set, nil, nil, "")
					model, contributions = recorded, recorded.Contributions
				} else {
					plan := jobs.Run{Workflow: plain.path, Event: plain.event, Revision: placeRevision, RevisionStatus: selection.Exact, Jobs: []jobs.Job{incrementalJob(plain.path, "build")}}
					cfg := incrementalConfig(&set, plan)
					cfg.Triggered = []jobs.Trigger{{At: start, Repo: placeRepo, ID: "plain", Runs: []jobs.Run{plan}}}
					incrementalTemplate(&cfg, plan, "build", 81001, time.Minute, nil, "success")
					simulated, err := jobs.New(cfg)
					if err != nil {
						t.Fatal(err)
					}
					model, contributions = simulated, simulated.Contributions
				}
				log, played, report := incrementalPlay(t, mode, from, end, model)
				incrementalStarts(t, log, "early-response", "", map[int64]time.Time{1: from.Add(5 * time.Second)})
				for _, ev := range log.Events {
					if ev.Kind == sim.EventResponseReceived {
						t.Errorf("invented/reordered response: %+v", ev)
					}
				}
				c := incrementalContribution(t, contributions(played.EmittedRequests()), "early-response")
				boundary := incrementalBoundary(t, log)
				if c.UnplacedResponses != 1 || c.Unplaced != 0 || c.Status != capacity.ContributionIncomplete ||
					len(c.Requests) != 1 || c.Requests[0].Request.ResponseOffsetNS == nil || *c.Requests[0].Request.ResponseOffsetNS != 4000000000 ||
					!strings.Contains(strings.Join(report.Incomplete, "; "), "response-minus-request delta -1000000000 ns") ||
					boundary == nil || len(boundary.Requests) != 1 || !boundary.Requests[0].ResponseAt.IsZero() {
					t.Fatalf("unrepresentable response: %+v, boundary %+v, diagnostics %v", c, boundary, report.Incomplete)
				}
			})
		}
	})
}
