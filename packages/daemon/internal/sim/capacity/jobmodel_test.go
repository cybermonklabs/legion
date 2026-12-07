package capacity_test

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** the hold rows take their templates from real captured job pages

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	_ "github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The fixture names of the job model's runs: the repository whose queue they play, a competing
// repository of its pool, the workflow files of their runs, the revision every run stands at, the
// runner label every job asks for and the pool that runs it, and the recorded names of the steps
// the model plays.
const (
	jmRepo      = "cybermonklabs/legion"
	jmOther     = "acme/other"
	jmCI        = ".github/workflows/ci.yaml"
	jmQuick     = ".github/workflows/quick.yaml"
	jmLarge     = ".github/workflows/large-pr-lanes.yaml"
	jmRev       = "5555555555555555555555555555555555555555"
	jmLabel     = "ubuntu-24.04-arm"
	jmPoolID    = "acme-standard"
	jmReport    = "Report ci-ok when this job decides a merge-group run"
	jmCiOkHold  = "Hold a failing verdict until this group is the front of the queue"
	jmLargeHold = "Wait for the approval-time run's verdict and conclude as it did"
)

// jmAt is a moment of the fixtures' first day, written as a clock, or, after a day's number and a
// slash ("3/10:00"), of that day of the fixture week.
func jmAt(t *testing.T, clock string) time.Time {
	t.Helper()
	day := 1
	if d, rest, held := strings.Cut(clock, "/"); held {
		n, err := strconv.Atoi(d)
		if err != nil {
			t.Fatalf("the clock %q names no day", clock)
		}
		day, clock = n, rest
	}
	if strings.Count(clock, ":") == 1 {
		clock += ":00"
	}
	moment, err := time.Parse(time.RFC3339Nano, fmt.Sprintf("2001-03-%02dT%sZ", 4+day, clock))
	if err != nil {
		t.Fatalf("the clock %q is no moment of the fixture week: %v", clock, err)
	}
	return moment.UTC()
}

// jmWindow is the window of these runs, from the first day's 08:00 to the moment given: one
// repository whose base branch took c0 at 07:00, whose queue builds five groups at once and merges
// one entry at a time with the check response timeout given, in minutes, and the pull requests
// given.
func jmWindow(t *testing.T, to string, timeout int, pulls ...window.PullRequest) window.Window {
	t.Helper()
	params := window.QueueParams{MaxEntriesToBuild: 5, MaxEntriesToMerge: 1, MinEntriesToMerge: 1, CheckResponseTimeoutMinutes: timeout}
	return window.Window{
		Format: window.Format, Project: "ACME", From: jmAt(t, "08:00"), To: jmAt(t, to),
		Caps: []window.CapAt{{At: jmAt(t, "00:00"), Cap: 2}}, TickInterval: window.Duration(2 * time.Hour),
		Issues: map[string]*window.Issue{}, Paths: []string{"a.go"}, PathSets: [][]int{{0}},
		Repositories: map[string]*window.Repository{jmRepo: {
			BaseBranch:    "main",
			BaseCommits:   []window.BaseCommit{{SHA: "c0", At: jmAt(t, "07:00"), PathSet: 0}},
			QueueSettings: []window.QueueSettings{{From: jmAt(t, "00:00"), Params: &params, Source: "history"}},
			PullRequests:  pulls,
		}},
	}
}

// jmPull is an open pull request into main standing on h<number> from 30 minutes before the ready
// moment given, which git did not read.
func jmPull(t *testing.T, number int, ready string) window.PullRequest {
	t.Helper()
	return window.PullRequest{Number: number, Base: "main", State: "open",
		Heads: []window.PRHead{{SHA: "h" + strconv.Itoa(number), At: jmAt(t, ready).Add(-30 * time.Minute), PathSet: -1}}}
}

// jmID is the identity of copy k of #number.
func jmID(number, k int) string { return jmRepo + "#" + strconv.Itoa(number) + "/" + strconv.Itoa(k) }

// jmCopy is copy k of #number, arriving at the ready moment given.
func jmCopy(t *testing.T, number, k int, ready string) sim.CapacityArrival {
	t.Helper()
	return sim.CapacityArrival{ID: jmID(number, k), Repo: jmRepo, PullRequest: number, Head: "h" + strconv.Itoa(number), ReadyAt: jmAt(t, ready)}
}

// jmGroup is the identity of the build-th group of the first stay of copy k of #number.
func jmGroup(number, k, build int) string { return jmID(number, k) + "/s1/g" + strconv.Itoa(build) }

// jmJob is one job of a fixture run: its key, its check name where it is not its key, the file it
// is defined in where that is not its run's, the keys it needs, its matrix leg, its intrinsic time,
// the recorded outcomes its fit is of ("" for a job whose role gives its outcome), whether its
// selection skipped it or no recorded job gives it a template, a recorded template of its own
// where one is given, and, where set, the time before its end at which its early post's step ends
// and the time into it at which its hold step starts.
type jmJob struct {
	key, name  string
	workflow   string
	needs      []string
	matrix     []selection.MatrixValue
	work       time.Duration
	outcome    string
	fit        *capacity.JobOutcomes
	skipped    bool
	noTemplate bool
	template   *capacity.JobTemplate
	post       time.Duration
	waitAt     time.Duration
}

// jmWorld is the recorded templates and outcome fits a test's runs make.
type jmWorld struct {
	templates jobs.RecordedDurations
	outcomes  jobs.FittedOutcomes
	jobIDs    int64
}

func newJMWorld() *jmWorld {
	return &jmWorld{templates: jobs.RecordedDurations{}, outcomes: jobs.FittedOutcomes{}}
}

