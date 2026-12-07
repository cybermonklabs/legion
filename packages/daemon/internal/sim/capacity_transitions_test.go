package sim_test

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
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

// The fixture names of the transition rows: the workflow files of their runs, the revision every
// run stands at, the runner label every job asks for and the pool that runs it with a competing
// repository, and the recorded names of the steps the job model plays.
const (
	crCI        = ".github/workflows/ci.yaml"
	crTitle     = ".github/workflows/pr-title.yaml"
	crQuick     = ".github/workflows/quick.yaml"
	crLarge     = ".github/workflows/large-pr-lanes.yaml"
	crRev       = "4444444444444444444444444444444444444444"
	crLabel     = "ubuntu-24.04-arm"
	crPoolID    = "acme-standard"
	crOther     = "acme/other"
	crReport    = "Report ci-ok when this job decides a merge-group run"
	crCiOkHold  = "Hold a failing verdict until this group is the front of the queue"
	crLargeHold = "Wait for the approval-time run's verdict and conclude as it did"
)

// crJob is one job of a fixture run: its key, its check name where it is not its key, the file it
// is defined in where that is not its run's, the keys it needs, its intrinsic time, its own
// conclusion ("" for a job whose role gives it), whether its selection skipped it or no recorded
// job gives it a template, and, where set, the time before its end at which its early post's step
// ends and the time into it at which its hold step starts.
type crJob struct {
	key, name  string
	workflow   string
	needs      []string
	work       time.Duration
	outcome    string
	skipped    bool
	noTemplate bool
	post       time.Duration
	waitAt     time.Duration
}

// crWorld is the recorded templates and outcome fits a row's runs make.
type crWorld struct {
	templates jobs.RecordedDurations
	outcomes  jobs.FittedOutcomes
	jobIDs    int64
}

func newCRWorld() *crWorld {
	return &crWorld{templates: jobs.RecordedDurations{}, outcomes: jobs.FittedOutcomes{}}
}

// run is a run of workflow for event with the jobs given, each selected but where skipped, each
// with a template (one recorded source job) unless skipped or noTemplate, and each with an outcome
// with an outcome fit of one recorded job of that conclusion. A name a run of the row already gave
// a template or a fit keeps the first.
func (w *crWorld) run(workflow, event string, specs ...crJob) jobs.Run {
	run := jobs.Run{Workflow: workflow, Revision: crRev, RevisionStatus: "exact", Event: event}
	for _, s := range specs {
		name := cmp.Or(s.name, s.key)
		defined := cmp.Or(s.workflow, workflow)
		job := jobs.Job{JobSelection: selection.JobSelection{Key: s.key, Name: name, Workflow: defined, Revision: crRev,
			Needs: s.needs, Status: selection.JobSelected}}
		if s.skipped {
			job.Status = selection.JobSkipped
		}
		if s.post > 0 {
			job.EarlyPost = &jobs.EarlyPost{Context: "ci-ok", Step: crReport}
		}
		if s.waitAt > 0 {
			job.WaitStep = crCiOkHold
			if defined == crLarge {
				job.WaitStep = crLargeHold
			}
		}
		run.Jobs = append(run.Jobs, job)
		key := capacity.TemplateKey{Repository: capRepo, Workflow: workflow, Event: event, Revision: crRev, Name: name}
		if s.skipped || s.noTemplate || len(w.templates[key]) > 0 {
			continue
		}
		w.jobIDs++
		template := capacity.JobTemplate{RunID: 9000, RunAttempt: 1, JobID: w.jobIDs, Name: name, Labels: []string{crLabel}, Intrinsic: s.work}
		if s.post > 0 {
			template.Steps = append(template.Steps, capacity.TemplateStep{Name: crReport, From: s.work - s.post, To: s.work - s.post})
		}
		if s.waitAt > 0 {
			template.Steps = append(template.Steps, capacity.TemplateStep{Name: job.WaitStep, From: s.waitAt, To: s.waitAt})
		}
		w.templates[key] = []capacity.JobTemplate{template}
		fit := [3]string{capRepo, workflow, name}
		if _, held := w.outcomes[fit]; s.outcome == "" || held {
			continue
		}
		counts := capacity.JobOutcomes{Repository: capRepo, Workflow: workflow, Job: name}
		switch s.outcome {
		case "success":
			counts.Success = 1
		case "failure":
			counts.Failure = 1
		case "cancelled":
			counts.IndependentCancels = 1
		}
		w.outcomes[fit] = counts
	}
	return run
}

// crPool is the pool of these rows, of the slots given: it runs capRepo's and crOther's jobs
// labelled crLabel, with the competing jobs given.
func crPool(slots int, occupied ...jobs.Occupied) jobs.Pool {
	return jobs.Pool{PoolDeclaration: capacity.PoolDeclaration{Capacity: slots, Evidence: "the rows' controlled pool",
		Labels: []string{crLabel}, PoolID: crPoolID, Repositories: []string{capRepo, crOther}}, Occupied: occupied}
}

// crCourse is a required-check course in force from the fixtures' midnight, of the contexts given,
// each of GitHub Actions; no context at all is a known empty set.
func crCourse(t *testing.T, contexts ...string) *capacity.RequiredCheckCourse {
	t.Helper()
	version := capacity.RequiredCheckVersion{Version: "ruleset-1@1", From: capAt(t, "00:00"), TimingQuality: "window_assumed"}
	for _, context := range contexts {
		version.Checks = append(version.Checks, capacity.RequiredContext{Context: context, AppID: 15368})
	}
	return &capacity.RequiredCheckCourse{Repository: capRepo, Branch: "main", Source: "the rows' controlled course",
		Digest: strings.Repeat("e", 64), Versions: []capacity.RequiredCheckVersion{version}}
}

// crWindow is capWindow with the check response timeout given, in minutes.
func crWindow(t *testing.T, timeout int, pulls ...window.PullRequest) window.Window {
	t.Helper()
	w := capWindow(t, pulls...)
	w.Repositories[capRepo].QueueSettings[0].Params.CheckResponseTimeoutMinutes = timeout
	return w
}

// crByCopy is the runs each copy's group's event starts.
func crByCopy(runs map[string][]jobs.Run) func(sim.JobGroup) ([]jobs.Run, error) {
	return func(g sim.JobGroup) ([]jobs.Run, error) { return runs[g.Copy], nil }
}

// crPlay runs w in simulated historical mode under the job model of cfg, with the world's
// templates and fits, over the copies given.
func crPlay(t *testing.T, w window.Window, world *crWorld, cfg jobs.Config, arrivals ...sim.CapacityArrival) (sim.Result, *jobs.Model) {
	t.Helper()
	cfg.Mode, cfg.Durations, cfg.Outcomes = sim.ModeSimulatedHistorical, world.templates, world.outcomes
	model, err := jobs.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return capRun(t, w, sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeSimulatedHistorical, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted,
			Conflicts: capModel(0), Jobs: model},
	}), model
}

// crGroup is the identity of the build-th group of the first stay of copy k of #number.
func crGroup(number, k, build int) string {
	return capID(number, k) + "/s1/g" + strconv.Itoa(build)
}

// crAt is the moment of the fixtures' day the clock names, as a moment a record carries.
func crAt(t *testing.T, clock string) time.Time {
	t.Helper()
	return capAt(t, clock)
}

// crJobs is each record of kind of a job named name in the group named ("" for a run no group
// started), in the run's order.
func crJobs(got sim.Result, kind sim.CapacityEventKind, group, name string) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Job != nil && ev.Job.Group == group && ev.Job.Name == name {
			out = append(out, ev)
		}
	}
	return out
}

// crJobAt holds that the job named in the group has exactly one record of kind, at the clock given,
// and answers it.
func crJobAt(t *testing.T, got sim.Result, kind sim.CapacityEventKind, group, name, clock string) sim.CapacityEvent {
	t.Helper()
	records := crJobs(got, kind, group, name)
	if len(records) != 1 || !records[0].At.Equal(crAt(t, clock)) {
		t.Fatalf("%s of %s in %s: %d records %v; want one at %s; the run's records:\n%s", kind, name, group, len(records), crMoments(records), clock, crShow(got))
	}
	return records[0]
}

// crOf is each record of kind whose payload is of the group named.
func crOf(got sim.Result, kind sim.CapacityEventKind, group string) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && (ev.Group != nil && ev.Group.Group == group || ev.Check != nil && ev.Check.Group == group) {
			out = append(out, ev)
		}
	}
	return out
}

// crPlace is the place of the record among the run's records.
func crPlace(got sim.Result, ev sim.CapacityEvent) int {
	for i := range got.Capacity.Events {
		if same := got.Capacity.Events[i]; same.Kind == ev.Kind && same.At.Equal(ev.At) && same.Job == ev.Job && same.Group == ev.Group &&
			same.Check == ev.Check && same.Wait == ev.Wait && same.Conflict == ev.Conflict && same.Run == ev.Run {
			return i
		}
	}
	return -1
}

