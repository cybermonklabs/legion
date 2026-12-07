package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** policyFixtureInput reads the captured actor runs, jobs, log extracts and check-run annotations, and oh-my-pi's run and jobs
//ci:reads .github/workflows/*.yaml the candidate row holds the head's ci.yaml and merge-group-removed.yaml as a candidate revision's workflows

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The policy fixtures (testdata/policies/CAPTURED.md) are shape fixtures of 2026-12-06 and
// 2026-12-07, outside the scored week of 2026-11-22 to 2026-11-29: they hold the policies to real
// actors, targets, refusals and stops, and are no fit of that week's delays.
const (
	policyFixtures  = "testdata/policies"
	fixtureProducer = "fixture"
	legionRepo      = "cybermonklabs/legion"
	ohMyPiRepo      = "cybermonklabs/oh-my-pi"
)

var updatePolicies = flag.Bool("update-policies", false, "rewrite testdata/policies' capacity input and expected policies from the captured files")

// capturedJobs is every job of every page a captured jobs listing holds, read with raw.ParseJobs.
func capturedJobs(t *testing.T, path string) []raw.Job {
	t.Helper()
	jobs := []raw.Job{}
	for _, page := range readJSONPages(t, path) {
		_, more, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		jobs = append(jobs, more...)
	}
	return jobs
}