// run is a run of workflow for event with the jobs given, selected but where skipped, each with a
// template unless skipped or noTemplate (its own where it names one), and each with an outcome
// with a fit of one recorded job of that conclusion, or of the counts it names. A name a run of
// the test already gave a template or a fit keeps the first.
func (w *jmWorld) run(workflow, event string, specs ...jmJob) jobs.Run {
	run := jobs.Run{Workflow: workflow, Revision: jmRev, RevisionStatus: "exact", Event: event}
	for _, s := range specs {
		name := cmp.Or(s.name, s.key)
		defined := cmp.Or(s.workflow, workflow)
		job := jobs.Job{JobSelection: selection.JobSelection{Key: s.key, Name: name, Workflow: defined, Revision: jmRev,
			Matrix: s.matrix, Needs: s.needs, Status: selection.JobSelected}}
		if s.skipped {
			job.Status = selection.JobSkipped
		}
		if s.post > 0 {
			job.EarlyPost = &jobs.EarlyPost{Context: "ci-ok", Step: jmReport}
		}
		if s.waitAt > 0 || s.template != nil && defined != jmQuick {
			job.WaitStep = jmCiOkHold
			if defined == jmLarge {
				job.WaitStep = jmLargeHold
			}
		}
		run.Jobs = append(run.Jobs, job)
		key := capacity.TemplateKey{Repository: jmRepo, Workflow: workflow, Event: event, Revision: jmRev, Name: name}
		if s.skipped || s.noTemplate || len(w.templates[key]) > 0 {
			continue
		}
		template := capacity.JobTemplate{RunID: 9000, RunAttempt: 1, Name: name, Labels: []string{jmLabel}, Intrinsic: s.work}
		switch {
		case s.template != nil:
			template = *s.template
		default:
			w.jobIDs++
			template.JobID = w.jobIDs
			if s.post > 0 {
				template.Steps = append(template.Steps, capacity.TemplateStep{Name: jmReport, From: s.work - s.post, To: s.work - s.post})
			}
			if s.waitAt > 0 {
				template.Steps = append(template.Steps, capacity.TemplateStep{Name: job.WaitStep, From: s.waitAt, To: s.waitAt})
			}
		}
		w.templates[key] = []capacity.JobTemplate{template}
		fit := [3]string{jmRepo, workflow, name}
		if _, held := w.outcomes[fit]; held || s.outcome == "" && s.fit == nil {
			continue
		}
		counts := capacity.JobOutcomes{Repository: jmRepo, Workflow: workflow, Job: name}
		switch {
		case s.fit != nil:
			counts = *s.fit
			counts.Repository, counts.Workflow, counts.Job = jmRepo, workflow, name
		case s.outcome == "success":
			counts.Success = 1
		case s.outcome == "failure":
			counts.Failure = 1
		case s.outcome == "cancelled":
			counts.IndependentCancels = 1
		}
		w.outcomes[fit] = counts
	}
	return run
}

// jmPool is the pool of these runs, of the slots given: it runs jmRepo's and jmOther's jobs
// labelled jmLabel, with the competing jobs given.
func jmPool(slots int, occupied ...jobs.Occupied) jobs.Pool {
	return jobs.Pool{PoolDeclaration: capacity.PoolDeclaration{Capacity: slots, Evidence: "the tests' controlled pool",
		Labels: []string{jmLabel}, PoolID: jmPoolID, Repositories: []string{jmOther, jmRepo}}, Occupied: occupied}
}

// jmCourse is a required-check course in force from the first day's midnight, of the contexts
// given, each of GitHub Actions; no context at all is a known empty set.
func jmCourse(t *testing.T, contexts ...capacity.RequiredContext) *capacity.RequiredCheckCourse {
	t.Helper()
	return &capacity.RequiredCheckCourse{Repository: jmRepo, Branch: "main", Source: "the tests' controlled course", Digest: strings.Repeat("d", 64),
		Versions: []capacity.RequiredCheckVersion{{Version: "ruleset-1@1", From: jmAt(t, "00:00"), TimingQuality: "window_assumed", Checks: contexts}}}
}

// jmContexts is each context given, of GitHub Actions.
func jmContexts(contexts ...string) []capacity.RequiredContext {
	var out []capacity.RequiredContext
	for _, context := range contexts {
		out = append(out, capacity.RequiredContext{Context: context, AppID: 15368})
	}
	return out
}

// jmByCopy is the runs each copy's group's event starts.
func jmByCopy(runs map[string][]jobs.Run) func(sim.JobGroup) ([]jobs.Run, error) {
	return func(g sim.JobGroup) ([]jobs.Run, error) { return runs[g.Copy], nil }
}

// jmResult is a capacity run's result with every record the run made, which the test keeps whole
// through an event log of its own (sim.EventLog), as the run keeps none: its Capacity is the run's
// report beside those records.
type jmResult struct {
	sim.Result
	Capacity *jmRecords
}

// jmRecords is a capacity run's report and its records in their order.
type jmRecords struct {
	*sim.CapacityReport
	Events []sim.CapacityEvent
}

// jmRun is sim.Run of w under opts, a capacity run, with an event log of the test's own among the
// run's readers.
func jmRun(w window.Window, opts sim.Options) (jmResult, error) {
	log := &sim.EventLog{}
	options := *opts.Capacity
	options.Events = append(slices.Clone(options.Events), log)
	opts.Capacity = &options
	got, err := sim.Run(w, opts)
	if err != nil || got.Capacity == nil {
		return jmResult{Result: got}, err
	}
	return jmResult{Result: got, Capacity: &jmRecords{CapacityReport: got.Capacity, Events: log.Events}}, nil
}

// jmPlay runs w in simulated historical mode under the job model of cfg, with the world's
// templates and fits, over the copies given.
func jmPlay(t *testing.T, w window.Window, world *jmWorld, cfg jobs.Config, arrivals ...sim.CapacityArrival) (jmResult, *jobs.Model) {
	t.Helper()
	cfg.Mode, cfg.Durations, cfg.Outcomes = sim.ModeSimulatedHistorical, world.templates, world.outcomes
	model, err := jobs.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := jmRun(w, sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeSimulatedHistorical, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted,
			Conflicts: &sim.ConflictModel{Stretches: 10}, Jobs: model},
	})
	if err != nil || got.Capacity == nil {
		t.Fatalf("the capacity run: %v", err)
	}
	return got, model
}

// jmOf is each record of kind of the group named, by its group, job or check payload ("" for a run
// no group started, or a competing job).
func jmOf(got jmResult, kind sim.CapacityEventKind, group string) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && (ev.Group != nil && ev.Group.Group == group || ev.Check != nil && ev.Check.Group == group ||
			ev.Job != nil && ev.Job.Group == group) {
			out = append(out, ev)
		}
	}
	return out
}

// jmOne holds that exactly one record of kind of the group stands (of the job named, for a job's
// record), at the clock given, and answers it.
func jmOne(t *testing.T, got jmResult, kind sim.CapacityEventKind, group, name, clock string) sim.CapacityEvent {
	t.Helper()
	var records []sim.CapacityEvent
	for _, ev := range jmOf(got, kind, group) {
		if ev.Job == nil || ev.Job.Name == name {
			records = append(records, ev)
		}
	}
	if len(records) != 1 || !records[0].At.Equal(jmAt(t, clock)) {
		var at []string
		for _, ev := range records {
			at = append(at, ev.At.Format("15:04:05.9"))
		}
		t.Fatalf("%s of %s %s: %d records at %v; want one at %s", kind, group, name, len(records), at, clock)
	}
	return records[0]
}