// crWaits is each job_wait_changed of the instance whose check name and group are given.
func crWaits(got sim.Result, group, name string) []sim.CapacityEvent {
	var instance string
	for _, ev := range got.Capacity.Events {
		if ev.Kind == sim.EventJobStarted && ev.Job.Group == group && ev.Job.Name == name {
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

// crMoments is the records' moments as clocks.
func crMoments(records []sim.CapacityEvent) []string {
	var out []string
	for _, ev := range records {
		out = append(out, ev.At.UTC().Format("15:04:05.9"))
	}
	return out
}

// crShow is the run's records as a person reads them, one a line, with the job model's.
func crShow(got sim.Result) string {
	var b strings.Builder
	for i, ev := range got.Capacity.Events {
		fmt.Fprintf(&b, "%d %s %s %s", i, ev.At.UTC().Format("15:04:05.9"), ev.Kind, ev.Copy)
		switch {
		case ev.Job != nil:
			fmt.Fprintf(&b, " job=%s slot=%s outcome=%s", ev.Job.Instance, ev.Job.Slot, ev.Job.Outcome)
		case ev.Wait != nil:
			fmt.Fprintf(&b, " wait=%s state=%s waiting=%t read=%d", ev.Wait.Instance, ev.Wait.State, ev.Wait.Waiting, ev.Wait.Read)
		case ev.Check != nil:
			fmt.Fprintf(&b, " check=%s/%s %s by %s", ev.Check.Group, ev.Check.Context, ev.Check.Conclusion, ev.Check.Policy)
		case ev.Run != nil:
			fmt.Fprintf(&b, " run=%s outcome=%s", ev.Run.Attempt, ev.Run.Outcome)
		case ev.Group != nil:
			fmt.Fprintf(&b, " group=%s outcome=%s timed_out=%t reason=%s", ev.Group.Group, ev.Group.Outcome, ev.Group.TimedOut, ev.Group.Reason)
		case ev.Conflict != nil:
			fmt.Fprintf(&b, " question=%s point=%s reused=%t", ev.Conflict.Question, ev.Conflict.Point, ev.Conflict.Reused)
		case ev.Stay != nil:
			fmt.Fprintf(&b, " stay=%s reason=%s cause=%s", ev.Stay.Stay, ev.Stay.Reason, ev.Stay.RunCause)
		case ev.Cancel != nil:
			fmt.Fprintf(&b, " cancel=%s job=%s reason=%s rule=%s stop=%s", ev.Cancel.Attempt, ev.Cancel.Instance, ev.Cancel.Reason, ev.Cancel.Rule,
				ev.Cancel.StopAt.UTC().Format("15:04:05.9"))
		case ev.Settings != nil:
			fmt.Fprintf(&b, " settings=%s old=%v new=%v", ev.Settings.Version, ev.Settings.Old, ev.Settings.New)
		case ev.PR != nil:
			fmt.Fprintf(&b, " pr=%s %s/%s run=%d", ev.PR.SourcePR, ev.PR.Event, ev.PR.Action, ev.PR.SourceRun)
		case ev.Boundary != nil:
			fmt.Fprintf(&b, " copies=%v stays=%v groups=%v attempts=%v jobs=%+v", ev.Boundary.Copies, ev.Boundary.Stays, ev.Boundary.Groups,
				ev.Boundary.Attempts, ev.Boundary.Jobs)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// crOne holds that exactly one record of kind of the group stands, at the clock given, and
// answers it.
func crOne(t *testing.T, got sim.Result, kind sim.CapacityEventKind, group, clock string) sim.CapacityEvent {
	t.Helper()
	records := crOf(got, kind, group)
	if len(records) != 1 || !records[0].At.Equal(crAt(t, clock)) {
		t.Fatalf("%s of %s: %d records at %v; want one at %s; the run's records:\n%s", kind, group, len(records), crMoments(records), clock, crShow(got))
	}
	return records[0]
}

// TestCapacityTransitions holds the job model's transitions on sim.Run's clock, one subtest for
// each row of the timing table by its number. Every instant is worked by hand from the row's
// inputs and the GitHub rule's own lengths: a group is built 10 s after an entry or a freed build
// slot (lagStart) and 20 s after a removal (lagRebuild), and merges 13.5 s after its checks pass
// (mergeDelay).
func TestCapacityTransitions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		row  int
		test func(t *testing.T)
	}{
		{1, crGroupCreatedRow},
		{2, crReplacedBeforeEndRow},
		{3, crConclusionAtDeadlineRow},
		{4, crReplacedDeadlineRow},
		{5, crMissingContextRow},
		{6, crEarlyPostRow},
		{7, crHoldBehindFrontRow},
		{8, crSettingsAtStepRow},
		{9, crSpanEdgesRow},
		{10, crJobAtEndRow},
		{11, crReEntryAtEndRow},
		{12, crPoolRow},
		{13, crChainRow},
		{14, crScheduleRow},
		{15, crTwoCopiesRow},
		{16, crEarlyResolutionRow},
		{17, crPostBeforeEndRow},
		{18, crLengthenedHoldRow},
		{19, crRecordedJumpRow},
		{20, crCancelInProgressRow},
		{21, crPendingRow},
		{22, crSettingsClearedRow},
		{23, crCourseRow},
		{24, crLargePullRequestRow},
	} {
		t.Run(strconv.Itoa(row.row), func(t *testing.T) {
			t.Parallel()
			row.test(t)
		})
	}
}

// Row (1). The copy of #10 arrives at 10:00 and enters; its group is created at 10:00:10. Its
// `build` (10 min) is ready and takes a slot at 10:00:10 and ends at 10:10:10; ci-ok, which needs
// it, is ready and starts at 10:10:10 and ends at 10:10:17 (7 s), when its check concludes, the
// group's checks complete and the queue's step merges it 13.5 s later, at 10:10:30.5. The copy of
// #20 arrived at 10:05, and its group, built at 10:05:10 on #10's, still builds: the merge moves
// the base under it, and its conflict question is asked again at 10:10:30.5.
func crGroupCreatedRow(t *testing.T) {
	world := newCRWorld()
	runs := func() []jobs.Run {
		return []jobs.Run{world.run(crCI, "merge_group",
			crJob{key: "build", work: 10 * time.Minute, outcome: "success"},
			crJob{key: "ci-ok", needs: []string{"build"}, work: 7 * time.Second})}
	}
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20")), world, jobs.Config{
		Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(2)},
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): runs(), capID(20, 1): runs()}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:05"))
	g := crGroup(10, 1, 1)
	created := crOne(t, got, sim.EventGroupCreated, g, "10:00:10")
	// The deadline is the creation plus the 180 minutes the settings give: 13:00:10.
	if c := created.Group; c.TimeoutMinutes != 180 || !c.CheckDeadline.Equal(crAt(t, "13:00:10")) || c.ChecksDigest != strings.Repeat("e", 64) ||
		len(c.Checks) != 1 || c.Checks[0].Context != "ci-ok" || c.Checks[0].State != sim.CheckPending || len(c.Checks[0].Jobs) != 1 {
		t.Fatalf("the group's creation froze %+v", *c)
	}
	ready := crJobAt(t, got, sim.EventJobReady, g, "build", "10:00:10")
	started := crJobAt(t, got, sim.EventJobStarted, g, "build", "10:00:10")
	ended := crJobAt(t, got, sim.EventJobEnded, g, "build", "10:10:10")
	if started.Job.Pool != crPoolID || started.Job.Slot == "" || !ended.Job.SlotReleased || ended.Job.Outcome != "success" {
		t.Fatalf("build started as %+v and ended as %+v", *started.Job, *ended.Job)
	}
	verdictReady := crJobAt(t, got, sim.EventJobReady, g, "ci-ok", "10:10:10")
	crJobAt(t, got, sim.EventJobStarted, g, "ci-ok", "10:10:10")
	verdictEnded := crJobAt(t, got, sim.EventJobEnded, g, "ci-ok", "10:10:17")
	if !slices.Equal(verdictReady.Job.Needs, []string{ended.Job.Instance}) || verdictEnded.Job.Outcome != "success" {
		t.Fatalf("ci-ok became ready as %+v and ended as %+v", *verdictReady.Job, *verdictEnded.Job)
	}
	check := crOne(t, got, sim.EventCheckReported, g, "10:10:17")
	completed := crOne(t, got, sim.EventGroupChecksCompleted, g, "10:10:17")
	if check.Check.Context != "ci-ok" || check.Check.Conclusion != "success" || completed.Group.Outcome != "passed" ||
		completed.Group.ResolvingEvent != crPlace(got, check) || completed.Group.Checks[0].State != sim.CheckConcluded {
		t.Fatalf("the check %+v and the completion %+v", *check.Check, *completed.Group)
	}
	merged := crOne(t, got, sim.EventGroupMerged, g, "10:10:30.5")
	var recheck []sim.CapacityEvent
	for _, ev := range capEvents(got, sim.EventConflictEvaluated, capID(20, 1)) {
		if ev.Conflict.Point == sim.PointBaseMove && ev.Conflict.Group == crGroup(20, 1, 1) {
			recheck = append(recheck, ev)
		}
	}
	if len(recheck) != 1 || !recheck[0].At.Equal(crAt(t, "10:10:30.5")) {
		t.Fatalf("the building group's base checks: %v; want one at 10:10:30.5\n%s", crMoments(recheck), crShow(got))
	}
	order := []sim.CapacityEvent{created, ready, started, ended, verdictReady, verdictEnded, check, completed, merged, recheck[0]}
	for i := 1; i < len(order); i++ {
		if crPlace(got, order[i-1]) >= crPlace(got, order[i]) {
			t.Fatalf("the %s record stands at or after the %s record that follows it\n%s", order[i-1].Kind, order[i].Kind, crShow(got))
		}
	}
}

// Row (3). The checks' deadline is 10 minutes after the group's creation at 10:00:10: 10:10:10.
// A `build` of exactly 10 minutes ends there, and its conclusion is read before the deadline
// decides: the group passes at 10:10:10 and no timeout is counted. A `build` of 10 minutes and 1 s
// is still pending at 10:10:10, and the deadline fails the group there, counted as a timeout; its
// end at 10:10:11 reports the check and resolves nothing again.
func crConclusionAtDeadlineRow(t *testing.T) {
	for _, row := range []struct {
		name     string
		work     time.Duration
		outcome  string
		timedOut bool
		state    string
	}{
		{"concluded at the deadline instant", 10 * time.Minute, "passed", false, sim.CheckConcluded},
		{"pending at the deadline instant", 10*time.Minute + time.Second, "failed", true, sim.CheckPending},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			run := world.run(crCI, "merge_group", crJob{key: "build", work: row.work, outcome: "success"})
			got, _ := crPlay(t, crWindow(t, 10, capPull(t, 10, "h10")), world, jobs.Config{
				Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
			}, capCopy(t, 10, 1, "h10", "10:00"))
			completed := crOne(t, got, sim.EventGroupChecksCompleted, crGroup(10, 1, 1), "10:10:10")
			if c := completed.Group; c.Outcome != row.outcome || c.TimedOut != row.timedOut || c.Checks[0].State != row.state {
				t.Fatalf("the group completed as %+v", *c)
			}
			if want := map[bool]int{true: 1}[row.timedOut]; got.Capacity.Timeouts != want || got.Capacity.StaleResolutions != 0 {
				t.Fatalf("%d timeouts and %d stale resolutions; want %d and none", got.Capacity.Timeouts, got.Capacity.StaleResolutions, want)
			}
		})
	}
}