// extractedCancelLog is what the collector keeps of an actor job's log, from the captured extract of
// it: the extract's lines at their own numbers among lines of no cancel shape stand for the whole
// log, which is not held, and the record names the whole log's original digest. replace puts other
// text at the numbered lines, for a controlled row.
func extractedCancelLog(t *testing.T, run raw.Run, jobs []raw.Job, jobID int64, replace map[int]string) raw.CancelLog {
	t.Helper()
	var e struct {
		CapturedAt time.Time `json:"captured_at"`
		Digest     string    `json:"original_sha256"`
		LineCount  int       `json:"original_line_count"`
		Lines      []struct {
			Number int    `json:"line_number"`
			Text   string `json:"text"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(capturedCapacity(t, fmt.Sprintf("cancel-log-%d.json", jobID)), &e); err != nil {
		t.Fatal(err)
	}
	lines := make([]string, e.LineCount)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d of the log, of no cancel shape", i+1)
	}
	for _, line := range e.Lines {
		lines[line.Number-1] = line.Text
	}
	for number, text := range replace {
		lines[number-1] = text
	}
	i := slices.IndexFunc(jobs, func(job raw.Job) bool { return job.ID == jobID })
	if i < 0 {
		t.Fatalf("run %d holds no job %d", run.ID, jobID)
	}
	act, actor := raw.CancelActOf(run, jobs[i])
	if !actor {
		t.Fatalf("job %d makes no act", jobID)
	}
	log, err := raw.FilterCancelLog(jobs[i], act, e.CapturedAt, strings.NewReader(strings.Join(lines, "\n")+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	log.Digest = e.Digest
	if err := log.Validate(); err != nil {
		t.Fatal(err)
	}
	return log
}

// policyFixtureInput is the capacity input the captured files make, through BuildInputs: the four
// actor runs and the four target runs of testdata/policies with every page of their jobs, the four
// actor job log extracts, the three check runs' annotations, and oh-my-pi's run and jobs as
// occupancy, over 2026-12-06 to 2026-12-08. It is assembled from captures, not collected: its source
// and window digests and its producer revision are placeholders.
func policyFixtureInput(t *testing.T) Inputs {
	t.Helper()
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	end := from.Add(48 * time.Hour)
	readAt := time.Date(2026, 12, 7, 2, 41, 24, 0, time.UTC)
	captured := filepath.Join("..", "raw", "testdata", "captured", "github")
	add := func(r *raw.CapacityRepository, runPath, jobsPath string) raw.Run {
		body, err := os.ReadFile(runPath)
		if err != nil {
			t.Fatal(err)
		}
		run, err := raw.ParseRun(body)
		if err != nil {
			t.Fatalf("%s: %v", runPath, err)
		}
		r.Runs, r.Jobs[run.ID] = append(r.Runs, run), capturedJobs(t, jobsPath)
		return run
	}
	legion := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: legionRepo, From: from, End: end, ReadAt: readAt},
		Jobs: map[int64][]raw.Job{}, CancelLogs: map[int64]raw.CancelLog{}, CancelDiagnostics: map[int64]raw.CancelDiagnostics{}}
	actors := map[int64]raw.Run{}
	for _, id := range []string{"47708986669", "47708988246", "47710288684", "47726720661"} {
		run := add(legion, filepath.Join(captured, "run-"+id+".json"), filepath.Join(captured, "jobs-actor-"+id+".json"))
		actors[run.ID] = run
	}
	for _, id := range []string{"47707008048", "47725733999", "47726702534", "47727699719"} {
		add(legion, filepath.Join(policyFixtures, "run-"+id+".json"), filepath.Join(policyFixtures, "jobs-"+id+".json"))
	}
	for run, job := range map[int64]int64{47708988246: 146269995458, 47708986669: 146269988295, 47726720661: 146326592723, 47710288684: 146274141799} {
		legion.CancelLogs[job] = extractedCancelLog(t, actors[run], legion.Jobs[run], job, nil)
	}
	for checkRun, at := range map[int64]time.Time{
		146265029866: time.Date(2026, 12, 7, 2, 38, 59, 0, time.UTC),
		146324367019: time.Date(2026, 12, 7, 2, 38, 59, 0, time.UTC),
		146327568936: time.Date(2026, 12, 7, 2, 38, 58, 0, time.UTC),
	} {
		var job raw.Job
		for _, jobs := range legion.Jobs {
			for _, candidate := range jobs {
				if id, linked := candidate.CheckRunID(); linked && id == checkRun {
					job = candidate
				}
			}
		}
		page := bytes.TrimSuffix(capturedCapacity(t, fmt.Sprintf("annotations-%d.json", checkRun)), []byte("\n"))
		d, err := raw.FilterCancelAnnotations(job, checkRun, at, []json.RawMessage{page})
		if err != nil {
			t.Fatal(err)
		}
		legion.CancelDiagnostics[job.RunID] = d
	}
	ohMyPi := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: ohMyPiRepo, From: from, End: end, ReadAt: readAt, OccupancyOnly: true},
		Jobs: map[int64][]raw.Job{}}
	add(ohMyPi, filepath.Join(captured, "run-oh-my-pi-47613889484.json"), filepath.Join(captured, "jobs-oh-my-pi-47613889484.json"))
	facts := raw.CapacityFacts{Manifest: raw.RawManifest{Project: "ACME", From: from, To: end, Collector: strings.Repeat("c", 40),
		OccupancyRepositories: []raw.OccupancyRepository{{Repository: ohMyPiRepo, From: from, End: end}}},
		SourceDigest: strings.Repeat("a", 64), Repositories: map[string]*raw.CapacityRepository{legionRepo: legion, ohMyPiRepo: ohMyPi}}
	in, err := BuildInputs(facts, window.Window{Format: window.Format, Project: "ACME", From: from, To: end}, strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// fixturePolicyInput is testdata/policies/capacity-input.json.gz, the fixture capacity input
// `capacity policies` reads, with its digest; it is policyFixtureInput's reading exactly, and
// -update-policies writes it from there.
func fixturePolicyInput(t *testing.T) (Inputs, string) {
	t.Helper()
	in := policyFixtureInput(t)
	path := filepath.Join(policyFixtures, "capacity-input.json.gz")
	if *updatePolicies {
		if _, _, err := WriteInputs(path, in); err != nil {
			t.Fatal(err)
		}
	}
	read, digest, err := ReadInputs(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read, in) {
		t.Fatal("testdata/policies/capacity-input.json.gz is not what the captured files make: run with -update-policies and review the diff")
	}
	return read, digest
}

// checkExpected writes a policy with write and holds it to the checked-in expected output name,
// byte for byte; -update-policies writes the expected output first.
func checkExpected(t *testing.T, name string, write func(path string) (string, int64, error)) {
	t.Helper()
	expected := filepath.Join(policyFixtures, name)
	if *updatePolicies {
		if _, _, err := write(expected); err != nil {
			t.Fatal(err)
		}
	}
	written := filepath.Join(t.TempDir(), name)
	if _, _, err := write(written); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(expected)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the %s written from the fixture differs from the checked-in expected output", name)
	}
}

// acceptedSecondRemoval is the fixture with a controlled change: the removal act whose call GitHub
// refused with 409 (job 146269988295) instead logs `cancelled 47707008048`, so two accepted acts
// name run 47707008048, the started act's and this one.
func acceptedSecondRemoval(t *testing.T) Inputs {
	t.Helper()
	in := policyFixtureInput(t)
	r := in.Repositories[legionRepo]
	actor := slices.IndexFunc(r.Runs, func(run raw.Run) bool { return run.ID == 47708986669 })
	r.CancelLogs[146269988295] = extractedCancelLog(t, r.Runs[actor], r.Jobs[47708986669], 146269988295, map[int]string{
		264: "2026-12-06T22:16:22.3747848Z cancelled 47707008048",
		265: "line 265 of the log, of no cancel shape",
	})
	return in
}

// capturedListings is testdata/policies/workflow-listings.json: `.github/workflows/` of
// cybermonklabs/legion at 61a03d6b, the parent of 2f88cf67 (#6266), and at 2f88cf67, as `git
// ls-tree` listed them (CAPTURED.md), read strictly.
func capturedListings(t *testing.T) []selection.WorkflowListing {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(policyFixtures, "workflow-listings.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var listings []selection.WorkflowListing
	if err := decoder.Decode(&listings); err != nil {
		t.Fatal(err)
	}
	for _, listing := range listings {
		if err := listing.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	// The file lists them in commit order; selection facts hold them in revision order.
	slices.SortFunc(listings, func(a, b selection.WorkflowListing) int { return strings.Compare(a.Revision, b.Revision) })
	return listings
}

// provenRevision is the controlled revision provenConcurrencyInput proves every run at.
const provenRevision = "5781578157815781578157815781578157815781"

// provenConcurrencyInput is the fixture with controlled selection facts: every run of
// cybermonklabs/legion proven exact at provenRevision, whose ci.yaml and merge-group-removed.yaml are
// the head's. It stands for the proof `capacity inputs` writes with a clone, which the captured runs
// lack: their own revisions and files are not held. Each run's concurrency group is then evaluated
// from its own workflow.
func provenConcurrencyInput(t *testing.T) Inputs {
	t.Helper()
	in := policyFixtureInput(t)
	r := in.Repositories[legionRepo]
	for _, path := range []string{".github/workflows/ci.yaml", ".github/workflows/merge-group-removed.yaml"} {
		data, err := os.ReadFile(filepath.Join(inventoryRoot(), filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		r.Sources = append(r.Sources, raw.SourceFile{Repository: legionRepo, Revision: provenRevision, Path: path, BlobSHA: raw.BlobSHA(data),
			Content: &content, Source: "git", ReadAt: in.End})
	}
	facts := &selection.Facts{Provenance: []selection.Provenance{}, Paths: []selection.RunPaths{}, SimulatedWorkloads: map[string]selection.Workload{}}
	for _, run := range r.Runs {
		facts.Provenance = append(facts.Provenance, provenAt(run))
	}
	in.Selection = map[string]*selection.Facts{legionRepo: facts}
	return in
}

func provenAt(run raw.Run) selection.Provenance {
	return selection.Provenance{Repository: legionRepo, Run: run.ID, Attempt: run.Attempt, Event: run.Event, Workflow: run.Path, Status: selection.Exact,
		WorkflowRevision: &selection.Revision{Commit: provenRevision, Source: "controlled"}}
}

// addNewerRun adds to a provenConcurrencyInput a controlled copy of run 47727699719, pull request
// #5781's run of ci.yaml, as run id created at created, proven at provenRevision or not.
func addNewerRun(t *testing.T, in Inputs, id int64, created string, proven bool) {
	t.Helper()
	r := in.Repositories[legionRepo]
	i := slices.IndexFunc(r.Runs, func(run raw.Run) bool { return run.ID == 47727699719 })
	run := r.Runs[i]
	run.ID, run.Created = id, utc(created)
	r.Runs = append(r.Runs, run)
	if proven {
		in.Selection[legionRepo].Provenance = append(in.Selection[legionRepo].Provenance, provenAt(run))
	}
}

func actsOf(p CancellationPolicy) map[string]CancelActPolicy {
	acts := map[string]CancelActPolicy{}
	for _, act := range p.Acts {
		acts[act.Act] = act
	}
	return acts
}

func targetOf(t *testing.T, p CancellationPolicy, run int64) CancelTarget {
	t.Helper()
	i := slices.IndexFunc(p.Targets, func(target CancelTarget) bool { return target.RunID == run })
	if i < 0 {
		t.Fatalf("the policy names no target run %d", run)
	}
	return p.Targets[i]
}

func attemptOf(t *testing.T, p CancellationPolicy, job, run int64) CancelAttempt {
	t.Helper()
	i := slices.IndexFunc(p.Attempts, func(a CancelAttempt) bool { return a.ActorJobID == job && a.TargetRunID == run })
	if i < 0 {
		t.Fatalf("the policy keeps no attempt of job %d on run %d", job, run)
	}
	return p.Attempts[i]
}

func hasGap(p CancellationPolicy, subject string) bool {
	return slices.ContainsFunc(p.Incomplete, func(g PolicyGap) bool { return g.Subject == subject })
}

// delaysOf is each delay an act measured on a target run, in seconds, sorted, with the one request
// time they share.
func delaysOf(t *testing.T, act CancelActPolicy, run int64) ([]int64, time.Time) {
	t.Helper()
	var delays []int64
	var request time.Time
	for _, o := range act.Observations {
		if o.TargetRunID != run {
			continue
		}
		if !request.IsZero() && !request.Equal(o.RequestAt) {
			t.Fatalf("run %d's observations of %s have two request times", run, act.Act)
		}
		request = o.RequestAt
		delays = append(delays, o.DelaySeconds)
	}
	slices.Sort(delays)
	return delays, request
}

func repeated(n int, v int64) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func utc(s string) time.Time {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return at
}

func TestTheCancellationPolicyIsWrittenFromTheRecord(t *testing.T) {
	in, digest := fixturePolicyInput(t)
	policy, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
	if err != nil {
		t.Fatal(err)
	}
	checkExpected(t, "cancellation-policy.json", func(path string) (string, int64, error) { return WriteCancellationPolicy(path, policy) })
	read, _, err := ReadCancellationPolicy(filepath.Join(policyFixtures, "cancellation-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read, policy) {
		t.Fatal("the checked-in cancellation policy reads back as another policy")
	}
	// The record the delays were measured in is the shape fixtures' days, not the scored week.
	if !policy.RecordFrom.Equal(utc("2026-12-06T00:00:00Z")) || !policy.RecordEnd.Equal(utc("2026-12-08T00:00:00Z")) {
		t.Fatalf("the policy names the record %s to %s", policy.RecordFrom, policy.RecordEnd)
	}
	acts := actsOf(policy)

	t.Run("each act's delays, hand-worked from the captured stops", func(t *testing.T) {
		if names := slices.Sorted(maps.Keys(acts)); !slices.Equal(names, []string{ActConcurrency, "removal_act", "started_act"}) {
			t.Fatalf("acts %v, want the concurrency cancel, the removal act and the started act, whose actors the record holds", names)
		}
		for name, timing := range map[string]string{ActConcurrency: TimingUnknown, "removal_act": TimingMeasured, "started_act": TimingMeasured} {
			if acts[name].Timing != timing || acts[name].Release != ReleaseAtEffectiveEnd {
				t.Errorf("%s: timing %s, release %s", name, acts[name].Timing, acts[name].Release)
			}
		}
		rows := []struct {
			name    string
			act     string
			run     int64
			request string
			delays  []int64
		}{
			// S: run 47707008048's 13 running jobs stopped at 22:16:19; the started act's step began at 22:16:14.
			{"started act", "started_act", 47707008048, "2026-12-06T22:16:14Z", repeated(13, 5)},
			// R: run 47725733999's 25 stopped at 01:07:19; the removal act's step began at 01:07:05.
			{"removal act", "removal_act", 47725733999, "2026-12-07T01:07:05Z", repeated(25, 14)},
			// X: run 47708988246's job 146271490530 stopped at 22:29:01, its other 20 at 22:29:02; the step began at 22:28:48.
			{"removal of the started act's run", "removal_act", 47708988246, "2026-12-06T22:28:48Z", append([]int64{13}, repeated(20, 14)...)},
		}
		for _, row := range rows {
			delays, request := delaysOf(t, acts[row.act], row.run)
			if !slices.Equal(delays, row.delays) || !request.Equal(utc(row.request)) {
				t.Errorf("%s: delays %v from %s, want %v from %s", row.name, delays, request, row.delays, row.request)
			}
			if target := targetOf(t, policy, row.run); target.Join != JoinJoined || target.Observations != len(row.delays) {
				t.Errorf("%s: run %d is %s with %d observations", row.name, row.run, target.Join, target.Observations)
			}
		}
		if n := len(acts["removal_act"].Observations); n != 46 {
			t.Errorf("the removal act has %d observations, want R's 25 and X's 21", n)
		}
		// C: the fixture holds no selection facts, so neither run created after 01:05:36 and before
		// the stop at 01:14:32, removal run 47726720661 and pull_request run 47727699719, has a group
		// the record proves: the concurrency cancel is joined to no run, and its timing is unknown.
		target := targetOf(t, policy, 47726702534)
		if target.Join != JoinUnjoined || target.Observations != 0 || !strings.Contains(target.Reason, "concurrency group ci-5781") ||
			!strings.Contains(target.Reason, "run 47726720661's group is not proven") || !strings.Contains(target.Reason, "run 47727699719's group is not proven") ||
			!hasGap(policy, "run 47726702534 cancel") {
			t.Fatalf("the concurrency cancel's target reads as %+v", target)
		}
	})

	t.Run("the refused 409 call is recorded and gives no observation", func(t *testing.T) {
		a := attemptOf(t, policy, 146269988295, 47707008048)
		if a.Act != "removal_act" || a.Outcome != AttemptRefused || a.Decision == nil || a.Decision.Number != 262 || a.Call == nil || a.Call.Number != 263 ||
			a.Accepted != nil || len(a.Refusals) != 2 || *a.Refusals[0].HTTPStatus != 409 || a.Refusals[1].Number != 265 {
			t.Fatalf("the refused removal reads as %+v", a)
		}
		for _, o := range acts["removal_act"].Observations {
			if o.ActorJobID != nil && *o.ActorJobID == 146269988295 {
				t.Fatal("the refused call gave an observation")
			}
		}
		if target := targetOf(t, policy, 47707008048); len(target.Joins) != 1 || target.Joins[0].Act != "started_act" {
			t.Fatalf("run 47707008048 is joined to %+v, want the started act alone", target.Joins)
		}
	})

	t.Run("two accepted acts on one target give no observation and are named", func(t *testing.T) {
		p, err := BuildCancellationPolicy(acceptedSecondRemoval(t), digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		target := targetOf(t, p, 47707008048)
		if target.Join != JoinAmbiguous || target.Observations != 0 || len(target.Joins) != 2 || !strings.Contains(target.Reason, "removal_act, started_act") {
			t.Fatalf("run 47707008048 is %s with %d observations: %s", target.Join, target.Observations, target.Reason)
		}
		if !hasGap(p, "run 47707008048 cancel") {
			t.Fatal("the run two acts name is not named among the gaps")
		}
		if started := actsOf(p)["started_act"]; started.Timing != TimingUnknown || !hasGap(p, "act started_act timing") {
			t.Fatalf("the started act, left with no observation, has timing %s", started.Timing)
		}
	})

	t.Run("a job cancelled while queued gives no observation", func(t *testing.T) {
		p, err := BuildCancellationPolicy(provenConcurrencyInput(t), digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		target := targetOf(t, p, 47726702534)
		if want := []JobGap{{JobID: 146329854245, Reason: reasonQueued}}; target.Join != JoinJoined || !reflect.DeepEqual(target.NoObservation, want) {
			t.Fatalf("run 47726702534 is %s, its jobs with no observation %+v, want joined and %+v", target.Join, target.NoObservation, want)
		}
		for _, o := range actsOf(p)[ActConcurrency].Observations {
			if o.TargetJobID == 146329854245 {
				t.Fatal("the job cancelled while queued gave a delay")
			}
		}
	})

	t.Run("a newer run joins by its own group, evaluated at its own proven revision", func(t *testing.T) {
		build := func(t *testing.T, in Inputs) CancelTarget {
			t.Helper()
			p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
			if err != nil {
				t.Fatal(err)
			}
			return targetOf(t, p, 47726702534)
		}
		// With every legion run proven at provenRevision, run 47727699719's own ci.yaml puts it in
		// ci-5781, the group the annotation names, and it was created at 01:14:26, before the stop at
		// 01:14:32; removal run 47726720661's merge-group-removed.yaml declares no group. The 24 jobs
		// that ran and were cancelled stopped from 01:14:32 to 01:14:56.
		p, err := BuildCancellationPolicy(provenConcurrencyInput(t), digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		joined := targetOf(t, p, 47726702534)
		if joined.Join != JoinJoined || joined.Joins[0].ActorRunID != 47727699719 || joined.Joins[0].ActorJobID != nil ||
			!strings.Contains(joined.Joins[0].Evidence, "ci-5781") || !strings.Contains(joined.Joins[0].Evidence, provenRevision) {
			t.Fatalf("the concurrency cancel's target reads as %+v", joined)
		}
		delays, request := delaysOf(t, actsOf(p)[ActConcurrency], 47726702534)
		if want := []int64{6, 8, 8, 9, 10, 11, 13, 13, 14, 15, 16, 17, 17, 17, 19, 19, 20, 21, 21, 22, 22, 22, 28, 30}; !slices.Equal(delays, want) ||
			!request.Equal(utc("2026-12-07T01:14:26Z")) {
			t.Fatalf("delays %v from %s, want %v from the newer run's creation", delays, request, want)
		}
		for name, row := range map[string]struct {
			change func(t *testing.T, in Inputs)
			join   string
			actor  int64
			reason string
		}{
			"a group the annotation does not name": {func(t *testing.T, in Inputs) {
				r := in.Repositories[legionRepo]
				d := r.CancelDiagnostics[47726702534]
				d.Annotations = slices.Clone(d.Annotations)
				d.Annotations[0].Group, d.Annotations[0].Message = "ci-9999", "Canceling since a higher priority waiting request for ci-9999 exists"
				r.CancelDiagnostics[47726702534] = d
			}, JoinUnjoined, 0, "is in that group"},
			"a newer run whose group is not proven": {func(t *testing.T, in Inputs) {
				facts := in.Selection[legionRepo]
				facts.Provenance = slices.DeleteFunc(facts.Provenance, func(p selection.Provenance) bool { return p.Run == 47727699719 })
			}, JoinUnjoined, 0, "run 47727699719's group is not proven"},
			"a later run of the group: the earliest made the request": {func(t *testing.T, in Inputs) {
				addNewerRun(t, in, 9500, "2026-12-07T01:14:30Z", true)
			}, JoinJoined, 47727699719, ""},
			"two runs of the group in one second": {func(t *testing.T, in Inputs) {
				addNewerRun(t, in, 9500, "2026-12-07T01:14:26Z", true)
			}, JoinUnjoined, 0, "created in the same second"},
			"an earlier run whose group is not proven": {func(t *testing.T, in Inputs) {
				addNewerRun(t, in, 9600, "2026-12-07T01:10:00Z", false)
			}, JoinUnjoined, 0, "run 9600, created no later than run 47727699719 of the group, may have made the request"},
		} {
			t.Run(name, func(t *testing.T) {
				in := provenConcurrencyInput(t)
				row.change(t, in)
				target := build(t, in)
				if target.Join != row.join || row.actor != 0 && target.Joins[0].ActorRunID != row.actor || !strings.Contains(target.Reason, row.reason) {
					t.Fatalf("run 47726702534 reads as %+v", target)
				}
			})
		}
	})

	t.Run("each revision's workflow listing says which acts it holds", func(t *testing.T) {
		// Two controlled push runs at cybermonklabs/legion 61a03d6b, the parent of 2f88cf67 (#6266),
		// and at 2f88cf67, with the captured listings of both: the first holds dequeued.yaml, the
		// second merge-group-removed.yaml; neither's ci.yaml bytes are held.
		in := policyFixtureInput(t)
		r := in.Repositories[legionRepo]
		listings := capturedListings(t)
		for i, listing := range listings {
			r.Runs = append(r.Runs, raw.Run{ID: int64(9700 + i), Name: "CI", Event: "push", Path: ".github/workflows/ci.yaml", HeadBranch: "main",
				HeadSHA: listing.Revision, Status: "completed", Conclusion: "success", Attempt: 1, Created: in.From.Add(time.Hour), Updated: in.From.Add(2 * time.Hour)})
		}
		in.Selection = map[string]*selection.Facts{legionRepo: {Provenance: []selection.Provenance{}, Paths: []selection.RunPaths{},
			SimulatedWorkloads: map[string]selection.Workload{}, WorkflowListings: listings}}
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		entry := func(revision string) RevisionActs {
			i := slices.IndexFunc(p.Revisions, func(r RevisionActs) bool { return r.Revision == revision })
			if i < 0 {
				t.Fatalf("no entry of revision %s", revision)
			}
			return p.Revisions[i]
		}
		names := func(e RevisionActs) ([]string, []string) {
			var held, unknown []string
			for _, a := range e.Acts {
				held = append(held, a.Act)
			}
			for _, g := range e.Unknown {
				unknown = append(unknown, g.Act)
			}
			return held, unknown
		}
		for _, row := range []struct{ revision, held, blob string }{
			{"61a03d6be0bc0311414dc208e4d1c4858596ad94", "dequeued_act", "dequeued.yaml (blob 775b6a3f9dc90896ecfde5b1e5a83044181cd109)"},
			{"2f88cf67c0466d970d7cc575c569e21220f56450", "removal_act", "merge-group-removed.yaml (blob edc78192a7432c47b14ea9d2acb234a54ff35519)"},
		} {
			e := entry(row.revision)
			held, unknown := names(e)
			listing := listings[slices.IndexFunc(listings, func(l selection.WorkflowListing) bool { return l.Revision == row.revision })]
			data, err := json.Marshal(listing)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			// The other removal workflow is absent from the listing, so its act is not held, and
			// ci.yaml is listed with bytes the input does not hold, so the started act and
			// concurrency stay unknown.
			if !slices.Equal(held, []string{row.held}) || !strings.Contains(e.Acts[0].Evidence, row.blob) ||
				!slices.Equal(unknown, []string{ActConcurrency, "started_act"}) || e.ListingDigest == nil || *e.ListingDigest != hex.EncodeToString(sum[:]) {
				t.Errorf("revision %s holds %v, unknown %v, listing %v: %+v", row.revision, held, unknown, e.ListingDigest, e)
			}
		}
		// A revision with no listing keeps both removal acts unknown.
		bare := entry("1b5ea0a0e95e0f0ea3a019a7e8b59e53d5d09f5a")
		if _, unknown := names(bare); bare.ListingDigest != nil || !slices.Contains(unknown, "dequeued_act") ||
			!strings.Contains(bare.Unknown[0].Reason, "nor a workflow listing of it") {
			t.Fatalf("revision 1b5ea0a0 reads as %+v", bare)
		}
	})

	t.Run("each revision lists the acts its evidence holds", func(t *testing.T) {
		want := []string{"1b5ea0a0e95e0f0ea3a019a7e8b59e53d5d09f5a", "5e8338addc610564ecc339270667b6a5483ec8c4", "70f3f0441942b336e6ab1db4e4d49e69f1c70f2b",
			"8e961beb11c11a026ebb7451afc514909a70033c", "d6fe0ee9f7b2a08873b07f9f4a84b238c125c90d"}
		if !slices.Equal(policy.WorkloadRevisions, want) {
			t.Fatalf("workload revisions %v, want the heads of the merge_group and delete runs %v", policy.WorkloadRevisions, want)
		}
		held := map[string][]string{}
		for _, r := range policy.Revisions {
			for _, a := range r.Acts {
				held[r.Revision] = append(held[r.Revision], a.Act)
			}
			if len(r.Unknown) == 0 {
				t.Errorf("revision %s: the input holds no workflow file, so some act's presence must be unknown", r.Revision)
			}
		}
		// After #6266 the removal act's runs are merge-group-removed.yaml's, at the default branch's head.
		for revision, acts := range map[string][]string{
			"1b5ea0a0e95e0f0ea3a019a7e8b59e53d5d09f5a": {"removal_act"}, "8e961beb11c11a026ebb7451afc514909a70033c": {"removal_act"},
			"5e8338addc610564ecc339270667b6a5483ec8c4": {"started_act"}, "70f3f0441942b336e6ab1db4e4d49e69f1c70f2b": {"started_act"},
			"d6fe0ee9f7b2a08873b07f9f4a84b238c125c90d": {"started_act"},
		} {
			if !slices.Equal(held[revision], acts) {
				t.Errorf("revision %s holds %v, want %v", revision, held[revision], acts)
			}
		}
		// A pull_request run's workflow revision is no head commit, and the fixture holds no proof of
		// it: the cancelled run 47726702534's is named; the newer run 47727699719, which joins nothing,
		// is named in that target's reason instead.
		if !hasGap(policy, "run 47726702534 workflow revision") || hasGap(policy, "run 47727699719 workflow revision") {
			t.Error("the cancelled pull_request run's unplaced revision is not named, or the newer run's is named apart")
		}
		for _, r := range policy.Revisions {
			if r.ListingDigest != nil {
				t.Errorf("revision %s names a listing the fixture does not hold", r.Revision)
			}
		}
		if policy.Status != PolicyIncomplete {
			t.Fatal("a policy with unknown acts and unread logs is complete")
		}
	})

	t.Run("the scored week's dequeued act: named from its own log, its timing unknown", func(t *testing.T) {
		in := policyFixtureInput(t)
		r := in.Repositories[legionRepo]
		run, err := raw.ParseRun(capturedCapacity(t, "run-45894967902.json"))
		if err != nil {
			t.Fatal(err)
		}
		r.Runs, r.Jobs[run.ID] = append(r.Runs, run), capturedJobs(t, filepath.Join("..", "raw", "testdata", "captured", "github", "jobs-actor-45894967902.json"))
		r.CancelLogs[140166518622] = extractedCancelLog(t, run, r.Jobs[run.ID], 140166518622, nil)
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		dequeued := actsOf(p)["dequeued_act"]
		if dequeued.Act != "dequeued_act" || dequeued.Timing != TimingUnknown || len(dequeued.Observations) != 0 {
			t.Fatalf("the dequeued act reads as %+v", dequeued)
		}
		if a := attemptOf(t, p, 140166518622, 45891304040); a.Outcome != AttemptUnanswered || a.Call == nil || !a.Call.Inferred || a.Call.Number != 232 {
			t.Fatalf("the dequeued act's attempt reads as %+v", a)
		}
		target := targetOf(t, p, 45891304040)
		if target.Join != JoinJoined || target.Joins[0].RequestAt == nil || !target.Joins[0].RequestAt.Equal(utc("2026-11-26T20:59:47Z")) ||
			!strings.Contains(target.Reason, "the record holds no run 45891304040") || target.Observations != 0 {
			t.Fatalf("the dequeued act's target reads as %+v", target)
		}
		if !hasGap(p, "run 45894967902 workflow revision") || !hasGap(p, "run 45891304040 cancel") {
			t.Fatal("the dequeued act's run and its target are not named")
		}
	})

	t.Run("the candidate gets merge-group-removed.yaml's act and the webhook canceller", func(t *testing.T) {
		in := policyFixtureInput(t)
		r := in.Repositories[legionRepo]
		candidate := "0123456789abcdef0123456789abcdef01234567"
		r.Coverage.CandidateRevision = candidate
		for _, path := range []string{".github/workflows/ci.yaml", ".github/workflows/merge-group-removed.yaml"} {
			data, err := os.ReadFile(filepath.Join(inventoryRoot(), filepath.FromSlash(path)))
			if err != nil {
				t.Fatal(err)
			}
			content := string(data)
			r.Sources = append(r.Sources, raw.SourceFile{Repository: legionRepo, Revision: candidate, Path: path, BlobSHA: raw.BlobSHA(data), Content: &content,
				Source: "git", ReadAt: in.End})
		}
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, candidate, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Revisions) != 1 || p.Revisions[0].Revision != candidate || len(p.Revisions[0].Unknown) != 0 {
			t.Fatalf("revisions %+v, want the candidate's alone, every act decided", p.Revisions)
		}
		var held []string
		for _, a := range p.Revisions[0].Acts {
			held = append(held, a.Act)
		}
		// Its workflows, held whole, hold no dequeued.yaml.
		if want := []string{ActWebhook, ActConcurrency, "removal_act", "started_act"}; !slices.Equal(held, want) {
			t.Fatalf("the candidate holds %v, want %v", held, want)
		}
		webhook := actsOf(p)[ActWebhook]
		if webhook.Timing != TimingUnknown || webhook.APICalls.Status != CallsBounded || webhook.APICalls.Bound == nil ||
			webhook.APICalls.Bound.ContentCount != nil || !strings.Contains(webhook.APICalls.Bound.Source, "cybermonklabs/legion#7310") {
			t.Fatalf("the webhook canceller reads as %+v", webhook)
		}
		if want := []EventBound{{AppJWTCalls: 3, Calls: 12, CoreCalls: 9, Event: "merge_group destroyed"},
			{AppJWTCalls: 3, Calls: 16, CoreCalls: 13, Event: "merge_group checks_requested"}}; !reflect.DeepEqual(webhook.APICalls.Bound.PerEvent, want) {
			t.Fatalf("the per-event bound %+v, want #7310's 12 and 16", webhook.APICalls.Bound.PerEvent)
		}
		if !hasGap(p, "act "+ActWebhook+" timing") {
			t.Fatal("the webhook canceller's unknown timing is not named")
		}
		if removal := actsOf(p)["removal_act"]; len(removal.Observations) != 46 {
			t.Fatalf("the candidate's removal act has %d of the record's observations, want 46", len(removal.Observations))
		}
	})

	t.Run("a malformed policy or one with no workload revision is refused", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(policyFixtures, "cancellation-policy.json"))
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string][]byte{
			"an unknown member":                            bytes.Replace(data, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1),
			"a missing member":                             bytes.Replace(data, []byte("  \"workload\": \"historical\",\n"), nil, 1),
			"a null where none is due":                     bytes.Replace(data, []byte(`"producer_revision": "fixture"`), []byte(`"producer_revision": null`), 1),
			"no workload revision":                         regexp.MustCompile(`(?s)"workload_revisions": \[.*?\]`).ReplaceAll(data, []byte(`"workload_revisions": []`)),
			"a delay not its stop less its request":        regexp.MustCompile(`"delay_seconds": [0-9]+`).ReplaceAllLiteral(data, []byte(`"delay_seconds": 999`)),
			"an act's timing its observations do not give": bytes.Replace(data, []byte(`"timing": "measured"`), []byte(`"timing": "unknown"`), 1),
			"an unknown act":                               bytes.Replace(data, []byte(`"act": "started_act"`), []byte(`"act": "manual_cancel"`), 1),
		} {
			t.Run(name, func(t *testing.T) {
				if bytes.Equal(text, data) {
					t.Fatal("the case changed nothing")
				}
				path := filepath.Join(t.TempDir(), "policy.json")
				if err := os.WriteFile(path, text, 0o644); err != nil {
					t.Fatal(err)
				}
				if _, _, err := ReadCancellationPolicy(path); err == nil {
					t.Fatal("accepted it")
				}
			})
		}
	})
}

func TestCancellationPolicyRequiresActorTargetEvidence(t *testing.T) {
	in, digest := fixturePolicyInput(t)
	build := func(t *testing.T, in Inputs) CancellationPolicy {
		t.Helper()
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	policy := build(t, in)

	t.Run("accepted started and removal acts bind their actor and target with provenance", func(t *testing.T) {
		for _, row := range []struct {
			target, actorRun, actorJob int64
			act, line, request, digest string
		}{
			{47707008048, 47708988246, 146269995458, "started_act", "line 280", "2026-12-06T22:16:14Z", "78cd7e899e1211f67189ca6d39c136823d7265ed8e24142426eefd4281f9beea"},
			{47725733999, 47726720661, 146326592723, "removal_act", "line 264", "2026-12-07T01:07:05Z", "cdcebd6647b5b230365f14e69eb742f7df2b586acab6e054541e4d5badb602cc"},
		} {
			target := targetOf(t, policy, row.target)
			join := target.Joins[0]
			if target.Join != JoinJoined || join.Act != row.act || join.ActorRunID != row.actorRun || join.ActorJobID == nil || *join.ActorJobID != row.actorJob ||
				!strings.Contains(join.Evidence, row.line) || join.RequestAt == nil || !join.RequestAt.Equal(utc(row.request)) {
				t.Errorf("run %d's join %+v", row.target, join)
			}
			if a := attemptOf(t, policy, row.actorJob, row.target); a.LogDigest != row.digest || a.ActorRunID != row.actorRun {
				t.Errorf("job %d's attempt names log %s of run %d", row.actorJob, a.LogDigest, a.ActorRunID)
			}
		}
	})

	t.Run("the concurrency diagnostic invents no call", func(t *testing.T) {
		proven := build(t, provenConcurrencyInput(t))
		if slices.ContainsFunc(proven.Attempts, func(a CancelAttempt) bool { return a.Act == ActConcurrency }) || len(proven.Attempts) != len(policy.Attempts) {
			t.Fatal("a concurrency cancel has an attempt")
		}
		if calls := actsOf(proven)[ActConcurrency].APICalls; calls.Status != CallsNone || calls.Bound != nil {
			t.Fatalf("the concurrency cancel's calls are %+v", calls)
		}
		if join := targetOf(t, proven, 47726702534).Joins[0]; join.ActorJobID != nil || !strings.Contains(join.Evidence, "ci-5781") {
			t.Fatalf("the concurrency join %+v", join)
		}
	})

	t.Run("the 409 contributes its call but no stop", func(t *testing.T) {
		a := attemptOf(t, policy, 146269988295, 47707008048)
		if a.Call == nil || a.Call.Inferred || a.Outcome != AttemptRefused {
			t.Fatalf("the refused call reads as %+v", a)
		}
		if slices.ContainsFunc(targetOf(t, policy, 47707008048).Joins, func(j TargetJoin) bool { return *j.ActorJobID == 146269988295 }) {
			t.Fatal("the refused call joins its target")
		}
	})

	t.Run("step overlap and a cancelled conclusion without direct evidence stay unknown", func(t *testing.T) {
		in := policyFixtureInput(t)
		// Without the started act's log, run 47707008048's stops at 22:16:19 fall in the refused
		// removal's step (22:16:10 to 22:16:22), and the run concluded cancelled: neither joins it.
		delete(in.Repositories[legionRepo].CancelLogs, 146269995458)
		p := build(t, in)
		target := targetOf(t, p, 47707008048)
		if target.Join != JoinUnjoined || target.Observations != 0 || !strings.Contains(target.Reason, "HTTP 409") {
			t.Fatalf("run 47707008048 reads as %+v", target)
		}
		if !hasGap(p, "run 47707008048 cancel") || !hasGap(p, "job 146269995458 cancellation log") {
			t.Fatal("the unjoined run and the unread log are not named")
		}
		// The started act is still present at its revisions, by its runs, with no run it joins.
		if started, listed := actsOf(p)["started_act"]; !listed || started.Timing != TimingUnknown {
			t.Fatalf("the started act reads as %+v, want it listed with unknown timing", started)
		}
	})

	t.Run("competing accepted acts are joined to no one act", func(t *testing.T) {
		p := build(t, acceptedSecondRemoval(t))
		target := targetOf(t, p, 47707008048)
		if target.Join != JoinAmbiguous || target.Observations != 0 {
			t.Fatalf("run 47707008048 reads as %+v", target)
		}
		for _, act := range p.Acts {
			for _, o := range act.Observations {
				if o.TargetRunID == 47707008048 {
					t.Fatalf("%s measured run 47707008048 though two acts name it", act.Act)
				}
			}
		}
	})

	t.Run("each log's evidence and calls are counted once", func(t *testing.T) {
		// Four actor logs, each naming one run: four attempts and four calls, the started act's
		// call inferred on its decision's own line 280.
		if len(policy.Attempts) != 4 {
			t.Fatalf("%d attempts, want 4", len(policy.Attempts))
		}
		calls := 0
		for _, a := range policy.Attempts {
			if a.Call != nil {
				calls++
			}
		}
		if s := attemptOf(t, policy, 146269995458, 47707008048); calls != 4 || s.Call == nil || !s.Call.Inferred || s.Call.Number != s.Decision.Number {
			t.Fatalf("%d calls; the started act's attempt %+v", calls, s)
		}
		// Run 47708988246 is both the started act's run and the removal act's target: one target.
		if n := len(slices.DeleteFunc(slices.Clone(policy.Targets), func(target CancelTarget) bool { return target.RunID != 47708988246 })); n != 1 {
			t.Fatalf("run 47708988246 is named %d times", n)
		}
		if again := build(t, in); !reflect.DeepEqual(again, policy) {
			t.Fatal("a second reading of the same input wrote another policy")
		}
	})
}

func TestIndependentCancelRatesLeaveOutReplacementCancels(t *testing.T) {
	in, digest := fixturePolicyInput(t)
	count := func(t *testing.T, in Inputs) map[string]JobOutcomes {
		t.Helper()
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]JobOutcomes{}
		for _, o := range OutcomeCounts(in, p) {
			if o.Repository != legionRepo || o.Workflow != ".github/workflows/ci.yaml" {
				t.Fatalf("outcomes of %s %s, which no merge group of the fixture ran", o.Repository, o.Workflow)
			}
			out[o.Job] = o
		}
		return out
	}
	// The fixture's merge_group runs are 47707008048, 47725733999 and 47708988246, each cancelled
	// and joined to one act (S, R and X): each of their cancelled running jobs is a replacement.
	outcomes := count(t, in)
	for job, want := range map[string]JobOutcomes{
		// Cancelled in all three runs (S, R and X list it).
		"daemon-go / daemon-go-race (leg 3)": {ReplacementCancels: 3},
		// Succeeded in S's and R's targets, cancelled in X's.
		"lint / lint": {Success: 2, ReplacementCancels: 1},
		"changes":     {Success: 3},
		// Succeeded in S's and R's targets; failed in run 47708988246 before X cancelled it.
		"envoy-go-race / envoy-go-race (leg 3)": {Success: 2, Failure: 1},
	} {
		want.Repository, want.Workflow, want.Job = legionRepo, ".github/workflows/ci.yaml", job
		if got := outcomes[job]; got != want {
			t.Errorf("%s: %+v, want %+v", job, got, want)
		}
	}
	replaced := 0
	for _, o := range outcomes {
		if o.IndependentCancels != 0 || o.UnknownCancels != 0 {
			t.Errorf("%s: %d independent and %d unknown cancels in runs the policy joins", o.Job, o.IndependentCancels, o.UnknownCancels)
		}
		replaced += o.ReplacementCancels
	}
	if replaced != 13+25+21 {
		t.Fatalf("%d replacement cancels, want the 59 running jobs the three acts stopped", replaced)
	}

	t.Run("a cancel of a run no act is joined to is unknown, never independent", func(t *testing.T) {
		if got := count(t, acceptedSecondRemoval(t))["daemon-go / daemon-go-race (leg 3)"]; got.ReplacementCancels != 2 || got.UnknownCancels != 1 || got.IndependentCancels != 0 {
			t.Fatalf("with two acts naming run 47707008048: %+v", got)
		}
	})

	t.Run("a job cut off in a run that did not end cancelled is an independent cancel", func(t *testing.T) {
		// A controlled row: a merge_group run that failed, one of whose jobs ran and was cancelled
		// by its own timeout-minutes.
		in := policyFixtureInput(t)
		r := in.Repositories[legionRepo]
		run, err := raw.ParseRun([]byte(`{"id":9100,"name":"CI","event":"merge_group","path":".github/workflows/ci.yaml",` +
			`"head_branch":"gh-readonly-queue/main/pr-1-` + strings.Repeat("a", 40) + `","head_sha":"` + strings.Repeat("b", 40) + `",` +
			`"status":"completed","conclusion":"failure","run_attempt":1,"created_at":"2026-12-06T12:00:00Z","updated_at":"2026-12-06T13:00:00Z"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, jobs, err := raw.ParseJobs([]byte(`{"total_count":1,"jobs":[{"id":9101,"name":"lint / lint","run_id":9100,"run_attempt":1,` +
			`"status":"completed","conclusion":"cancelled","started_at":"2026-12-06T12:01:00Z","completed_at":"2026-12-06T12:31:00Z",` +
			`"runner_id":1,"runner_name":"GitHub Actions 1","labels":["ubuntu-24.04-arm"],"steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success"}]}]}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Runs, r.Jobs[run.ID] = append(r.Runs, run), jobs
		if got := count(t, in)["lint / lint"]; got.Success != 2 || got.ReplacementCancels != 1 || got.IndependentCancels != 1 {
			t.Fatalf("lint / lint with a timed-out job: %+v", got)
		}
	})
}

// cancellationDecisionOf is the cancellation inventory's member under production's act
// definitions: a script's act by its step's workflow and job (ScriptCancelAct), a declared
// concurrency group GitHub's cancel, and the service Dispatch's webhook canceller.
func cancellationDecisionOf(member cancellationMember) (cancellationDecision, error) {
	var d CancelActDefinition
	switch member.Kind {
	case "script":
		var err error
		if d, err = ScriptCancelAct(member.Workflow, member.Job); err != nil {
			return cancellationDecision{}, err
		}
	case "concurrency":
		d, _ = CancelActDefinitionOf(ActConcurrency)
	case "service":
		d, _ = CancelActDefinitionOf(ActWebhook)
	default:
		return cancellationDecision{}, fmt.Errorf("no act of kind %q", member.Kind)
	}
	return cancellationDecision{Rule: d.Name, Trigger: d.Trigger, Actor: d.Actor, RequestTimeSource: d.RequestTimeSource,
		EffectiveStopSource: d.EffectiveStopSource, APICallSource: d.APICallSource, ReleaseAtEffectiveStop: d.Release == ReleaseAtEffectiveEnd}, nil
}