// jmWaits is each job_wait_changed of the job named in the group named.
func jmWaits(got jmResult, group, name string) []sim.CapacityEvent {
	var instance string
	for _, ev := range jmOf(got, sim.EventJobStarted, group) {
		if ev.Job.Name == name {
			instance = ev.Job.Instance
		}
	}
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == sim.EventJobWaitChanged && ev.Wait.Instance == instance {
			out = append(out, ev)
		}
	}
	return out
}

// jmCapturedJob is the job id of a captured jobs listing of raw's (raw's testdata/captured/CAPTURED.md),
// read with raw.ParseJobs page by page, as `gh api --paginate` wrote them one after another.
func jmCapturedJob(t *testing.T, listing string, id int64) raw.Job {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "raw", "testdata", "captured", "github", listing))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	for {
		var page json.RawMessage
		if err := decoder.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", listing, err)
		}
		_, all, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatalf("%s: %v", listing, err)
		}
		if i := slices.IndexFunc(all, func(job raw.Job) bool { return job.ID == id }); i >= 0 {
			return all[i]
		}
	}
	t.Fatalf("%s holds no job %d", listing, id)
	return raw.Job{}
}

// A group passes once every required check has concluded passing, a skipped one counting as a
// pass, and fails at the first that concludes failed or cancelled, at that report; a check no job
// reports fails it at the deadline. The group of #10 is created at 10:00:10 with `lint` (5 minutes,
// to 10:05:10) and `test` (10 minutes, to 10:10:10), each required, and a deadline 30 minutes on,
// 10:30:10.
func TestAGroupOutcomeComesFromItsRequiredChecks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		lint       jmJob
		at         string
		outcome    string
		timedOut   bool
		states     []string
		conclusion []string
	}{
		{"both pass", jmJob{key: "lint", work: 5 * time.Minute, outcome: "success"}, "10:10:10", "passed", false,
			[]string{sim.CheckConcluded, sim.CheckConcluded}, []string{"success", "success"}},
		{"a failed check fails the group at its report", jmJob{key: "lint", work: 5 * time.Minute, outcome: "failure"}, "10:05:10", "failed", false,
			[]string{sim.CheckConcluded, sim.CheckPending}, []string{"failure", ""}},
		{"a cancelled check fails the group at its report", jmJob{key: "lint", work: 5 * time.Minute, outcome: "cancelled"}, "10:05:10", "failed", false,
			[]string{sim.CheckConcluded, sim.CheckPending}, []string{"cancelled", ""}},
		{"a skipped check counts as a pass", jmJob{key: "lint", skipped: true}, "10:10:10", "passed", false,
			[]string{sim.CheckConcluded, sim.CheckConcluded}, []string{"skipped", "success"}},
		{"a missing check fails the group at its deadline", jmJob{key: "build", work: 5 * time.Minute, outcome: "success"}, "10:30:10", "failed", true,
			[]string{sim.CheckMissing, sim.CheckConcluded}, []string{"", "success"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newJMWorld()
			run := world.run(jmCI, "merge_group", row.lint, jmJob{key: "test", work: 10 * time.Minute, outcome: "success"})
			got, _ := jmPlay(t, jmWindow(t, "20:00", 30, jmPull(t, 10, "10:00")), world, jobs.Config{
				Course: jmCourse(t, jmContexts("lint", "test")...), Pools: []jobs.Pool{jmPool(4)},
				Runs: jmByCopy(map[string][]jobs.Run{jmID(10, 1): {run}}),
			}, jmCopy(t, 10, 1, "10:00"))
			completed := jmOne(t, got, sim.EventGroupChecksCompleted, jmGroup(10, 1, 1), "", row.at)
			c := completed.Group
			if c.Outcome != row.outcome || c.TimedOut != row.timedOut || len(c.Checks) != 2 {
				t.Fatalf("the group completed as %+v", *c)
			}
			for i, check := range c.Checks {
				if check.State != row.states[i] || check.Conclusion != row.conclusion[i] {
					t.Errorf("the required check %s stood %s, %q; want %s, %q", check.Context, check.State, check.Conclusion, row.states[i], row.conclusion[i])
				}
			}
			if !row.timedOut && c.ResolvingEvent < 0 {
				t.Errorf("the group was resolved by no report")
			}
		})
	}
}