// Row (4). Copies of #10 and #20 enter at 10:00, and both groups are created at 10:00:10, #20's on
// #10's, each with a deadline 30 minutes on: 10:30:10. #10's `build-a` fails at 10:05:10, its ci-ok
// at 10:05:17 fails the group, which stands at the front, so the queue removes #10 there and
// replaces #20's group; its replacement is created 20 s later, at 10:05:37, with its own deadline
// at 10:35:37. #20's `build-b` runs 40 minutes, so the replacement is still pending at 10:35:37 and
// times out there. The replaced group's deadline at 10:30:10 does nothing to it.
func crReplacedDeadlineRow(t *testing.T) {
	world := newCRWorld()
	a := world.run(crCI, "merge_group", crJob{key: "build-a", work: 5 * time.Minute, outcome: "failure"},
		crJob{key: "ci-ok", needs: []string{"build-a"}, work: 7 * time.Second})
	b := world.run(crCI, "merge_group", crJob{key: "build-b", work: 40 * time.Minute, outcome: "success"},
		crJob{key: "ci-ok", needs: []string{"build-b"}, work: 7 * time.Second})
	got, _ := crPlay(t, crWindow(t, 30, capPull(t, 10, "h10"), capPull(t, 20, "h20")), world, jobs.Config{
		Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(4)},
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {a}, capID(20, 1): {b}}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
	crOne(t, got, sim.EventGroupChecksCompleted, crGroup(10, 1, 1), "10:05:17")
	replaced := crOne(t, got, sim.EventGroupReplaced, crGroup(20, 1, 1), "10:05:17")
	replacement := crOne(t, got, sim.EventGroupCreated, crGroup(20, 1, 2), "10:05:37")
	if replaced.Group.Reason != "entry_ahead_left" || !replacement.Group.CheckDeadline.Equal(crAt(t, "10:35:37")) {
		t.Fatalf("replaced as %+v, its replacement created as %+v", *replaced.Group, *replacement.Group)
	}
	if stale := crOf(got, sim.EventGroupChecksCompleted, crGroup(20, 1, 1)); len(stale) != 0 {
		t.Fatalf("the replaced group's checks completed at %v", crMoments(stale))
	}
	completed := crOne(t, got, sim.EventGroupChecksCompleted, crGroup(20, 1, 2), "10:35:37")
	if !completed.Group.TimedOut || completed.Group.Outcome != "failed" || got.Capacity.Timeouts != 1 || got.Capacity.StaleResolutions != 0 {
		t.Fatalf("the replacement completed as %+v with %d timeouts and %d stale resolutions", *completed.Group, got.Capacity.Timeouts, got.Capacity.StaleResolutions)
	}
}

// Row (5). The course requires ci-ok and `docs`, and no job of the group's run is named `docs`.
// ci-ok concludes at 10:05:17 (a 5 min `build` from 10:00:10, then 7 s), and the group stays
// unresolved with `docs` missing until its deadline 30 minutes after its creation, 10:30:10, which
// fails it, counted as a timeout; the queue removes the copy there with the cause failed checks.
func crMissingContextRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: 5 * time.Minute, outcome: "success"},
		crJob{key: "ci-ok", needs: []string{"build"}, work: 7 * time.Second})
	got, _ := crPlay(t, crWindow(t, 30, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t, "ci-ok", "docs"), Pools: []jobs.Pool{crPool(2)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"))
	g := crGroup(10, 1, 1)
	crOne(t, got, sim.EventCheckReported, g, "10:05:17")
	completed := crOne(t, got, sim.EventGroupChecksCompleted, g, "10:30:10")
	checks := completed.Group.Checks
	if !completed.Group.TimedOut || completed.Group.Outcome != "failed" || len(checks) != 2 ||
		checks[0].State != sim.CheckConcluded || checks[1].Context != "docs" || checks[1].State != sim.CheckMissing || len(checks[1].Jobs) != 0 ||
		checks[1].Conclusion != "" || got.Capacity.Timeouts != 1 {
		t.Fatalf("the group completed as %+v, %d timeouts", *completed.Group, got.Capacity.Timeouts)
	}
	if left := capStayRecord(t, got, sim.EventQueueStayEnded, capID(10, 1)+"/s1"); !left.At.Equal(crAt(t, "10:30:10")) || left.Stay.RunCause != raw.RemovalFailedChecks {
		t.Fatalf("the stay ended at %s with %s", left.At, left.Stay.RunCause)
	}
}

// Row (6). The copy's group, created at 10:00:10, is the front at once. Its `build` fails after 5
// minutes, and its last step's early post ends 5 s before its end: the failing ci-ok is posted at
// 10:05:05, which resolves the group there, and the queue removes it. `build` holds its slot to
// 10:05:10; `test` ends at 10:20:10, so ci-ok, which needs both, starts then, its verdict fails,
// its hold begins at 10:20:15 and ends at once, the group gone, and the job ends at 10:20:17 and
// reports its own failing ci-ok, which resolves nothing again.
func crEarlyPostRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group",
		crJob{key: "build", work: 5 * time.Minute, outcome: "failure", post: 5 * time.Second},
		crJob{key: "test", work: 20 * time.Minute, outcome: "success"},
		crJob{key: "ci-ok", needs: []string{"build", "test"}, work: 7 * time.Second, waitAt: 5 * time.Second})
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(3)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"))
	g := crGroup(10, 1, 1)
	reports := crOf(got, sim.EventCheckReported, g)
	if len(reports) != 2 || !reports[0].At.Equal(crAt(t, "10:05:05")) || reports[0].Check.Policy != "early_post" ||
		!reports[1].At.Equal(crAt(t, "10:20:17")) || reports[1].Check.Policy != "hold_end" || reports[1].Check.Conclusion != "failure" {
		t.Fatalf("the group's check reports: %+v\n%s", reports, crShow(got))
	}
	completed := crOne(t, got, sim.EventGroupChecksCompleted, g, "10:05:05")
	if completed.Group.Outcome != "failed" || completed.Group.ResolvingEvent != crPlace(got, reports[0]) {
		t.Fatalf("the group completed as %+v", *completed.Group)
	}
	crOne(t, got, sim.EventGroupRemoved, g, "10:05:05")
	crJobAt(t, got, sim.EventJobEnded, g, "build", "10:05:10")
	crJobAt(t, got, sim.EventJobStarted, g, "ci-ok", "10:20:10")
	if ended := crJobAt(t, got, sim.EventJobEnded, g, "ci-ok", "10:20:17"); ended.Job.Outcome != "failure" {
		t.Fatalf("the aggregate job ended as %+v", *ended.Job)
	}
	if waits := crWaits(got, g, "ci-ok"); len(waits) != 1 || !waits[0].At.Equal(crAt(t, "10:20:15")) || waits[0].Wait.State != "group_left" || waits[0].Wait.Waiting {
		t.Fatalf("the aggregate job's hold changed at %v", waits)
	}
}

// Row (7). Copies of #10 and #20 enter at 10:00 and both groups are created at 10:00:10, #20's
// behind #10's. #20's `build-b` fails at 10:05:10; its ci-ok starts then with a failing verdict, and
// its hold begins 5 s in, at 10:05:15, behind the front. It waits until the group is the front:
// #10's `build-a` passes at 10:30:10, its ci-ok at 10:30:17, it merges 13.5 s later, at
// 10:30:30.5, and the hold ends there. Or until the group leaves: #10's `build-a` fails, its own
// verdict, at the front, ends at 10:30:17 and removes it, which replaces #20's group and ends the
// hold at 10:30:17. Or until the hold's age limit, 170 minutes from the group's creation: with
// #10's `build-a` running 4 hours, at 12:50:10. The ci-ok job ends 2 s after its hold.
func crHoldBehindFrontRow(t *testing.T) {
	for _, row := range []struct {
		name    string
		build   time.Duration
		outcome string
		timeout int
		ends    string
		state   string
		job     string
	}{
		{"the front", 30 * time.Minute, "success", 180, "10:30:30.5", "at_front", "10:30:32.5"},
		{"the group leaves", 30 * time.Minute, "failure", 180, "10:30:17", "group_left", "10:30:19"},
		{"the age limit", 4 * time.Hour, "success", 300, "12:50:10", "age_limit", "12:50:12"},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			a := world.run(crCI, "merge_group", crJob{key: "build-a", work: row.build, outcome: row.outcome},
				crJob{key: "ci-ok", needs: []string{"build-a"}, work: 7 * time.Second, waitAt: 5 * time.Second})
			b := world.run(crCI, "merge_group", crJob{key: "build-b", work: 5 * time.Minute, outcome: "failure"},
				crJob{key: "ci-ok", needs: []string{"build-b"}, work: 7 * time.Second, waitAt: 5 * time.Second})
			got, _ := crPlay(t, crWindow(t, row.timeout, capPull(t, 10, "h10"), capPull(t, 20, "h20")), world, jobs.Config{
				Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(4)},
				Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {a}, capID(20, 1): {b}}),
			}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
			g := crGroup(20, 1, 1)
			waits := crWaits(got, g, "ci-ok")
			if len(waits) != 2 || !waits[0].At.Equal(crAt(t, "10:05:15")) || waits[0].Wait.State != "behind_front" || !waits[0].Wait.Waiting ||
				!waits[1].At.Equal(crAt(t, row.ends)) || waits[1].Wait.State != row.state || waits[1].Wait.Waiting ||
				waits[0].Wait.Reason != crCI+"#ci-ok#"+crCiOkHold {
				t.Fatalf("the hold changed as %+v\n%s", waits, crShow(got))
			}
			crJobAt(t, got, sim.EventJobEnded, g, "ci-ok", row.job)
		})
	}
}