// Each required context maps to the job instance whose rendered check name it is, with the
// context's App, and to nothing else. The group of #10 is created at 10:00:10, with a deadline 30
// minutes on, 10:30:10.
func TestARequiredContextMapsToItsExactJob(t *testing.T) {
	t.Parallel()
	linux := []selection.MatrixValue{{Key: "os", Value: "linux"}, {Key: "arch", Value: "amd64"}}
	mac := []selection.MatrixValue{{Key: "os", Value: "mac"}, {Key: "arch", Value: "arm64"}}
	for _, row := range []struct {
		name     string
		contexts []capacity.RequiredContext
		runs     func(w *jmWorld) []jobs.Run
		at       string
		outcome  string
		jobs     []string
		state    string
	}{
		// The mac leg fails at 10:05:10 and decides nothing; the linux leg passes at 10:10:10.
		{"a matrix leg's context maps to that leg alone", jmContexts("test (linux, amd64)"), func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group",
				jmJob{key: "test", name: "test (linux, amd64)", matrix: linux, work: 10 * time.Minute, outcome: "success"},
				jmJob{key: "test", name: "test (mac, arm64)", matrix: mac, work: 5 * time.Minute, outcome: "failure"})}
		}, "10:10:10", "passed", []string{"test (linux, amd64)"}, sim.CheckConcluded},
		// The called job passes at 10:10:10; its sibling leg's failure at 10:05:10 decides nothing.
		{"a reusable workflow's job maps by its caller's prefix", jmContexts("dispatch-browser / alone (chromium-alone)"), func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group",
				jmJob{key: "dispatch-browser/alone", name: "dispatch-browser / alone (chromium-alone)", workflow: ".github/workflows/dispatch-browser.yaml",
					work: 10 * time.Minute, outcome: "success"},
				jmJob{key: "dispatch-browser/alone", name: "dispatch-browser / alone (firefox-alone)", workflow: ".github/workflows/dispatch-browser.yaml",
					work: 5 * time.Minute, outcome: "failure"})}
		}, "10:10:10", "passed", []string{"dispatch-browser / alone (chromium-alone)"}, sim.CheckConcluded},
		// `build` passes at 10:05:10, but its check run is GitHub Actions', not App 999's.
		{"a context of another App is missing", []capacity.RequiredContext{{Context: "build", AppID: 999}}, func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group", jmJob{key: "build", work: 5 * time.Minute, outcome: "success"})}
		}, "10:30:10", "failed", nil, sim.CheckMissing},
		{"a context no job matches stays missing until the deadline", jmContexts("docs"), func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group", jmJob{key: "build", work: 5 * time.Minute, outcome: "success"})}
		}, "10:30:10", "failed", nil, sim.CheckMissing},
		// Both `lint` jobs pass at 10:05:10; neither is chosen, so the context stays missing.
		{"a context two jobs match chooses neither", jmContexts("lint"), func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group", jmJob{key: "lint", work: 5 * time.Minute, outcome: "success"}),
				w.run(jmQuick, "merge_group", jmJob{key: "lint", work: 5 * time.Minute, outcome: "success"})}
		}, "10:30:10", "failed", []string{"lint", "lint"}, sim.CheckMissing},
		{"a similar name is no match", jmContexts("ci-ok"), func(w *jmWorld) []jobs.Run {
			return []jobs.Run{w.run(jmCI, "merge_group", jmJob{key: "ci-ok-report", work: 5 * time.Minute, outcome: "success"})}
		}, "10:30:10", "failed", nil, sim.CheckMissing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newJMWorld()
			got, _ := jmPlay(t, jmWindow(t, "20:00", 30, jmPull(t, 10, "10:00")), world, jobs.Config{
				Course: jmCourse(t, row.contexts...), Pools: []jobs.Pool{jmPool(4)},
				Runs: jmByCopy(map[string][]jobs.Run{jmID(10, 1): row.runs(world)}),
			}, jmCopy(t, 10, 1, "10:00"))
			g := jmGroup(10, 1, 1)
			created := jmOne(t, got, sim.EventGroupCreated, g, "", "10:00:10").Group.Checks[0]
			var names []string
			for _, id := range created.Jobs {
				names = append(names, id[strings.LastIndex(id, "|")+1:])
			}
			if !slices.Equal(names, row.jobs) || created.Ambiguous != (len(row.jobs) > 1) {
				t.Fatalf("the context maps to %v (ambiguous %t); want %v", created.Jobs, created.Ambiguous, row.jobs)
			}
			completed := jmOne(t, got, sim.EventGroupChecksCompleted, g, "", row.at)
			if completed.Group.Outcome != row.outcome || completed.Group.Checks[0].State != row.state || completed.Group.TimedOut != (row.outcome == "failed") {
				t.Fatalf("the group completed as %+v", *completed.Group)
			}
			named := slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool {
				return strings.Contains(s, created.Context) && len(created.Jobs) == 2 && strings.Contains(s, created.Jobs[0]) && strings.Contains(s, created.Jobs[1])
			})
			if named != created.Ambiguous {
				t.Fatalf("the run's incomplete inputs %v; an ambiguous mapping names its context and both jobs, no other does", got.Capacity.Incomplete)
			}
			if row.outcome == "failed" {
				for _, ev := range got.Capacity.Events {
					if ev.Kind == sim.EventQueueStayEnded && ev.Stay.Stay == jmID(10, 1)+"/s1" && ev.Stay.RunCause != raw.RemovalFailedChecks {
						t.Fatalf("the copy left with the cause %s", ev.Stay.RunCause)
					}
				}
			}
		})
	}
}

// jmCIWorkflow is a ci.yaml of the recorded shape: `build` posts a failing ci-ok from its last
// step, and ci-ok, which needs `build` and `test`, holds a failing verdict.
const jmCIWorkflow = `name: CI
on:
  merge_group:
    types: [checks_requested]
jobs:
  build:
    runs-on: ubuntu-24.04-arm
    steps:
      - run: make build
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
  test:
    runs-on: ubuntu-24.04-arm
    steps:
      - run: make test
  ci-ok:
    needs: [build, test]
    if: ${{ always() }}
    runs-on: ubuntu-24.04-arm
    steps:
      - name: Judge every job of this run
        run: .github/scripts/ci-ok.sh
      - name: Hold a failing verdict until this group is the front of the queue
        run: .github/scripts/ci-ok-hold.sh
`

// ci-ok's verdict is its selected dependencies': a failed one fails it, an unselected one skipped
// does not, and a selected one with no attempt is missing, never skipped, so ci-ok never runs and
// the group fails at its deadline. The run is planned from ci.yaml's definitions: `build` posts
// early from its last step and ci-ok holds a failing verdict. The group of #10 is created at
// 10:00:10, the front at once, and `build` runs 5 minutes, to 10:05:10. Where it fails, its early
// post 5 s before its end fails the group at 10:05:05; `test` runs 10 minutes, to 10:10:10, and
// ci-ok starts then, and ends with a failing verdict. Where `test` is skipped, it ends at the
// group's start with no runner, ci-ok starts when `build` ends, at 10:05:10, and passes 7 s later,
// at 10:05:17. Where `test` has no attempt, ci-ok never starts, and the deadline 30 minutes after
// the creation, 10:30:10, fails the group with ci-ok pending.
func TestCiOkFollowsItsSelectedDependencies(t *testing.T) {
	t.Parallel()
	definition, err := selection.ParseWorkflow(jmCI, []byte(jmCIWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name       string
		build      string
		testStatus string
		noTemplate bool
		verdict    string
		completed  string
		outcome    string
	}{
		{"a failed selected dependency fails the verdict", "failure", selection.JobSelected, false, "failure", "10:05:05", "failed"},
		{"an unselected dependency skipped does not", "success", selection.JobSkipped, false, "success", "10:05:17", "passed"},
		{"a selected dependency with no attempt is missing", "success", selection.JobSelected, true, "", "10:30:10", "failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sel := selection.Selection{Workflow: jmCI, Revision: jmRev, Status: selection.StatusRun, Jobs: []selection.JobSelection{
				{Key: "build", Name: "build", Workflow: jmCI, Revision: jmRev, Status: selection.JobSelected},
				{Key: "test", Name: "test", Workflow: jmCI, Revision: jmRev, Status: row.testStatus},
				{Key: "ci-ok", Name: "ci-ok", Workflow: jmCI, Revision: jmRev, Needs: []string{"build", "test"}, Status: selection.JobSelected},
			}}
			run, err := jobs.PlanRun(sel, "exact", "merge_group", 0, map[string]*selection.Workflow{jmCI: definition})
			if err != nil {
				t.Fatal(err)
			}
			if post := run.Jobs[0].EarlyPost; post == nil || post.Context != "ci-ok" || post.Step != jmReport || run.Jobs[1].EarlyPost != nil {
				t.Fatalf("the plan's early posts: %+v, %+v", run.Jobs[0].EarlyPost, run.Jobs[1].EarlyPost)
			}
			if run.Jobs[2].WaitStep != jmCiOkHold || run.Jobs[0].WaitStep != "" {
				t.Fatalf("the plan's wait steps: %q, %q", run.Jobs[0].WaitStep, run.Jobs[2].WaitStep)
			}
			world := newJMWorld()
			world.run(jmCI, "merge_group",
				jmJob{key: "build", work: 5 * time.Minute, outcome: row.build, post: 5 * time.Second},
				jmJob{key: "test", work: 10 * time.Minute, outcome: "success", skipped: row.testStatus == selection.JobSkipped, noTemplate: row.noTemplate},
				jmJob{key: "ci-ok", work: 7 * time.Second, waitAt: 5 * time.Second})
			got, _ := jmPlay(t, jmWindow(t, "20:00", 30, jmPull(t, 10, "10:00")), world, jobs.Config{
				Course: jmCourse(t, jmContexts("ci-ok")...), Pools: []jobs.Pool{jmPool(4)},
				Runs: jmByCopy(map[string][]jobs.Run{jmID(10, 1): {run}}),
			}, jmCopy(t, 10, 1, "10:00"))
			g := jmGroup(10, 1, 1)
			completed := jmOne(t, got, sim.EventGroupChecksCompleted, g, "", row.completed)
			if completed.Group.Outcome != row.outcome || completed.Group.TimedOut != row.noTemplate {
				t.Fatalf("the group completed as %+v", *completed.Group)
			}
			verdicts := slices.DeleteFunc(jmOf(got, sim.EventJobEnded, g), func(ev sim.CapacityEvent) bool { return ev.Job.Name != "ci-ok" })
			if row.noTemplate {
				if len(verdicts) != 0 || len(slices.DeleteFunc(jmOf(got, sim.EventJobReady, g), func(ev sim.CapacityEvent) bool { return ev.Job.Name != "ci-ok" })) != 0 {
					t.Fatalf("ci-ok ran though a job it needs has no attempt")
				}
				if tests := slices.DeleteFunc(jmOf(got, sim.EventJobEnded, g), func(ev sim.CapacityEvent) bool { return ev.Job.Name != "test" }); len(tests) != 0 {
					t.Fatalf("the dependency with no attempt ended as %+v", *tests[0].Job)
				}
				if completed.Group.Checks[0].State != sim.CheckPending ||
					!slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool { return strings.Contains(s, "|test has no attempt") }) {
					t.Fatalf("ci-ok stood %s; the run's incomplete inputs %v", completed.Group.Checks[0].State, got.Capacity.Incomplete)
				}
				return
			}
			if len(verdicts) != 1 || verdicts[0].Job.Outcome != row.verdict {
				t.Fatalf("ci-ok ended %d times; want once, %s", len(verdicts), row.verdict)
			}
		})
	}
}

// A course that was not collected is no empty set: the run plays on, `build` ends at 10:05:10, no
// group resolves by its checks and the result is incomplete with required_checks_not_collected,
// with a null digest. A course read as an empty set completes the group's checks at its creation,
// 10:00:10, and it merges 13.5 s later, at 10:00:23.5, with the course's digest and version named.
func TestAMissingRequiredCheckCourseIsNotAnEmptySet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		course *capacity.RequiredCheckCourse
	}{
		{"absent", nil},
		{"read as empty", jmCourse(t)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newJMWorld()
			run := world.run(jmCI, "merge_group", jmJob{key: "build", work: 5 * time.Minute, outcome: "success"})
			got, model := jmPlay(t, jmWindow(t, "20:00", 30, jmPull(t, 10, "10:00")), world, jobs.Config{
				Course: row.course, Pools: []jobs.Pool{jmPool(1)}, Runs: jmByCopy(map[string][]jobs.Run{jmID(10, 1): {run}}),
			}, jmCopy(t, 10, 1, "10:00"))
			g := jmGroup(10, 1, 1)
			jmOne(t, got, sim.EventJobEnded, g, "build", "10:05:10")
			created := jmOne(t, got, sim.EventGroupCreated, g, "", "10:00:10").Group
			notCollected := slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool { return strings.HasPrefix(s, capacity.RequiredChecksNotCollected) })
			completed := jmOf(got, sim.EventGroupChecksCompleted, g)
			if row.course == nil {
				if !notCollected || model.RequiredCheckDigest() != nil || created.ChecksDigest != "" || created.ChecksVersion != "" ||
					len(completed) != 0 || len(jmOf(got, sim.EventGroupMerged, g)) != 0 {
					t.Fatalf("incomplete %v, digest %v, created %+v, %d completions", got.Capacity.Incomplete, model.RequiredCheckDigest(), *created, len(completed))
				}
				return
			}
			digest := model.RequiredCheckDigest()
			if notCollected || digest == nil || *digest != row.course.Digest || created.ChecksDigest != row.course.Digest || created.ChecksVersion != "ruleset-1@1" ||
				len(completed) != 1 || !completed[0].At.Equal(jmAt(t, "10:00:10")) || completed[0].Group.Outcome != "passed" || completed[0].Group.ResolvingEvent != -1 {
				t.Fatalf("incomplete %v, digest %v, created %+v, completions %+v", got.Capacity.Incomplete, digest, *created, completed)
			}
			jmOne(t, got, sim.EventGroupMerged, g, "", "10:00:23.5")
		})
	}
}