// Row (12). The pool has 360 slots. One group's 361 jobs, each 10 minutes, are all ready at its
// creation at 10:00:10: 360 take a slot there, and the 361st by identity, job-360, waits for the
// first slot freed, at 10:10:10. Then a competing repository's recorded job holds a slot from 09:55
// to 10:20: of a group's 360 jobs of 30 minutes ready at 10:00:10, 359 start there and the last,
// job-359, starts when that job's slot frees, at 10:20, before any of the group's own end at
// 10:30:10.
func crPoolRow(t *testing.T) {
	for _, row := range []struct {
		name     string
		jobs     int
		work     time.Duration
		occupied []jobs.Occupied
		last     string
	}{
		{"the 361st ready job waits", 361, 10 * time.Minute, nil, "10:10:10"},
		{"a competing job holding a slot delays one", 360, 30 * time.Minute, []jobs.Occupied{{
			Repository: crOther, RunID: 700, RunAttempt: 1, JobID: 701, Name: "competing", Start: capAt(t, "09:55"), End: capAt(t, "10:20"),
		}}, "10:20"},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			var specs []crJob
			for i := range row.jobs {
				specs = append(specs, crJob{key: fmt.Sprintf("job-%03d", i), work: row.work, outcome: "success"})
			}
			run := world.run(crCI, "merge_group", specs...)
			got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
				Course: crCourse(t), Pools: []jobs.Pool{crPool(360, row.occupied...)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
			}, capCopy(t, 10, 1, "h10", "10:00"))
			g := crGroup(10, 1, 1)
			for i := range row.jobs - 1 {
				crJobAt(t, got, sim.EventJobStarted, g, fmt.Sprintf("job-%03d", i), "10:00:10")
			}
			last := crJobAt(t, got, sim.EventJobStarted, g, fmt.Sprintf("job-%03d", row.jobs-1), row.last)
			if !last.Job.ReadyAt.Equal(crAt(t, "10:00:10")) {
				t.Fatalf("the last job was ready at %s", last.Job.ReadyAt)
			}
			if len(row.occupied) > 0 {
				competing := crJobAt(t, got, sim.EventJobStarted, "", "competing", "09:55")
				freed := crJobAt(t, got, sim.EventJobEnded, "", "competing", "10:20")
				if competing.Provenance != sim.ProvenanceRecorded || competing.Repo != crOther || !freed.Job.SlotReleased || freed.Job.Slot != last.Job.Slot {
					t.Fatalf("the competing job held %+v until %+v, and the last job took %s", *competing.Job, *freed.Job, last.Job.Slot)
				}
			}
		})
	}
}

// Row (16). The group runs ci.yaml (a 30 minute `build`, then ci-ok) and pr-title.yaml, whose
// `pr-title` fails after a minute, at 10:01:10: the group resolves there, once, failed, with ci-ok
// pending (its job mapped, no conclusion), and the queue removes it. Its deadline an hour after its
// creation, 11:00:10, does nothing; `build` runs on to 10:30:10, and ci-ok to 10:30:17, which
// reports its check.
func crEarlyResolutionRow(t *testing.T) {
	world := newCRWorld()
	ci := world.run(crCI, "merge_group", crJob{key: "build", work: 30 * time.Minute, outcome: "success"},
		crJob{key: "ci-ok", needs: []string{"build"}, work: 7 * time.Second})
	title := world.run(crTitle, "merge_group", crJob{key: "pr-title", work: time.Minute, outcome: "failure"})
	got, _ := crPlay(t, crWindow(t, 60, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t, "ci-ok", "pr-title"), Pools: []jobs.Pool{crPool(4)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {ci, title}}),
	}, capCopy(t, 10, 1, "h10", "10:00"))
	g := crGroup(10, 1, 1)
	completed := crOne(t, got, sim.EventGroupChecksCompleted, g, "10:01:10")
	checks := completed.Group.Checks
	if completed.Group.Outcome != "failed" || completed.Group.TimedOut || len(checks) != 2 ||
		checks[0].Context != "ci-ok" || checks[0].State != sim.CheckPending || checks[0].Conclusion != "" || checks[0].Report != -1 ||
		checks[1].Context != "pr-title" || checks[1].Conclusion != "failure" || got.Capacity.Timeouts != 0 {
		t.Fatalf("the group completed as %+v with %d timeouts", *completed.Group, got.Capacity.Timeouts)
	}
	crOne(t, got, sim.EventGroupRemoved, g, "10:01:10")
	crJobAt(t, got, sim.EventJobEnded, g, "build", "10:30:10")
	crJobAt(t, got, sim.EventJobEnded, g, "ci-ok", "10:30:17")
	if reports := crOf(got, sim.EventCheckReported, g); len(reports) != 2 || !reports[1].At.Equal(crAt(t, "10:30:17")) || reports[1].Check.Context != "ci-ok" {
		t.Fatalf("the group's check reports: %v", crMoments(reports))
	}
}

// Row (17). The pool has one slot. The group's `build` takes it at 10:00:10 and `lint` waits;
// `build` fails after 5 minutes, and its early post ends 5 s before its end: the failing ci-ok is
// reported at 10:05:05, and `build` holds its slot until its end at 10:05:10, when `lint` starts.
func crPostBeforeEndRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: 5 * time.Minute, outcome: "failure", post: 5 * time.Second},
		crJob{key: "lint", work: time.Minute, outcome: "success"})
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"))
	g := crGroup(10, 1, 1)
	post := crOne(t, got, sim.EventCheckReported, g, "10:05:05")
	ended := crJobAt(t, got, sim.EventJobEnded, g, "build", "10:05:10")
	started := crJobAt(t, got, sim.EventJobStarted, g, "lint", "10:05:10")
	if post.Check.Policy != "early_post" || post.Check.Instance != ended.Job.Instance || !ended.Job.SlotReleased || started.Job.Slot != ended.Job.Slot {
		t.Fatalf("the post %+v, the end %+v, the next start %+v", *post.Check, *ended.Job, *started.Job)
	}
}

// Row (18). The pool has two slots. #10's group runs a 30 minute `ci-ok` of its own workflow and
// #20's group, behind it, ci.yaml: `build-b` fails at 10:05:10, and of the two jobs that need it,
// ci-ok takes the freed slot there before `docs`, its identity first. ci-ok's hold begins at
// 10:05:15 behind the front, and holds the slot while it waits: `docs` starts only when #10's
// ci-ok frees the other one, at 10:30:10. #10's group passes then, merges at 10:30:23.5, and the
// hold ends there, the group the front; ci-ok ends 2 s later, at 10:30:25.5, and frees its slot.
func crLengthenedHoldRow(t *testing.T) {
	world := newCRWorld()
	a := world.run(crQuick, "merge_group", crJob{key: "ci-ok", work: 30 * time.Minute, outcome: "success"})
	b := world.run(crCI, "merge_group", crJob{key: "build-b", work: 5 * time.Minute, outcome: "failure"},
		crJob{key: "ci-ok", needs: []string{"build-b"}, work: 7 * time.Second, waitAt: 5 * time.Second},
		crJob{key: "docs", needs: []string{"build-b"}, work: 5 * time.Minute, outcome: "success"})
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20")), world, jobs.Config{
		Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(2)},
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {a}, capID(20, 1): {b}}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
	g := crGroup(20, 1, 1)
	waits := crWaits(got, g, "ci-ok")
	if len(waits) != 2 || !waits[0].At.Equal(crAt(t, "10:05:15")) || !waits[0].Wait.Waiting ||
		!waits[1].At.Equal(crAt(t, "10:30:23.5")) || waits[1].Wait.Waiting || waits[1].Wait.State != "at_front" {
		t.Fatalf("the hold changed as %+v\n%s", waits, crShow(got))
	}
	started := crJobAt(t, got, sim.EventJobStarted, g, "ci-ok", "10:05:10")
	ended := crJobAt(t, got, sim.EventJobEnded, g, "ci-ok", "10:30:25.5")
	docs := crJobAt(t, got, sim.EventJobStarted, g, "docs", "10:30:10")
	if started.Job.Slot != ended.Job.Slot || !ended.Job.SlotReleased || docs.Job.Slot == started.Job.Slot || !docs.Job.ReadyAt.Equal(crAt(t, "10:05:10")) {
		t.Fatalf("ci-ok held %s to %+v; docs took %+v", started.Job.Slot, *ended.Job, *docs.Job)
	}
	crOne(t, got, sim.EventGroupChecksCompleted, g, "10:30:25.5")
}

// Row (23). With no required-check course the run plays on: the group's jobs run and end (`build`
// at 10:05:10), no check resolves the group and its deadline at 10:30:10 does nothing, the course's
// digest is null, and the result is incomplete with required_checks_not_collected. With a course
// read as an empty set, the group's checks complete at its creation, 10:00:10, and it merges 13.5 s
// later, at 10:00:23.5.
func crCourseRow(t *testing.T) {
	for _, row := range []struct {
		name   string
		course *capacity.RequiredCheckCourse
	}{
		{"not collected", nil},
		{"read as an empty set", crCourse(t)},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			run := world.run(crCI, "merge_group", crJob{key: "build", work: 5 * time.Minute, outcome: "success"})
			got, model := crPlay(t, crWindow(t, 30, capPull(t, 10, "h10")), world, jobs.Config{
				Course: row.course, Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
			}, capCopy(t, 10, 1, "h10", "10:00"))
			g := crGroup(10, 1, 1)
			crJobAt(t, got, sim.EventJobEnded, g, "build", "10:05:10")
			notCollected := slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool {
				return strings.HasPrefix(s, capacity.RequiredChecksNotCollected)
			})
			completed := crOf(got, sim.EventGroupChecksCompleted, g)
			if row.course == nil {
				if !notCollected || model.RequiredCheckDigest() != nil || len(completed) != 0 || got.Capacity.Timeouts != 0 || len(capEvents(got, sim.EventGroupMerged, "")) != 0 {
					t.Fatalf("incomplete %v, digest %v, completions %v, %d timeouts", got.Capacity.Incomplete, model.RequiredCheckDigest(), crMoments(completed), got.Capacity.Timeouts)
				}
				return
			}
			if notCollected || model.RequiredCheckDigest() == nil || *model.RequiredCheckDigest() != row.course.Digest ||
				len(completed) != 1 || !completed[0].At.Equal(crAt(t, "10:00:10")) || completed[0].Group.Outcome != "passed" || completed[0].Group.ResolvingEvent != -1 {
				t.Fatalf("incomplete %v, digest %v, completions %v", got.Capacity.Incomplete, model.RequiredCheckDigest(), crShow(got))
			}
			crOne(t, got, sim.EventGroupMerged, g, "10:00:23.5")
		})
	}
}