// A hold instance runs its source job's intrinsic duration plus the wait the simulated queue
// gives it. Its template is the captured ci-ok job 146055700627: 11:04:57 to 11:10:08, 311 s, of
// which its hold ran 11:05:02 to 11:10:06, 304 s, so 7 s is intrinsic, 5 s of it before the hold
// and 2 s after. #20's group, created at 10:00:10 behind #10's, fails `build-b` at 10:05:10; its
// ci-ok starts then, its verdict failing, and holds from 10:05:15. #10's ci-ok of 1,191.5 s ends at
// 10:20:01.5, its group merges 13.5 s later, at 10:20:15, and #20's hold ends there, 900 s after it
// began: ci-ok ends at 10:20:17, 907 s after its start.
func TestAnInstanceRunsItsIntrinsicTimePlusItsModeledWait(t *testing.T) {
	t.Parallel()
	template, err := capacity.TemplateOf(jmCapturedJob(t, "jobs-legion-47635913693.json", 146055700627), []string{jmCiOkHold, jmLargeHold})
	if err != nil || template.Intrinsic != 7*time.Second {
		t.Fatalf("the captured job's template: %+v, %v", template, err)
	}
	world := newJMWorld()
	a := world.run(jmQuick, "merge_group", jmJob{key: "ci-ok", work: 1191500 * time.Millisecond, outcome: "success"})
	b := world.run(jmCI, "merge_group", jmJob{key: "build-b", work: 5 * time.Minute, outcome: "failure"},
		jmJob{key: "ci-ok", needs: []string{"build-b"}, template: &template})
	got, _ := jmPlay(t, jmWindow(t, "20:00", 180, jmPull(t, 10, "10:00"), jmPull(t, 20, "10:00")), world, jobs.Config{
		Course: jmCourse(t, jmContexts("ci-ok")...), Pools: []jobs.Pool{jmPool(3)},
		Runs: jmByCopy(map[string][]jobs.Run{jmID(10, 1): {a}, jmID(20, 1): {b}}),
	}, jmCopy(t, 10, 1, "10:00"), jmCopy(t, 20, 1, "10:00"))
	g := jmGroup(20, 1, 1)
	started := jmOne(t, got, sim.EventJobStarted, g, "ci-ok", "10:05:10")
	ended := jmOne(t, got, sim.EventJobEnded, g, "ci-ok", "10:20:17")
	if took := ended.At.Sub(started.At); took != template.Intrinsic+900*time.Second {
		t.Fatalf("the instance ran %s; want its intrinsic %s and its 900 s wait", took, template.Intrinsic)
	}
	if source := ended.Job.Source; source == nil || source.JobID != 146055700627 || source.RunID != 47635913693 || source.RunAttempt != 1 ||
		ended.Job.Intrinsic != 7*time.Second || ended.Job.DurationSource != jobs.DecisionRecordedTemplate {
		t.Fatalf("the instance names its work as %+v", *ended.Job)
	}
	waits := jmWaits(got, g, "ci-ok")
	if len(waits) != 2 || !waits[0].At.Equal(jmAt(t, "10:05:15")) || !waits[1].At.Equal(jmAt(t, "10:20:15")) || waits[1].At.Sub(waits[0].At) != 900*time.Second {
		t.Fatalf("the hold changed at %+v", waits)
	}
}

// The large pull request's hold is a state wait, not a duration. Its template is the captured
// large-pr-lanes.yaml ci-ok job 146177368442: 17:50:54 to 19:19:21, 5,307 s, of which the hold ran
// 17:50:58 to 19:19:18, 5,300 s, so 7 s is intrinsic, 4 s before the hold and 3 s after. The copy's
// approval at 10:00 starts the run: ci-ok and `approval / build` start there, and the hold's step
// begins at 10:00:04. `approval / build` runs 607 s and `approval / ci-ok` 7 s after it, so the
// verdict completes at 10:10:14, 610 s after the step's start: the hold reads at 0, 60, …, 600 s and
// finds it open, and at 660 s (10:11:04), the twelfth read, finds it passed and ends; ci-ok ends at
// 10:11:07 and reports its ci-ok once. A verdict that never completes holds the job until its
// timeout-minutes, 180 minutes after its start, 13:00, after 180 reads.
func TestTheLargePullRequestHoldIsAStateWait(t *testing.T) {
	t.Parallel()
	template, err := capacity.TemplateOf(jmCapturedJob(t, "jobs-large-hold-47679617585.json", 146177368442), []string{jmCiOkHold, jmLargeHold})
	if err != nil || template.Intrinsic != 7*time.Second {
		t.Fatalf("the captured job's template: %+v, %v", template, err)
	}
	if i := slices.IndexFunc(template.Steps, func(s capacity.TemplateStep) bool { return s.Name == jmLargeHold }); i < 0 ||
		template.Steps[i].From != 4*time.Second || template.Steps[i].To != 4*time.Second {
		t.Fatalf("the template's steps %+v; want the hold at 4 s, of no length", template.Steps)
	}
	for _, row := range []struct {
		name       string
		noTemplate bool
		reads      int
		ends       string
		conclusion string
		job        string
	}{
		{"the verdict completes 610 s after the step starts", false, 12, "10:11:04", "success", "10:11:07"},
		{"a verdict that never completes", true, 180, "13:00", "cancelled", "13:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newJMWorld()
			lanes := world.run(jmLarge, "pull_request_review", jmJob{key: "ci-ok", template: &template},
				jmJob{key: "approval/build", name: "approval / build", workflow: jmCI, work: 607 * time.Second, outcome: "success", noTemplate: row.noTemplate},
				jmJob{key: "approval/ci-ok", name: "approval / ci-ok", workflow: jmCI, needs: []string{"approval/build"}, work: 7 * time.Second})
			trigger := jobs.Trigger{At: jmAt(t, "10:00"), Repo: jmRepo, Copy: jmID(10, 1), ID: "pr_event:" + jmID(10, 1) + "@10:00", Runs: []jobs.Run{lanes}}
			got, _ := jmPlay(t, jmWindow(t, "20:00", 180, jmPull(t, 10, "10:00")), world, jobs.Config{
				Course: jmCourse(t, jmContexts("ci-ok")...), Pools: []jobs.Pool{jmPool(3)}, Runs: jmByCopy(nil), Triggered: []jobs.Trigger{trigger},
			}, jmCopy(t, 10, 1, "10:00"))
			var reads []sim.CapacityEvent
			for _, ev := range jmWaits(got, "", "ci-ok") {
				if ev.Wait.Read > 0 {
					reads = append(reads, ev)
				}
			}
			for i, ev := range reads {
				if want := jmAt(t, "10:00:04").Add(time.Duration(i) * time.Minute); ev.Wait.Read != i+1 || !ev.At.Equal(want) {
					t.Fatalf("read %d at %s; want read %d at %s", ev.Wait.Read, ev.At.Format("15:04:05"), i+1, want.Format("15:04:05"))
				}
			}
			waits := jmWaits(got, "", "ci-ok")
			last := waits[len(waits)-1]
			if len(reads) != row.reads || !last.At.Equal(jmAt(t, row.ends)) || last.Wait.Waiting {
				t.Fatalf("%d reads, the hold's last change %+v at %s; want %d reads and its end at %s", len(reads), *last.Wait, last.At, row.reads, row.ends)
			}
			started := jmOne(t, got, sim.EventJobStarted, "", "ci-ok", "10:00")
			ended := jmOne(t, got, sim.EventJobEnded, "", "ci-ok", row.job)
			if ended.Job.Outcome != row.conclusion || ended.Job.Slot != started.Job.Slot || ended.Job.Source.JobID != 146177368442 {
				t.Fatalf("ci-ok started as %+v and ended as %+v", *started.Job, *ended.Job)
			}
			if reports := jmOf(got, sim.EventCheckReported, ""); len(reports) != 1 || !reports[0].At.Equal(jmAt(t, row.job)) || reports[0].Check.Conclusion != row.conclusion {
				t.Fatalf("the run's check reports: %+v", reports)
			}
		})
	}
}

// No pool ever runs more jobs than it has slots, and its jobs take free slots in the order they
// became ready, then by identity, over a fixture week: each day's ready pull request arrives at
// 10:00 as eight copies, each copy's group runs `lint` (3 minutes), `unit` (12 minutes, after
// lint, failing one time in four by its own draw), `e2e` (20 minutes) and ci-ok, on six slots that
// a competing repository also takes, three of its jobs from 10:05 to 10:45 and six from 14:00 to
// 14:20 each day, and one from 07:30 to 08:30 of the first day, running at the run's start at
// 08:00, which holds its slot from there to its recorded end. The bound and the order are read
// back from the run's own records, apart from the model, in the order the run made them: each job
// that became ready, and each start and end of a slot. A job that takes a slot is the first, by
// ready moment and identity, of the jobs ready then. As every target-load fixture does, the week
// carries the reader App's reading and result windows, which its cohort week holds.
func TestOccupancyNeverPassesThePool(t *testing.T) {
	t.Parallel()
	const slots, days, multiplicity = 6, 7, 8
	world := newJMWorld()
	run := world.run(jmCI, "merge_group",
		jmJob{key: "lint", work: 3 * time.Minute, outcome: "success"},
		jmJob{key: "unit", needs: []string{"lint"}, work: 12 * time.Minute, fit: &capacity.JobOutcomes{Success: 3, Failure: 1}},
		jmJob{key: "e2e", work: 20 * time.Minute, outcome: "success"},
		jmJob{key: "ci-ok", needs: []string{"lint", "unit", "e2e"}, work: 7 * time.Second})
	var pulls []window.PullRequest
	var arrivals []sim.CapacityArrival
	occupied := []jobs.Occupied{{Repository: jmOther, RunID: 1, RunAttempt: 1, JobID: 1, Name: "carried in", Start: jmAt(t, "07:30"), End: jmAt(t, "08:30")}}
	runs := map[string][]jobs.Run{}
	for day := 1; day <= days; day++ {
		ready := fmt.Sprintf("%d/10:00", day)
		pulls = append(pulls, jmPull(t, 100+day, ready))
		for k := 1; k <= multiplicity; k++ {
			arrivals = append(arrivals, jmCopy(t, 100+day, k, ready))
			runs[jmID(100+day, k)] = []jobs.Run{run}
		}
		for i, burst := range []struct {
			from, to string
			jobs     int
		}{{"10:05", "10:45", 3}, {"14:00", "14:20", 6}} {
			for j := range burst.jobs {
				occupied = append(occupied, jobs.Occupied{Repository: jmOther, RunID: int64(day*10 + i), RunAttempt: 1, JobID: int64(day*100 + i*10 + j),
					Name: "competing", Start: jmAt(t, fmt.Sprintf("%d/%s", day, burst.from)), End: jmAt(t, fmt.Sprintf("%d/%s", day, burst.to))})
			}
		}
	}
	got, _ := jmPlay(t, jmWindow(t, "8/00:00", 180, pulls...), world, jobs.Config{
		Course: jmCourse(t, jmContexts("ci-ok")...), Pools: []jobs.Pool{jmPool(slots, occupied...)}, Runs: jmByCopy(runs),
	}, arrivals...)
	type ready struct {
		at time.Time
		id string
	}
	before := func(a, b ready) bool { return a.at.Before(b.at) || a.at.Equal(b.at) && a.id < b.id }
	holders := map[string]string{}
	waiting := map[string]ready{}
	running, waited, most, starts := 0, 0, 0, 0
	for _, ev := range got.Capacity.Events {
		if ev.Job == nil || ev.Job.Pool != jmPoolID {
			continue
		}
		switch ev.Kind {
		case sim.EventJobReady:
			waiting[ev.Job.Instance] = ready{at: ev.Job.ReadyAt, id: ev.Job.Instance}
		case sim.EventJobStarted:
			own, held := waiting[ev.Job.Instance]
			if !held {
				t.Fatalf("%s took a slot at %s and was never ready", ev.Job.Instance, ev.At)
			}
			delete(waiting, ev.Job.Instance)
			for _, other := range waiting {
				if before(other, own) {
					t.Fatalf("%s, ready at %s, took a slot at %s while %s, ready at %s, waited", own.id, own.at, ev.At, other.id, other.at)
				}
			}
			if holder, taken := holders[ev.Job.Slot]; taken {
				t.Fatalf("%s took slot %s at %s, which %s held", ev.Job.Instance, ev.Job.Slot, ev.At, holder)
			}
			holders[ev.Job.Slot] = ev.Job.Instance
			running, starts = running+1, starts+1
			most = max(most, running)
			if running > slots {
				t.Fatalf("%d jobs ran at %s on %d slots", running, ev.At, slots)
			}
			if ev.At.After(ev.Job.ReadyAt) {
				waited++
			}
		case sim.EventJobEnded:
			if holders[ev.Job.Slot] != ev.Job.Instance {
				t.Fatalf("%s freed slot %s at %s, which %q held", ev.Job.Instance, ev.Job.Slot, ev.At, holders[ev.Job.Slot])
			}
			delete(holders, ev.Job.Slot)
			running--
		}
	}
	// The week's load fills the pool and makes jobs wait for it.
	if most != slots || waited == 0 || starts < days*multiplicity*4 {
		t.Fatalf("at most %d of %d slots ran at once, %d of %d starts waited", most, slots, waited, starts)
	}
	carried := jmOne(t, got, sim.EventJobStarted, "", "carried in", "08:00")
	if ended := jmOne(t, got, sim.EventJobEnded, "", "carried in", "08:30"); ended.Job.Slot != carried.Job.Slot || !carried.Job.ReadyAt.Equal(jmAt(t, "07:30")) {
		t.Fatalf("the job running at the run's start held %+v to %+v", *carried.Job, *ended.Job)
	}
	// The week plays the target multiplicity, so it carries both of the reader App's caller kinds: a
	// reading window of each day from 03:00 to 04:00 and a result window from 03:30 to 04:00, under
	// the reader installation, each creating no content, inside the cohort week [day 1, day 8).
	var readers []capacity.BackgroundCaller
	for d := 1; d <= days; d++ {
		for _, w := range []struct {
			prefix, from string
			value        int64
		}{{capacity.ReaderReadingPrefix, "03:00", 500}, {capacity.ReaderResultsPrefix, "03:30", 50}} {
			start := jmAt(t, fmt.Sprintf("%d/%s", d, w.from))
			readers = append(readers, capacity.BackgroundCaller{BudgetOwnerID: "100000001", BudgetOwnerKind: "app_installation",
				CallerID: w.prefix + start.Format(time.RFC3339), ContentCreatingUnits: new(int64(0)), LoadRelation: capacity.RelationBounded,
				ObservedEvents: []capacity.ObservedEvent{}, RateResource: new("core"),
				Bound: &capacity.CallerBound{Interval: capacity.BoundInterval{Start: start, End: jmAt(t, fmt.Sprintf("%d/04:00", d))}, Justification: "the reading's schedule",
					Value: w.value}})
		}
	}
	windows, err := capacity.ReaderWindows(capacity.BackgroundManifest{Callers: readers}, jmAt(t, "1/00:00"), jmAt(t, "8/00:00"), "100000001")
	if err != nil || len(windows) != 2*days {
		t.Fatalf("the fixture week's reader windows are %+v (%v)", windows, err)
	}
}