// Row (24). The copy's trusted approval of its large-pr source at 10:00 starts large-pr-lanes.yaml's
// run there: its `ci-ok` and `approval / build` start at 10:00, and ci-ok's hold step begins 4 s in,
// at 10:00:04, reading the run's jobs then and every 60 s after. `approval / build` runs 607 s, to
// 10:10:07, and `approval / ci-ok` 7 s after it, to 10:10:14, 610 s after the hold's start: the
// hold's reads at 0, 60, …, 600 s find it open, and the twelfth, at 660 s (10:11:04), finds it
// passed and ends the hold; ci-ok ends 3 s later, at 10:11:07, holding its slot throughout, and
// reports its passing ci-ok. Where `approval / build` has no template, the verdict never comes: the
// hold reads at 0, 60, …, 10,740 s, 180 reads, and the job's timeout-minutes cut it off 180 minutes
// after its start, at 13:00, cancelled.
func crLargePullRequestRow(t *testing.T) {
	for _, row := range []struct {
		name       string
		noTemplate bool
		reads      int
		ends       string
		state      string
		conclusion string
		job        string
	}{
		{"the verdict completes", false, 12, "10:11:04", "verdict_completed", "success", "10:11:07"},
		{"the verdict never completes", true, 180, "13:00", "job_timeout", "cancelled", "13:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			lanes := world.run(crLarge, "pull_request_review",
				crJob{key: "ci-ok", work: 7 * time.Second, waitAt: 4 * time.Second},
				crJob{key: "approval/build", name: "approval / build", workflow: crCI, work: 607 * time.Second, outcome: "success", noTemplate: row.noTemplate},
				crJob{key: "approval/ci-ok", name: "approval / ci-ok", workflow: crCI, needs: []string{"approval/build"}, work: 7 * time.Second})
			trigger := jobs.Trigger{At: capAt(t, "10:00"), Repo: capRepo, Copy: capID(10, 1), ID: "pr_event:" + capID(10, 1) + "@10:00", Runs: []jobs.Run{lanes}}
			got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
				Course: crCourse(t, "ci-ok"), Pools: []jobs.Pool{crPool(3)}, Runs: crByCopy(nil), Triggered: []jobs.Trigger{trigger},
			}, capCopy(t, 10, 1, "h10", "10:00"))
			waits := crWaits(got, "", "ci-ok")
			reads := 0
			for i, ev := range waits {
				if ev.Wait.Read == 0 {
					continue
				}
				reads++
				if want := crAt(t, "10:00:04").Add(time.Duration(i) * time.Minute); !ev.At.Equal(want) || ev.Wait.Read != i+1 || ev.Wait.Reason != crLarge+"#ci-ok#"+crLargeHold {
					t.Fatalf("read %d at %s (%+v); want read %d at %s", ev.Wait.Read, ev.At.Format("15:04:05"), *ev.Wait, i+1, want.Format("15:04:05"))
				}
			}
			last := waits[len(waits)-1]
			if reads != row.reads || !last.At.Equal(crAt(t, row.ends)) || last.Wait.State != row.state || last.Wait.Waiting {
				t.Fatalf("%d reads, the last change %+v at %s; want %d reads and the hold's end at %s", reads, *last.Wait, last.At.Format("15:04:05"), row.reads, row.ends)
			}
			started := crJobAt(t, got, sim.EventJobStarted, "", "ci-ok", "10:00")
			ended := crJobAt(t, got, sim.EventJobEnded, "", "ci-ok", row.job)
			if ended.Job.Outcome != row.conclusion || ended.Job.Slot != started.Job.Slot || !ended.Job.SlotReleased {
				t.Fatalf("ci-ok started as %+v and ended as %+v", *started.Job, *ended.Job)
			}
			reports := crOf(got, sim.EventCheckReported, "")
			if len(reports) != 1 || !reports[0].At.Equal(crAt(t, row.job)) || reports[0].Check.Context != "ci-ok" || reports[0].Check.Conclusion != row.conclusion {
				t.Fatalf("the run's check reports: %+v", reports)
			}
		})
	}
}

// crAct is one act of a controlled cancellation policy with its one measured request-to-stop
// delay.
type crAct struct {
	act   string
	delay time.Duration
}

// crPolicy is a cancellation policy of the rows' repository and revision that holds each act
// given, each with its one measured delay.
func crPolicy(acts ...crAct) *capacity.CancellationPolicy {
	p := &capacity.CancellationPolicy{Workload: "historical"}
	at := capacity.RevisionActs{Repository: capRepo, Revision: crRev}
	for _, a := range acts {
		at.Acts = append(at.Acts, capacity.ActPresence{Act: a.act, Evidence: "the rows' controlled policy"})
		p.Acts = append(p.Acts, capacity.CancelActPolicy{Act: a.act, Timing: capacity.TimingMeasured,
			Observations: []capacity.StopObservation{{DelaySeconds: int64(a.delay / time.Second)}}})
	}
	p.Revisions = []capacity.RevisionActs{at}
	return p
}

// crCancels is each cancel request of kind of the attempt named.
func crCancels(got sim.Result, kind sim.CapacityEventKind, attempt string) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Cancel != nil && ev.Cancel.Attempt == attempt {
			out = append(out, ev)
		}
	}
	return out
}

// crRunAt holds that the attempt named has exactly one run record of kind, at the clock given, and
// answers it.
func crRunAt(t *testing.T, got sim.Result, kind sim.CapacityEventKind, attempt, clock string) sim.CapacityEvent {
	t.Helper()
	var records []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Run != nil && ev.Run.Attempt == attempt {
			records = append(records, ev)
		}
	}
	if len(records) != 1 || !records[0].At.Equal(crAt(t, clock)) {
		t.Fatalf("%s of %s: %d records at %v; want one at %s; the run's records:\n%s", kind, attempt, len(records), crMoments(records), clock, crShow(got))
	}
	return records[0]
}

// crAttemptJob holds that the job named of the attempt named has exactly one record of kind, at the
// clock given, and answers it.
func crAttemptJob(t *testing.T, got sim.Result, kind sim.CapacityEventKind, attempt, name, clock string) sim.CapacityEvent {
	t.Helper()
	var records []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Job != nil && ev.Job.Attempt == attempt && ev.Job.Name == name {
			records = append(records, ev)
		}
	}
	if len(records) != 1 || !records[0].At.Equal(crAt(t, clock)) {
		t.Fatalf("%s of %s in %s: %d records at %v; want one at %s; the run's records:\n%s", kind, name, attempt, len(records), crMoments(records), clock, crShow(got))
	}
	return records[0]
}

// crBoundary is the run's one boundary snapshot, which stands at the window's end, 20:00.
func crBoundary(t *testing.T, got sim.Result) *sim.BoundaryRecord {
	t.Helper()
	records := capEvents(got, sim.EventBoundarySnapshot, "")
	if len(records) != 1 || !records[0].At.Equal(crAt(t, "20:00")) || records[0].Provenance != sim.ProvenanceBoundary {
		t.Fatalf("the run made the boundary snapshots %v; want one at 20:00\n%s", crMoments(records), crShow(got))
	}
	return records[0].Boundary
}

// crTriggerAttempt is the attempt of the run of workflow the copy's event at the clock starts, as
// the job model names it: the event's identity, the workflow and the attempt's number.
func crTriggerAttempt(copyID, clock, workflow string) string {
	return "pr:" + copyID + "@" + clock + "|" + workflow + "|1"
}

// crTrigger is the copy's own event at the clock that starts the runs given.
func crTrigger(t *testing.T, copyID, clock string, runs ...jobs.Run) jobs.Trigger {
	t.Helper()
	return jobs.Trigger{At: crAt(t, clock), Repo: capRepo, Copy: copyID, ID: "pr:" + copyID + "@" + clock, Runs: runs}
}

// Row (2). The pool has one slot. Copies of #10 and #20 enter at 10:00, and both groups are
// created at 10:00:10, #20's on #10's. #10's `build` takes the slot there and fails at 10:05:10,
// which fails its group at the front; #20's `build`, ready since 10:00:10, takes the freed slot at
// once, and the queue's step then removes #10 and replaces #20's group. The replacement requests
// the cancel of #20's run (run_cancel_requested, reason group_replaced) and of its running `build`
// (job_cancel_requested) at 10:05:10, by the started act, whose one measured delay is 40 s: the
// job ends cancelled at its effective stop, 10:05:50, and holds its slot until then. The
// replacement group, created 20 s after the replacement, at 10:05:30, has its `build` ready then,
// and that job takes the freed slot at 10:05:50.
func crReplacedBeforeEndRow(t *testing.T) {
	world := newCRWorld()
	a := world.run(crCI, "merge_group", crJob{key: "build", work: 5 * time.Minute, outcome: "failure"})
	b := world.run(crQuick, "merge_group", crJob{key: "build", work: 30 * time.Minute, outcome: "success"})
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20")), world, jobs.Config{
		Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(1)}, Cancellation: crPolicy(crAct{raw.StartedAct.Name, 40 * time.Second}),
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {a}, capID(20, 1): {b}}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
	replaced, replacement := crGroup(20, 1, 1), crGroup(20, 1, 2)
	group := crOne(t, got, sim.EventGroupReplaced, replaced, "10:05:10")
	started := crJobAt(t, got, sim.EventJobStarted, replaced, "build", "10:05:10")
	runCancel := crCancels(got, sim.EventRunCancelRequested, started.Job.Attempt)
	jobCancel := crCancels(got, sim.EventJobCancelRequested, started.Job.Attempt)
	if len(runCancel) != 1 || !runCancel[0].At.Equal(crAt(t, "10:05:10")) || runCancel[0].Cancel.Reason != sim.CancelGroupReplaced ||
		runCancel[0].Cancel.Group != replaced || runCancel[0].Cancel.Rule != raw.StartedAct.Name ||
		len(jobCancel) != 1 || !jobCancel[0].At.Equal(crAt(t, "10:05:10")) || jobCancel[0].Cancel.Instance != started.Job.Instance ||
		!jobCancel[0].Cancel.StopAt.Equal(crAt(t, "10:05:50")) {
		t.Fatalf("the replacement's cancel requests: %+v and %+v\n%s", runCancel, jobCancel, crShow(got))
	}
	ended := crJobAt(t, got, sim.EventJobEnded, replaced, "build", "10:05:50")
	if e := ended.Job; e.Outcome != "cancelled" || e.CancelClass != "group_replacement" || !e.SlotReleased || e.Slot != started.Job.Slot {
		t.Fatalf("the cancelled build ended as %+v", *e)
	}
	next := crJobAt(t, got, sim.EventJobStarted, replacement, "build", "10:05:50")
	if !next.Job.ReadyAt.Equal(crAt(t, "10:05:30")) || next.Job.Slot != started.Job.Slot {
		t.Fatalf("the replacement's build started as %+v", *next.Job)
	}
	if crPlace(got, group) >= crPlace(got, runCancel[0]) || crPlace(got, runCancel[0]) >= crPlace(got, jobCancel[0]) {
		t.Fatalf("the replacement, the run's cancel and the job's cancel stand out of order\n%s", crShow(got))
	}
}

// crSettingsWindow is the window of the settings rows: the copies' pull requests, the settings in
// force from midnight, and each later version given at its moment, from the queue's history.
func crSettingsWindow(t *testing.T, first window.QueueParams, later ...window.QueueSettings) window.Window {
	t.Helper()
	w := capWindow(t, capPull(t, 10, "h10"), capPull(t, 20, "h20"))
	w.Repositories[capRepo].QueueSettings = append([]window.QueueSettings{{From: crAt(t, "00:00"), Params: &first, Source: "history"}}, later...)
	return w
}

// crSettingsChanges is each settings_changed record of the run.
func crSettingsChanges(got sim.Result) []sim.CapacityEvent {
	return capEvents(got, sim.EventSettingsChanged, "")
}

// Row (8). The queue's settings from midnight build one group at a time with a 60 minute check
// response timeout; its history changes them at 10:00:10 to two at a time with a 30 minute
// timeout, and at 10:20 to a 90 minute timeout. Copies of #10 and #20 enter at 10:00, and the
// queue's step of 10:00:10, 10 s after the entries, falls at the first change's instant: the
// change is recorded first, with the old settings and the new whole, and the step reads the new
// ones, so both groups are created at 10:00:10, of the version of 10:00:10, each with its deadline
// 30 minutes on, 10:30:10. The change of 10:20 moves neither: each group keeps the settings of
// its creation. `build` runs an hour, so at 10:30:10 #10's group times out at the front, the queue
// removes #10 and replaces #20's group, and the replacement, created 20 s later, at 10:30:30, is
// of the version of 10:20, its deadline 90 minutes on, at 12:00:30.
func crSettingsAtStepRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: time.Hour, outcome: "success"})
	first := window.QueueParams{MaxEntriesToBuild: 1, MaxEntriesToMerge: 1, MinEntriesToMerge: 1, CheckResponseTimeoutMinutes: 60}
	second, third := first, first
	second.MaxEntriesToBuild, second.CheckResponseTimeoutMinutes = 2, 30
	third.MaxEntriesToBuild, third.CheckResponseTimeoutMinutes = 2, 90
	w := crSettingsWindow(t, first,
		window.QueueSettings{From: crAt(t, "10:00:10"), Params: &second, Source: "history"},
		window.QueueSettings{From: crAt(t, "10:20"), Params: &third, Source: "history"})
	got, _ := crPlay(t, w, world, jobs.Config{
		Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(4)},
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}, capID(20, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
	changes := crSettingsChanges(got)
	if len(changes) != 2 || !changes[0].At.Equal(crAt(t, "10:00:10")) || !changes[1].At.Equal(crAt(t, "10:20")) ||
		changes[0].Settings.Old == nil || *changes[0].Settings.Old != first || changes[0].Settings.New == nil || *changes[0].Settings.New != second ||
		changes[1].Settings.Old == nil || *changes[1].Settings.Old != second || *changes[1].Settings.New != third ||
		changes[0].Settings.Version != capRepo+":main@2001-03-05T10:00:10Z" || changes[0].Settings.TimingQuality != sim.TimingExact {
		t.Fatalf("the settings changes: %+v\n%s", changes, crShow(got))
	}
	for _, copyNumber := range []int{10, 20} {
		created := crOne(t, got, sim.EventGroupCreated, crGroup(copyNumber, 1, 1), "10:00:10")
		if c := created.Group; c.Settings != second || c.SettingsVersion != changes[0].Settings.Version || c.TimeoutMinutes != 30 ||
			!c.CheckDeadline.Equal(crAt(t, "10:30:10")) || crPlace(got, created) <= crPlace(got, changes[0]) {
			t.Fatalf("the group of #%d was created as %+v", copyNumber, *c)
		}
	}
	completed := crOne(t, got, sim.EventGroupChecksCompleted, crGroup(10, 1, 1), "10:30:10")
	replacement := crOne(t, got, sim.EventGroupCreated, crGroup(20, 1, 2), "10:30:30")
	if !completed.Group.TimedOut || replacement.Group.SettingsVersion != capRepo+":main@2001-03-05T10:20:00Z" ||
		replacement.Group.Settings != third || !replacement.Group.CheckDeadline.Equal(crAt(t, "12:00:30")) {
		t.Fatalf("#10's group completed as %+v; #20's replacement was created as %+v", *completed.Group, *replacement.Group)
	}
}

// Row (22). The queue's settings from midnight build one group at a time with a 60 minute check
// response timeout, and its history clears them at 10:00:10: the ruleset holds no merge queue rule
// from then on. Copies of #10 and #20 enter at 10:00, and the queue's step of 10:00:10 falls at
// the clear's instant: the clear is recorded first, its old settings whole and its new ones null,
// and the step reads no settings, as the run's clear of a version with no parameters does, so the
// queue builds as many groups as GitHub's default lets it, and both are created at 10:00:10 with no
// settings and no check response timeout, so with no deadline, which the run names incomplete.
func crSettingsClearedRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: 10 * time.Minute, outcome: "success"})
	first := window.QueueParams{MaxEntriesToBuild: 1, MaxEntriesToMerge: 1, MinEntriesToMerge: 1, CheckResponseTimeoutMinutes: 60}
	w := crSettingsWindow(t, first, window.QueueSettings{From: crAt(t, "10:00:10"), Source: "history"})
	got, _ := crPlay(t, w, world, jobs.Config{
		Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(4)},
		Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}, capID(20, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00"))
	changes := crSettingsChanges(got)
	if len(changes) != 1 || !changes[0].At.Equal(crAt(t, "10:00:10")) || changes[0].Settings.Old == nil || *changes[0].Settings.Old != first ||
		changes[0].Settings.New != nil {
		t.Fatalf("the settings changes: %+v\n%s", changes, crShow(got))
	}
	for _, copyNumber := range []int{10, 20} {
		g := crGroup(copyNumber, 1, 1)
		created := crOne(t, got, sim.EventGroupCreated, g, "10:00:10")
		if c := created.Group; c.Settings != (window.QueueParams{}) || c.SettingsVersion != capRepo+":main@2001-03-05T10:00:10Z" ||
			c.TimeoutMinutes != 0 || !c.CheckDeadline.IsZero() || crPlace(got, created) <= crPlace(got, changes[0]) {
			t.Fatalf("the group of #%d was created as %+v", copyNumber, *c)
		}
		if !slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool { return strings.Contains(s, g) && strings.Contains(s, "no check deadline") }) {
			t.Fatalf("the run's incomplete inputs %v do not name %s's missing deadline", got.Capacity.Incomplete, g)
		}
	}
}

// Row (9). The window's span is [08:00, 20:00). The copy of #10 arrives at 08:00, its start, and
// enters there; the copy of #20 at 19:59:59.999999999, the span's last nanosecond, and enters
// there; the copy of #30 at 20:00, the span's end, which is outside it: it arrives at no moment of
// the run, has no record and no outcome there, and the report names it. #20's copy is still in the
// queue at the boundary.
func crSpanEdgesRow(t *testing.T) {
	world := newCRWorld()
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20"), capPull(t, 30, "h30")), world, jobs.Config{
		Course: crCourse(t), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(nil),
	}, capCopy(t, 10, 1, "h10", "08:00"), capCopy(t, 20, 1, "h20", "19:59:59.999999999"), capCopy(t, 30, 1, "h30", "20:00"))
	for _, entered := range []struct {
		number int
		at     string
	}{{10, "08:00"}, {20, "19:59:59.999999999"}} {
		arrivals := capEvents(got, sim.EventReadyArrival, capID(entered.number, 1))
		stay := capStayRecord(t, got, sim.EventQueueEntered, capID(entered.number, 1)+"/s1")
		if len(arrivals) != 1 || !arrivals[0].At.Equal(crAt(t, entered.at)) || !stay.At.Equal(crAt(t, entered.at)) {
			t.Fatalf("#%d arrived at %v and entered at %s; want both at %s", entered.number, crMoments(arrivals), stay.At, entered.at)
		}
	}
	for _, ev := range got.Capacity.Events {
		if ev.Copy == capID(30, 1) {
			t.Fatalf("the copy outside the span has the record %+v", ev)
		}
	}
	if !slices.Equal(got.Capacity.OutsideSpan, []string{capID(30, 1)}) {
		t.Fatalf("the report names %v outside the span", got.Capacity.OutsideSpan)
	}
	if boundary := crBoundary(t, got); !slices.Equal(boundary.Copies, []string{capID(20, 1)}) || !slices.Equal(boundary.Stays, []string{capID(20, 1) + "/s1"}) {
		t.Fatalf("the boundary snapshot holds %+v", *boundary)
	}
}

// Row (10). The copy of #10 arrives at 19:00 and its group is created at 19:00:10, whose `build`,
// two hours long, takes the pool's one slot there and would end at 21:00:10. At the span's end,
// 20:00, it has no job_ended: the boundary snapshot holds it running on its slot, to 21:00:10, an
// hour and 10 s after the end, with its attempt and its group open.
func crJobAtEndRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: 2 * time.Hour, outcome: "success"})
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "19:00"))
	g := crGroup(10, 1, 1)
	started := crJobAt(t, got, sim.EventJobStarted, g, "build", "19:00:10")
	if ended := crJobs(got, sim.EventJobEnded, g, "build"); len(ended) != 0 {
		t.Fatalf("the running build ended at %v", crMoments(ended))
	}
	boundary := crBoundary(t, got)
	want := sim.OpenJob{Instance: started.Job.Instance, State: "running", Pool: crPoolID, Slot: started.Job.Slot,
		Until: crAt(t, "21:00:10"), Remaining: time.Hour + 10*time.Second}
	if len(boundary.Jobs) != 1 || boundary.Jobs[0] != want || !slices.Equal(boundary.Attempts, []string{started.Job.Attempt}) ||
		!slices.Equal(boundary.Groups, []string{g}) {
		t.Fatalf("the boundary snapshot holds %+v; want the job %+v", *boundary, want)
	}
}