// The model's recorded inputs come from a capacity input, here the policy fixtures'
// (testdata/policies/CAPTURED.md). Its templates are the jobs of cybermonklabs/legion's runs at the
// revision each ran that took a runner and concluded success or failure, every one of the first
// attempt: 62, 54 and 44 of the three merge-group runs and one of each of the three removal runs,
// 163, each its job's own; the cancelled jobs, such as 146265029626 (`dispatch-two-builds /
// dispatch-two-builds`, stopped at 22:16:19), give none, nor do the two pull_request runs, whose
// revision the input holds no selection facts to prove. Job 146263741245, `changes` of run
// 47707008048, ran from 21:59:52 to 22:00:55: 63 s, with no wait step. Its runner policy's one
// pool is cybermonklabs/legion's 360 slots, which oh-my-pi's 64 recorded jobs that took a runner
// for a recorded time also hold; a pool whose occupancy is not known is no declared pool.
func TestTheJobModelsRecordedInputsComeFromTheCapacityInput(t *testing.T) {
	t.Parallel()
	in, _, err := capacity.ReadInputs(filepath.Join("testdata", "policies", "capacity-input.json.gz"), "")
	if err != nil {
		t.Fatal(err)
	}
	templates, gaps, err := capacity.JobTemplates(in)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("the templates' gaps %+v, %v", gaps, err)
	}
	count := 0
	for key, each := range templates {
		count += len(each)
		if key.Event == "pull_request" || slices.ContainsFunc(each, func(t capacity.JobTemplate) bool { return t.JobID == 146265029626 }) {
			t.Errorf("%+v gave a template", key)
		}
	}
	changes := templates[capacity.TemplateKey{Repository: jmRepo, Workflow: jmCI, Event: "merge_group", Revision: "5e8338addc610564ecc339270667b6a5483ec8c4", Name: "changes"}]
	if count != 163 || len(changes) != 1 || changes[0].JobID != 146263741245 || changes[0].RunID != 47707008048 || changes[0].Intrinsic != 63*time.Second {
		t.Fatalf("%d templates; changes of run 47707008048 gives %+v", count, changes)
	}
	policy, _, err := capacity.ReadRunnerPolicy(filepath.Join("testdata", "policies", "runner-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	pools, gaps := jobs.PoolsOf(policy, in)
	if len(gaps) != 0 || len(pools) != 1 || pools[0].PoolID != capacity.StandardHostedPool.PoolID || pools[0].Capacity != 360 || len(pools[0].Occupied) != 64 ||
		slices.ContainsFunc(pools[0].Occupied, func(o jobs.Occupied) bool { return o.Repository != "cybermonklabs/oh-my-pi" || !o.End.After(o.Start) }) {
		t.Fatalf("the pools %+v, gaps %+v", pools, gaps)
	}
	policy.Pools[0].Status = capacity.PolicyIncomplete
	if pools, gaps := jobs.PoolsOf(policy, in); len(pools) != 0 || len(gaps) != 1 || gaps[0].Subject != "pool "+capacity.StandardHostedPool.PoolID {
		t.Fatalf("a pool of unknown occupancy gave the pools %+v and the gaps %+v", pools, gaps)
	}
	t.Run("a later attempt's job is a template, a cancelled one is not", func(t *testing.T) {
		t.Parallel()
		// A controlled merge-group run of two attempts at jmRev: its first attempt's `build` ran
		// 10:00 to 10:05, 300 s; its second attempt's `build` ran 11:00 to 11:04, 240 s, and its
		// `lint` ran 11:00 to 11:01 and was cancelled. `build` takes both, in the order of their
		// attempts, each naming its own; `lint` takes none.
		job := func(id int64, attempt int, name, from, to, conclusion string) raw.Job {
			started, completed, runner := jmAt(t, from), jmAt(t, to), "runner-1"
			return raw.Job{ID: id, Name: name, RunID: 7001, Attempt: attempt, Started: &started, Completed: &completed, Status: "completed",
				Conclusion: &conclusion, RunnerName: &runner, Labels: []string{jmLabel},
				Steps: []raw.Step{{Number: 1, Name: "Set up job", Status: "completed", Conclusion: &conclusion, Started: &started, Completed: &completed}}}
		}
		in := capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{jmRepo: {
			Coverage: &raw.CapacityCoverage{Repository: jmRepo},
			Runs:     []raw.Run{{ID: 7001, Event: "merge_group", Path: jmCI, HeadSHA: jmRev, Attempt: 2}},
			Jobs: map[int64][]raw.Job{7001: {
				job(7201, 2, "build", "11:00", "11:04", "success"), job(7202, 2, "lint", "11:00", "11:01", "cancelled"),
				job(7101, 1, "build", "10:00", "10:05", "success"),
			}},
		}}}
		templates, gaps, err := capacity.JobTemplates(in)
		if err != nil || len(gaps) != 0 {
			t.Fatalf("the templates' gaps %+v, %v", gaps, err)
		}
		key := capacity.TemplateKey{Repository: jmRepo, Workflow: jmCI, Event: "merge_group", Revision: jmRev}
		key.Name = "build"
		build := templates[key]
		key.Name = "lint"
		if len(templates) != 1 || len(build) != 2 || len(templates[key]) != 0 ||
			build[0].RunAttempt != 1 || build[0].JobID != 7101 || build[0].Intrinsic != 300*time.Second ||
			build[1].RunAttempt != 2 || build[1].JobID != 7201 || build[1].Intrinsic != 240*time.Second {
			t.Fatalf("the controlled run gave the templates %+v", templates)
		}
	})
}