// Row (11). The source of #10 was removed for failed checks at 10:02 and entered again at
// 19:56:50, 9 h 54 min 50 s later. Its copy arrives at 10:00, its group is created at 10:00:10, and
// its `build` fails at 10:05:10, which removes it there for failed checks: that removal matches
// the source's, so the copy re-enters after the recorded gap, at 20:00, the span's end, which no
// moment of the run reaches. The copy has no second stay, and its outcome at the boundary is
// open_at_boundary.
func crReEntryAtEndRow(t *testing.T) {
	world := newCRWorld()
	run := world.run(crCI, "merge_group", crJob{key: "build", work: 5 * time.Minute, outcome: "failure"})
	source := capPull(t, 10, "h10", capStay(t, "10:01", "10:02", "failed-checks"), capStay(t, "19:56:50", "", ""))
	got, _ := crPlay(t, crWindow(t, 180, source), world, jobs.Config{
		Course: crCourse(t, "build"), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(map[string][]jobs.Run{capID(10, 1): {run}}),
	}, capCopy(t, 10, 1, "h10", "10:00"))
	left := capStayRecord(t, got, sim.EventQueueStayEnded, capID(10, 1)+"/s1")
	if s := left.Stay; !left.At.Equal(crAt(t, "10:05:10")) || s.RunCause != raw.RemovalFailedChecks || !s.Matched || s.ReEntryOrigin != sim.ReEntryRecorded ||
		s.ReEntryDelay != 9*time.Hour+54*time.Minute+50*time.Second || !s.ReEntryAllowed || s.ReplacementStay != "" {
		t.Fatalf("the stay ended at %s as %+v", left.At, *s)
	}
	if entered := capEvents(got, sim.EventQueueEntered, capID(10, 1)); len(entered) != 1 {
		t.Fatalf("the copy entered at %v; want its first stay alone", crMoments(entered))
	}
	outcomes := capEvents(got, sim.EventCopyOutcome, capID(10, 1))
	if len(outcomes) != 1 || !outcomes[0].At.Equal(crAt(t, "20:00")) || outcomes[0].Outcome.Outcome != sim.OutcomeOpen || outcomes[0].Provenance != sim.ProvenanceBoundary {
		t.Fatalf("the copy's outcomes: %+v", outcomes)
	}
	if boundary := crBoundary(t, got); !slices.Equal(boundary.Copies, []string{capID(10, 1)}) || len(boundary.Stays) != 0 {
		t.Fatalf("the boundary snapshot holds %+v", *boundary)
	}
}

// Row (13). The copy's own event at 10:00 starts a ci.yaml run of `build` (10 minutes) and `lint`
// (5 minutes) on the pool's one slot, whose completion starts image.yaml's workflow_run run.
// `build` runs from 10:00 to 10:10, `lint` then waits for the slot and runs to 10:15: the parent
// completes at its replayed 10:15, and the chain starts there once, not at `build`'s or `lint`'s
// own ends; its `publish` (3 minutes) takes the slot at 10:15 and ends at 10:18.
func crChainRow(t *testing.T) {
	world := newCRWorld()
	const image = ".github/workflows/image.yaml"
	parent := world.run(crCI, "pull_request", crJob{key: "build", work: 10 * time.Minute, outcome: "success"},
		crJob{key: "lint", work: 5 * time.Minute, outcome: "success"})
	parent.Chained = []jobs.Run{world.run(image, "workflow_run", crJob{key: "publish", work: 3 * time.Minute, outcome: "success"})}
	copyID := capID(10, 1)
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(nil),
		Triggered: []jobs.Trigger{crTrigger(t, copyID, "10:00", parent)},
	}, capCopy(t, 10, 1, "h10", "10:00"))
	attempt := crTriggerAttempt(copyID, "10:00", crCI)
	crAttemptJob(t, got, sim.EventJobEnded, attempt, "build", "10:10")
	crAttemptJob(t, got, sim.EventJobEnded, attempt, "lint", "10:15")
	completed := crRunAt(t, got, sim.EventRunCompleted, attempt, "10:15")
	chain := strings.TrimSuffix(attempt, "|1") + "|" + image + "|1"
	created := crRunAt(t, got, sim.EventWorkflowCreated, chain, "10:15")
	if created.Run.Event != "workflow_run" || crPlace(got, created) <= crPlace(got, completed) {
		t.Fatalf("the chain was created as %+v\n%s", *created.Run, crShow(got))
	}
	crAttemptJob(t, got, sim.EventJobStarted, chain, "publish", "10:15")
	crAttemptJob(t, got, sim.EventJobEnded, chain, "publish", "10:18")
}

// Row (14). A schedule whose cron is `0,30 10-11 * * *` fires at 10:00, 10:30, 11:00 and 11:30 of
// the span, its calendar times in UTC, whatever the arrivals: with one copy of #10 arriving at
// 10:00, and with copies of #10 and #20 arriving at 10:29, its run is created at exactly those
// four moments. In candidate mode the event-source manifest's schedule class plays through the
// binding (jobs.Binding) at the crons the final head's workflow holds for it, not at its one
// recorded run's moment, 09:00: the same four moments, under each of the two arrivals.
func crScheduleRow(t *testing.T) {
	const nightly = ".github/workflows/nightly.yaml"
	want := []string{"10:00", "10:30", "11:00", "11:30"}
	for _, row := range []struct {
		name     string
		arrivals []sim.CapacityArrival
	}{
		{"one copy", []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00")}},
		{"two copies at 10:29", []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:29"), capCopy(t, 20, 1, "h20", "10:29")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			w := crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20"))
			times, err := capacity.CronTimes("0,30 10-11 * * *", w.From, w.End())
			if err != nil || len(times) != len(want) {
				t.Fatalf("the cron's times %v, %v; want %v", times, err, want)
			}
			var triggers []jobs.Trigger
			for i, at := range times {
				if !at.Equal(crAt(t, want[i])) {
					t.Fatalf("the cron's time %d is %s; want %s", i, at, want[i])
				}
				triggers = append(triggers, jobs.Trigger{At: at, Repo: capRepo, ID: "schedule@" + want[i],
					Runs: []jobs.Run{world.run(nightly, "schedule", crJob{key: "nightly", work: 5 * time.Minute, outcome: "success"})}})
			}
			got, _ := crPlay(t, w, world, jobs.Config{Course: crCourse(t), Pools: []jobs.Pool{crPool(3)}, Runs: crByCopy(nil), Triggered: triggers},
				row.arrivals...)
			var created []string
			for _, ev := range capEvents(got, sim.EventWorkflowCreated, "") {
				if ev.Run.Workflow == nightly {
					created = append(created, ev.At.UTC().Format("15:04"))
				}
			}
			if !slices.Equal(created, want) {
				t.Fatalf("the schedule's runs were created at %v; want %v", created, want)
			}
		})
	}
	for _, row := range []struct {
		name     string
		arrivals []sim.CapacityArrival
	}{
		{"the final head's crons, one copy", []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00")}},
		{"the final head's crons, two copies at 10:29", []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:29"), capCopy(t, 20, 1, "h20", "10:29")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if created := crBoundSchedule(t, nightly, row.arrivals); !slices.Equal(created, want) {
				t.Fatalf("the schedule's runs were created at %v; want %v", created, want)
			}
		})
	}
}

// crBoundSchedule runs the copies given in candidate mode, the final head crRev, with one event
// source: the schedule class of nightly, whose one recorded run was created at 09:00 and whose
// trigger at the final head holds the cron `0,30 10-11 * * *`, the final head's selection of that
// delivery being its one job `nightly`. It answers the moments each run of nightly was created at.
func crBoundSchedule(t *testing.T, nightly string, arrivals []sim.CapacityArrival) []string {
	t.Helper()
	const cron = "0,30 10-11 * * *"
	content := "on:\n  schedule:\n    - cron: '" + cron + "'\njobs:\n  nightly:\n    runs-on: " + crLabel + "\n    steps:\n      - run: echo nightly\n"
	recorded := raw.Run{ID: 600, Event: "schedule", Path: nightly, HeadBranch: "main", HeadSHA: strings.Repeat("a", 40), Status: "completed",
		Conclusion: "success", Attempt: 1, Created: crAt(t, "09:00")}
	in := capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{capRepo: {Coverage: &raw.CapacityCoverage{Repository: capRepo},
		DefaultBranch: "main", Runs: []raw.Run{recorded}, Sources: []raw.SourceFile{{Repository: capRepo, Revision: crRev, Path: nightly, Content: &content}}}}}
	kind := capacity.SourceSchedule
	source := capacity.EventSource{SourceID: capRepo + ":" + nightly + "#schedule:schedule:once_at_recorded_time", SourceKind: &kind,
		ScalingRule: capacity.ScaleOnceAtRecordedTime, EventName: "schedule", SourceEventIDs: []string{"600"}, RecordedCount: 1, WorkflowPaths: []string{nightly},
		RuleParameters: capacity.RuleParameters{Repository: capRepo, Triggers: []capacity.TriggerAt{
			{Candidate: true, Revision: crRev, Status: capacity.TriggerHeld, Crons: []string{cron}}}}}
	doc := selection.Document{Workload: crRev, Events: []selection.EventSelection{{Repository: capRepo, Event: "schedule", HeadSHA: recorded.HeadSHA,
		HeadBranch: "main", Created: recorded.Created, Status: selection.StatusRun, Runs: []selection.RunSelection{{Workflow: nightly, Status: selection.StatusRun,
			Selection: &selection.Selection{Workflow: nightly, Revision: crRev, Status: selection.StatusRun,
				Jobs: []selection.JobSelection{{Key: "nightly", Name: "nightly", Workflow: nightly, Revision: crRev, Status: selection.JobSelected}}}}}}}}
	w := crWindow(t, 180, capPull(t, 10, "h10"), capPull(t, 20, "h20"))
	bound, err := jobs.Binding{Mode: sim.ModeCandidate, Inputs: in, Sources: capacity.EventSources{Sources: []capacity.EventSource{source}}, Document: doc,
		Arrivals: arrivals, Pools: []jobs.Pool{crPool(3)}, From: w.From, End: w.End()}.Bind()
	if err != nil {
		t.Fatal(err)
	}
	world := newCRWorld()
	world.run(nightly, "schedule", crJob{key: "nightly", work: 5 * time.Minute, outcome: "success"})
	model, err := jobs.New(jobs.Config{Mode: sim.ModeCandidate, Course: crCourse(t), Pools: bound.Pools, Runs: bound.Runs, Triggered: bound.Triggered,
		Durations: world.templates, Outcomes: world.outcomes})
	if err != nil {
		t.Fatal(err)
	}
	got := capRun(t, w, sim.Options{Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeCandidate, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted, Conflicts: capModel(0), Jobs: model}})
	var created []string
	for _, ev := range capEvents(got, sim.EventWorkflowCreated, "") {
		if ev.Run.Workflow == nightly {
			created = append(created, ev.At.UTC().Format("15:04"))
		}
	}
	return created
}

// Row (15). Three copies of #10 — its first, second and tenth — arrive at one second, 10:00: three
// arrivals, each entering the queue with a stay of its own, in the order of their ordinals, the
// tenth after the second.
func crTwoCopiesRow(t *testing.T) {
	world := newCRWorld()
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{Course: crCourse(t), Pools: []jobs.Pool{crPool(1)}, Runs: crByCopy(nil)},
		capCopy(t, 10, 10, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00"), capCopy(t, 10, 1, "h10", "10:00"))
	want := []string{capID(10, 1), capID(10, 2), capID(10, 10)}
	for _, kind := range []sim.CapacityEventKind{sim.EventReadyArrival, sim.EventQueueEntered} {
		var order []string
		for _, ev := range capEvents(got, kind, "") {
			if !ev.At.Equal(crAt(t, "10:00")) {
				t.Fatalf("%s of %s at %s; want 10:00", kind, ev.Copy, ev.At)
			}
			order = append(order, ev.Copy)
			if ev.Stay != nil && ev.Stay.Stay != ev.Copy+"/s1" {
				t.Fatalf("%s entered as the stay %s", ev.Copy, ev.Stay.Stay)
			}
		}
		if !slices.Equal(order, want) {
			t.Fatalf("the %s records stand in the order %v; want %v", kind, order, want)
		}
	}
}

// Row (19). Recorded-schedule mode plays the record's stays: #30's from 09:30 to its dequeue at
// 10:10, #10's from 10:00 to 11:00 and #20's from 10:10 to 10:30. #20 enters at 10:10 ahead of #10,
// which entered before it and left after it: an inferred jump. In the second of 10:10 #20's stay
// begins and #30's ends, and the jump and its wake stand at 10:10, its application time, after both
// of those recorded stay events; the wake changes nothing, since that mode makes no queue decision:
// no record of the run follows it in that second.
func crRecordedJumpRow(t *testing.T) {
	w := capWindow(t,
		capPull(t, 10, "h10", capStay(t, "10:00", "11:00", "merged")),
		capPull(t, 20, "h20", capStay(t, "10:10", "10:30", "merged")),
		capPull(t, 30, "h30", capStay(t, "09:30", "10:10", "dequeued")))
	got := capRun(t, w, sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeRecordedSchedule, Scenario: sim.CopyScenarioFitted,
			Arrivals: []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:10"), capCopy(t, 30, 1, "h30", "09:30")}},
	})
	jumps := capEvents(got, sim.EventJump, "")
	if len(jumps) != 1 || jumps[0].Copy != capID(20, 1) || !jumps[0].At.Equal(crAt(t, "10:10")) {
		t.Fatalf("the run's jumps: %+v\n%s", jumps, crShow(got))
	}
	place := crPlace(got, jumps[0])
	entered := capStayRecord(t, got, sim.EventQueueEntered, capID(20, 1)+"/s1")
	left := capStayRecord(t, got, sim.EventQueueStayEnded, capID(30, 1)+"/s1")
	if !entered.At.Equal(crAt(t, "10:10")) || !left.At.Equal(crAt(t, "10:10")) || crPlace(got, entered) >= place || crPlace(got, left) >= place {
		t.Fatalf("the jump stands at %d, #20's entry at %s and #30's exit at %s\n%s", place, entered.At, left.At, crShow(got))
	}
	for _, ev := range got.Capacity.Events[place+1:] {
		if ev.At.Equal(crAt(t, "10:10")) {
			t.Fatalf("the jump's wake made the record %s at 10:10\n%s", ev.Kind, crShow(got))
		}
	}
}

// Row (20). The copy's own events at 10:00 and 10:05 each start a pull_request run of ci.yaml in
// one concurrency group that cancels runs in progress, each of `build` and `lint`, 20 minutes
// each, on a pool of three slots. The second run's creation at 10:05 requests the cancel of the
// first (run_cancel_requested, reason concurrency) and of its two running jobs there, by GitHub's
// concurrency act, whose one measured delay is 15 s: each ends cancelled at 10:05:15, its
// measured stop, and frees its slot then; the first run completes cancelled there, and the second,
// pending behind it until then, starts its attempt at 10:05:15, its jobs taking the freed slots.
func crCancelInProgressRow(t *testing.T) {
	world := newCRWorld()
	group := &selection.Group{Group: "ci-pr-10", CancelInProgress: true}
	run := func() jobs.Run {
		r := world.run(crCI, "pull_request", crJob{key: "build", work: 20 * time.Minute, outcome: "success"},
			crJob{key: "lint", work: 20 * time.Minute, outcome: "success"})
		r.Concurrency = group
		return r
	}
	copyID := capID(10, 1)
	got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
		Course: crCourse(t), Pools: []jobs.Pool{crPool(3)}, Runs: crByCopy(nil),
		Cancellation: crPolicy(crAct{capacity.ActConcurrency, 15 * time.Second}),
		Triggered:    []jobs.Trigger{crTrigger(t, copyID, "10:00", run()), crTrigger(t, copyID, "10:05", run())},
	}, capCopy(t, 10, 1, "h10", "10:00"))
	first, second := crTriggerAttempt(copyID, "10:00", crCI), crTriggerAttempt(copyID, "10:05", crCI)
	created := crRunAt(t, got, sim.EventWorkflowCreated, second, "10:05")
	cancels := crCancels(got, sim.EventRunCancelRequested, first)
	if len(cancels) != 1 || !cancels[0].At.Equal(crAt(t, "10:05")) || cancels[0].Cancel.Reason != sim.CancelConcurrency ||
		cancels[0].Cancel.Rule != capacity.ActConcurrency || crPlace(got, cancels[0]) <= crPlace(got, created) {
		t.Fatalf("the first run's cancel requests: %+v\n%s", cancels, crShow(got))
	}
	for _, name := range []string{"build", "lint"} {
		started := crAttemptJob(t, got, sim.EventJobStarted, first, name, "10:00")
		ended := crAttemptJob(t, got, sim.EventJobEnded, first, name, "10:05:15")
		if e := ended.Job; e.Outcome != "cancelled" || e.CancelClass != "concurrency" || !e.SlotReleased || e.Slot != started.Job.Slot {
			t.Fatalf("%s of the first run ended as %+v", name, *e)
		}
		crAttemptJob(t, got, sim.EventJobStarted, second, name, "10:05:15")
	}
	if completed := crRunAt(t, got, sim.EventRunCompleted, first, "10:05:15"); completed.Run.Outcome != "cancelled" {
		t.Fatalf("the first run completed as %+v", *completed.Run)
	}
	crRunAt(t, got, sim.EventAttemptStarted, second, "10:05:15")
}

// Row (21). The copy's own events start pull_request runs of ci.yaml in one concurrency group that
// does not cancel runs in progress, each of one 20 minute `build`. With two runs, at 10:00 and
// 10:05, the second waits pending from its creation until the first ends at 10:20, and starts its
// attempt there. With a third at 10:10, the third's creation cancels the pending second there
// (run_cancel_requested, reason concurrency), which completes cancelled at once, having started no
// attempt and no job; the third waits pending in its place and starts at 10:20.
func crPendingRow(t *testing.T) {
	for _, row := range []struct {
		name   string
		events []string
	}{
		{"two runs", []string{"10:00", "10:05"}},
		{"three runs", []string{"10:00", "10:05", "10:10"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			world := newCRWorld()
			copyID := capID(10, 1)
			var triggers []jobs.Trigger
			for _, at := range row.events {
				r := world.run(crCI, "pull_request", crJob{key: "build", work: 20 * time.Minute, outcome: "success"})
				r.Concurrency = &selection.Group{Group: "ci-pr-10"}
				triggers = append(triggers, crTrigger(t, copyID, at, r))
			}
			got, _ := crPlay(t, crWindow(t, 180, capPull(t, 10, "h10")), world, jobs.Config{
				Course: crCourse(t), Pools: []jobs.Pool{crPool(3)}, Runs: crByCopy(nil), Triggered: triggers,
			}, capCopy(t, 10, 1, "h10", "10:00"))
			first, second := crTriggerAttempt(copyID, "10:00", crCI), crTriggerAttempt(copyID, "10:05", crCI)
			crRunAt(t, got, sim.EventWorkflowCreated, second, "10:05")
			crAttemptJob(t, got, sim.EventJobEnded, first, "build", "10:20")
			if cancels := crCancels(got, sim.EventRunCancelRequested, first); len(cancels) != 0 {
				t.Fatalf("the run in progress was cancelled: %+v", cancels)
			}
			if len(row.events) == 2 {
				crRunAt(t, got, sim.EventAttemptStarted, second, "10:20")
				crAttemptJob(t, got, sim.EventJobStarted, second, "build", "10:20")
				return
			}
			third := crTriggerAttempt(copyID, "10:10", crCI)
			cancels := crCancels(got, sim.EventRunCancelRequested, second)
			if len(cancels) != 1 || !cancels[0].At.Equal(crAt(t, "10:10")) || cancels[0].Cancel.Reason != sim.CancelConcurrency {
				t.Fatalf("the pending run's cancel requests: %+v\n%s", cancels, crShow(got))
			}
			if completed := crRunAt(t, got, sim.EventRunCompleted, second, "10:10"); completed.Run.Outcome != "cancelled" {
				t.Fatalf("the pending run completed as %+v", *completed.Run)
			}
			for _, ev := range got.Capacity.Events {
				if ev.Kind == sim.EventAttemptStarted && ev.Run.Attempt == second || ev.Job != nil && ev.Job.Attempt == second {
					t.Fatalf("the cancelled pending run made the record %s at %s", ev.Kind, ev.At)
				}
			}
			crRunAt(t, got, sim.EventAttemptStarted, third, "10:20")
			crAttemptJob(t, got, sim.EventJobStarted, third, "build", "10:20")
		})
	}
}
