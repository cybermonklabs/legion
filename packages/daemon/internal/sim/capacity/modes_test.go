package capacity_test

//ci:reads .github/workflows/ci.yaml the recorded-schedule tests check a fixture week's runs against the head's ci.yaml and a scratch copy of it without pull_request

import (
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
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// jmEvents is each record of kind of the run.
func jmEvents(got sim.Result, kind sim.CapacityEventKind) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// jmBoundary is the run's one boundary snapshot.
func jmBoundary(t *testing.T, got sim.Result) *sim.BoundaryRecord {
	t.Helper()
	records := jmEvents(got, sim.EventBoundarySnapshot)
	if len(records) != 1 {
		t.Fatalf("the run made %d boundary snapshots; want one", len(records))
	}
	return records[0].Boundary
}

// A competitor's coverage must span the run's whole execution span, its run-out included. The
// window's span is [08:00, 18:00) and its one copy, of #101, arrives at 10:00 and merges at
// 10:00:23.5, so the cohort is complete. oh-my-pi's occupancy, as the runner policy covers it, a
// schedule and a background caller are each covered from 08:00 to 17:00, an hour short of the
// end: with no bound, the boundary snapshot names [17:00, 18:00) as that competitor's unknown
// contribution and the result is incomplete, naming it; with the explicit conservative interval
// bound its source supplies, the contribution is that bound and no incomplete comes of it.
func TestAnUncoveredRunOutMakesTheResultIncomplete(t *testing.T) {
	t.Parallel()
	from, end := jmAt(t, "08:00"), jmAt(t, "17:00")
	policy := capacity.RunnerPolicy{Pools: []capacity.RunnerPool{{PoolID: jmPoolID, CompetingOccupancy: []capacity.OccupancyCoverage{
		{Repository: "cybermonklabs/oh-my-pi", Status: capacity.OccupancyCovered, From: &from, End: &end},
	}}}}
	occupancy := jobs.CoverageOf(policy)
	if len(occupancy) != 1 || occupancy[0].Kind != sim.CompetitorOccupancy || !occupancy[0].From.Equal(from) || !occupancy[0].End.Equal(end) {
		t.Fatalf("the runner policy's coverage is %+v", occupancy)
	}
	for _, competitor := range []sim.CompetitorCoverage{
		occupancy[0],
		{Competitor: ".github/workflows/nightly.yaml#schedule", Kind: sim.CompetitorSchedule, From: from, End: end},
		{Competitor: "webhook-canceller", Kind: sim.CompetitorBackground, From: from, End: end},
	} {
		for _, bound := range []*sim.ContributionBound{nil, {Value: 12, Unit: "runner slots held", Justification: "the source's own conservative bound of the hour"}} {
			name := competitor.Kind + " unbounded"
			if bound != nil {
				name = competitor.Kind + " bounded"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				covered := competitor
				covered.Bound = bound
				model, err := jobs.New(jobs.Config{Mode: sim.ModeSimulatedHistorical, Course: jmCourse(t), Pools: []jobs.Pool{jmPool(2)},
					Runs: jmByCopy(nil), Durations: jobs.RecordedDurations{}, Outcomes: jobs.FittedOutcomes{}})
				if err != nil {
					t.Fatal(err)
				}
				got, err := sim.Run(jmWindow(t, "18:00", 180, jmPull(t, 101, "10:00")), sim.Options{
					Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
					Capacity: &sim.CapacityOptions{Mode: sim.ModeSimulatedHistorical, Arrivals: []sim.CapacityArrival{jmCopy(t, 101, 1, "10:00")},
						Scenario: sim.CopyScenarioFitted, Conflicts: &sim.ConflictModel{Stretches: 10}, Jobs: model, Coverage: []sim.CompetitorCoverage{covered}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if outcomes := jmEvents(got, sim.EventCopyOutcome); len(outcomes) != 1 || outcomes[0].Outcome.Outcome != sim.OutcomeMerged ||
					!outcomes[0].At.Equal(jmAt(t, "10:00:23.5")) {
					t.Fatalf("the cohort's outcomes: %+v", outcomes)
				}
				want := sim.Contribution{Competitor: covered.Competitor, Kind: covered.Kind, Status: sim.ContributionUnknown, From: end, To: jmAt(t, "18:00")}
				if bound != nil {
					want.Status, want.Bound = sim.ContributionBounded, bound
				}
				boundary := jmBoundary(t, got)
				if len(boundary.Contributions) != 1 || boundary.Contributions[0].Competitor != want.Competitor || boundary.Contributions[0].Kind != want.Kind ||
					boundary.Contributions[0].Status != want.Status || !boundary.Contributions[0].From.Equal(want.From) || !boundary.Contributions[0].To.Equal(want.To) ||
					(bound == nil) != (boundary.Contributions[0].Bound == nil) || bound != nil && *boundary.Contributions[0].Bound != *bound {
					t.Fatalf("the boundary's contributions %+v; want %+v", boundary.Contributions, want)
				}
				named := slices.ContainsFunc(got.Capacity.Incomplete, func(s string) bool {
					return strings.Contains(s, covered.Competitor) && strings.Contains(s, "2001-03-05T17:00:00Z") && strings.Contains(s, "2001-03-05T18:00:00Z")
				})
				if named != (bound == nil) {
					t.Fatalf("the run's incomplete inputs %v; an unbounded uncovered hour names it, a bounded one does not", got.Capacity.Incomplete)
				}
			})
		}
	}
}

// tsRun plays copies of #101 and #102, each arriving at 10:00, under the queue settings from
// midnight and each later version given, with the runs given for each copy's groups, every job
// reporting its own required check `build`, on a pool of four slots.
func tsRun(t *testing.T, world *jmWorld, first window.QueueParams, runs map[string][]jobs.Run, later ...window.QueueSettings) sim.Result {
	t.Helper()
	w := jmWindow(t, "16:00", 180, jmPull(t, 101, "10:00"), jmPull(t, 102, "10:00"))
	w.Repositories[jmRepo].QueueSettings = append([]window.QueueSettings{{From: jmAt(t, "00:00"), Params: &first, Source: "history"}}, later...)
	got, _ := jmPlay(t, w, world, jobs.Config{Course: jmCourse(t, jmContexts("build")...), Pools: []jobs.Pool{jmPool(4)}, Runs: jmByCopy(runs)},
		jmCopy(t, 101, 1, "10:00"), jmCopy(t, 102, 1, "10:00"))
	return got
}

// tsMoment is the moment of the one record of kind of the group named, the zero time where it
// has none.
func tsMoment(t *testing.T, got sim.Result, kind sim.CapacityEventKind, group string) time.Time {
	t.Helper()
	records := jmOf(got, kind, group)
	if len(records) > 1 {
		t.Fatalf("%s of %s: %d records", kind, group, len(records))
	}
	if len(records) == 0 {
		return time.Time{}
	}
	return records[0].At
}

// Each change of the queue's settings inside the span emits settings_changed at its applied time,
// its old and new settings whole, and changes the queue's next decision; each is held against the
// same run with no change. Copies of #101 and #102 enter at 10:00.
//
// MaxEntriesToBuild from 1 to 2 at 10:30: with one group at a time, #102's group waits for #101's
// build slot — `build`, an hour long from 10:00:10, passes at 11:00:10, which frees the slot, so
// #102's group is created 10 s after that, at 11:00:20; with the change, the queue builds it at the
// change's instant, 10:30.
//
// MaxEntriesToMerge from 1 to 2 at 10:05: both groups, created at 10:00:10, pass at 10:10:10;
// merging one entry at a time, #101 merges at 10:10:23.5 and #102 2 s later, at 10:10:25.5; two at a
// time, both merge at 10:10:23.5.
//
// GroupingStrategy to HEADGREEN at 10:02: #101's `build` fails at 10:05:10 while #102's, built on
// it, runs to 10:20:10. Each entry answering for its own group, the queue removes #101 at 10:05:10;
// with the head answering for its group, #102's group carries #101, so #101 stays, and when #102's
// group passes at 10:20:10 both pass: #101 merges at 10:20:23.5 and #102 at 10:20:25.5.
//
// A clear at 10:30, a version with no parameters: the queue's settings from midnight build one
// group at a time, and from the clear it reads none, so it builds as many as GitHub's default lets
// it, and creates #102's group at 10:30, which carries no settings and no deadline; the record
// carries the old settings whole and the new as explicit null.
func TestEachTimedSettingsChangeChangesTheQueue(t *testing.T) {
	t.Parallel()
	base := window.QueueParams{MaxEntriesToBuild: 1, MaxEntriesToMerge: 1, MinEntriesToMerge: 1, CheckResponseTimeoutMinutes: 180}
	five := base
	five.MaxEntriesToBuild = 5
	for _, row := range []struct {
		name   string
		first  window.QueueParams
		at     string
		change func(window.QueueParams) *window.QueueParams
		runs   func(*jmWorld) map[string][]jobs.Run
		check  func(t *testing.T, with, without sim.Result)
	}{
		{"MaxEntriesToBuild", base, "10:30", func(p window.QueueParams) *window.QueueParams { p.MaxEntriesToBuild = 2; return &p },
			func(w *jmWorld) map[string][]jobs.Run {
				run := w.run(jmCI, "merge_group", jmJob{key: "build", work: time.Hour, outcome: "success"})
				return map[string][]jobs.Run{jmID(101, 1): {run}, jmID(102, 1): {run}}
			},
			func(t *testing.T, with, without sim.Result) {
				if at := tsMoment(t, without, sim.EventGroupCreated, jmGroup(102, 1, 1)); !at.Equal(jmAt(t, "11:00:20")) {
					t.Fatalf("with no change #102's group was created at %s; want 11:00:20", at)
				}
				if at := tsMoment(t, with, sim.EventGroupCreated, jmGroup(102, 1, 1)); !at.Equal(jmAt(t, "10:30")) {
					t.Fatalf("with the change #102's group was created at %s; want 10:30", at)
				}
			}},
		{"MaxEntriesToMerge", five, "10:05", func(p window.QueueParams) *window.QueueParams { p.MaxEntriesToMerge = 2; return &p },
			func(w *jmWorld) map[string][]jobs.Run {
				run := w.run(jmCI, "merge_group", jmJob{key: "build", work: 10 * time.Minute, outcome: "success"})
				return map[string][]jobs.Run{jmID(101, 1): {run}, jmID(102, 1): {run}}
			},
			func(t *testing.T, with, without sim.Result) {
				for _, row := range []struct {
					got        sim.Result
					head, tail string
				}{{without, "10:10:23.5", "10:10:25.5"}, {with, "10:10:23.5", "10:10:23.5"}} {
					if head, tail := tsMoment(t, row.got, sim.EventGroupMerged, jmGroup(101, 1, 1)), tsMoment(t, row.got, sim.EventGroupMerged, jmGroup(102, 1, 1)); !head.Equal(jmAt(t, row.head)) || !tail.Equal(jmAt(t, row.tail)) {
						t.Fatalf("#101 merged at %s and #102 at %s; want %s and %s", head, tail, row.head, row.tail)
					}
				}
			}},
		{"GroupingStrategy", five, "10:02", func(p window.QueueParams) *window.QueueParams { p.GroupingStrategy = "HEADGREEN"; return &p },
			func(w *jmWorld) map[string][]jobs.Run {
				return map[string][]jobs.Run{
					jmID(101, 1): {w.run(jmCI, "merge_group", jmJob{key: "build", work: 5 * time.Minute, outcome: "failure"})},
					jmID(102, 1): {w.run(jmQuick, "merge_group", jmJob{key: "build", work: 20 * time.Minute, outcome: "success"})},
				}
			},
			func(t *testing.T, with, without sim.Result) {
				if at := tsMoment(t, without, sim.EventGroupRemoved, jmGroup(101, 1, 1)); !at.Equal(jmAt(t, "10:05:10")) {
					t.Fatalf("with no change #101's group was removed at %s; want 10:05:10", at)
				}
				if removed := jmOf(with, sim.EventGroupRemoved, jmGroup(101, 1, 1)); len(removed) != 0 {
					t.Fatalf("with the head answering for its group #101's group was removed at %s", removed[0].At)
				}
				if head, tail := tsMoment(t, with, sim.EventGroupMerged, jmGroup(101, 1, 1)), tsMoment(t, with, sim.EventGroupMerged, jmGroup(102, 1, 1)); !head.Equal(jmAt(t, "10:20:23.5")) || !tail.Equal(jmAt(t, "10:20:25.5")) {
					t.Fatalf("#101 merged at %s and #102 at %s; want 10:20:23.5 and 10:20:25.5", head, tail)
				}
			}},
		{"cleared", base, "10:30", func(window.QueueParams) *window.QueueParams { return nil },
			func(w *jmWorld) map[string][]jobs.Run {
				run := w.run(jmCI, "merge_group", jmJob{key: "build", work: time.Hour, outcome: "success"})
				return map[string][]jobs.Run{jmID(101, 1): {run}, jmID(102, 1): {run}}
			},
			func(t *testing.T, with, without sim.Result) {
				if at := tsMoment(t, without, sim.EventGroupCreated, jmGroup(102, 1, 1)); !at.Equal(jmAt(t, "11:00:20")) {
					t.Fatalf("with no clear #102's group was created at %s; want 11:00:20", at)
				}
				created := jmOne(t, with, sim.EventGroupCreated, jmGroup(102, 1, 1), "", "10:30")
				if created.Group.Settings != (window.QueueParams{}) || !created.Group.CheckDeadline.IsZero() {
					t.Fatalf("after the clear #102's group was created as %+v", *created.Group)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			changed := row.change(row.first)
			changedWorld, unchangedWorld := newJMWorld(), newJMWorld()
			with := tsRun(t, changedWorld, row.first, row.runs(changedWorld), window.QueueSettings{From: jmAt(t, row.at), Params: changed, Source: "history"})
			without := tsRun(t, unchangedWorld, row.first, row.runs(unchangedWorld))
			changes := jmEvents(with, sim.EventSettingsChanged)
			if len(changes) != 1 || !changes[0].At.Equal(jmAt(t, row.at)) || !changes[0].Settings.AppliedAt.Equal(jmAt(t, row.at)) ||
				changes[0].Settings.Old == nil || *changes[0].Settings.Old != row.first || (changed == nil) != (changes[0].Settings.New == nil) ||
				changed != nil && *changes[0].Settings.New != *changed {
				t.Fatalf("the settings changes: %+v", changes)
			}
			if len(jmEvents(without, sim.EventSettingsChanged)) != 0 {
				t.Fatal("the run with no change recorded one")
			}
			row.check(t, with, without)
		})
	}
}

// historicalDocument is a selection document of the historical workload holding each recorded run
// of in's project repositories proven at its own head, with no selection of its jobs: the
// fixture input holds no prepared selection facts to select them from.
func historicalDocument(in capacity.Inputs) selection.Document {
	doc := selection.Document{Workload: selection.WorkloadHistorical, Events: []selection.EventSelection{}}
	for repo, r := range in.Repositories {
		if r.Coverage == nil || r.Coverage.OccupancyOnly {
			continue
		}
		for _, run := range r.Runs {
			doc.Events = append(doc.Events, selection.EventSelection{Repository: repo, Event: run.Event, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch,
				Created: run.Created, Status: selection.StatusRun, Runs: []selection.RunSelection{{Run: run.ID, Attempt: run.Attempt, Workflow: run.Path,
					Status: selection.StatusRun, Provenance: &selection.Provenance{Repository: repo, Run: run.ID, Status: selection.Exact,
						WorkflowRevision: &selection.Revision{Commit: run.HeadSHA, Source: selection.SourceHeadSHA}}}}})
		}
	}
	return doc
}

// In simulated historical mode a queue-independent class keeps exactly its recorded run count,
// whatever the arrivals and at the manifest's multiplicity. Over the sources fixtures
// (testdata/sources/CAPTURED.md), the manifest's ten copies arrive, each class plays as its event
// source says, and the schedule class of dispatch-browser-nightly.yaml, one recorded run, and the
// independent push class of ci-results-push.yaml, nine recorded runs (the fixture's hand-worked
// table), each create exactly those runs, each at its recorded moment.
func TestAQueueIndependentClassKeepsItsRecordedCount(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "sources")
	w, _, err := window.Read(filepath.Join(dir, "window.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	in, _, err := capacity.ReadInputs(filepath.Join(dir, "capacity-input.json.gz"), "")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := capacity.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sources, _, err := capacity.ReadEventSources(filepath.Join(dir, "event-sources.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The window's queue facts name none of the manifest's pull requests; each copy's source stands
	// open on its frozen head from a minute before its ready second.
	legion := w.Repositories["cybermonklabs/legion"]
	for _, s := range m.Sources {
		legion.PullRequests = append(legion.PullRequests, window.PullRequest{Number: s.Number, Base: "main", State: "open",
			Heads: []window.PRHead{{SHA: s.Head, At: s.ReadyAt.Add(-time.Minute), PathSet: -1}}})
	}
	arrivals := jobs.ArrivalsOf(m, true)
	bound, err := jobs.Binding{Mode: sim.ModeSimulatedHistorical, Inputs: in, Sources: sources, Document: historicalDocument(in), Arrivals: arrivals,
		Pools: []jobs.Pool{{PoolDeclaration: capacity.StandardHostedPool}}, From: w.From, End: w.End(), Multiplicity: true}.Bind()
	if err != nil {
		t.Fatal(err)
	}
	model, err := jobs.New(jobs.Config{Mode: sim.ModeSimulatedHistorical, Pools: bound.Pools, Runs: bound.Runs, Merged: bound.Merged,
		Triggered: bound.Triggered, Durations: jobs.RecordedDurations{}, Outcomes: jobs.FittedOutcomes{}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := sim.Run(w, sim.Options{Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeSimulatedHistorical, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted,
			Conflicts: &sim.ConflictModel{Stretches: 10}, Jobs: model}})
	if err != nil {
		t.Fatal(err)
	}
	created := map[int64][]time.Time{}
	for _, ev := range jmEvents(got, sim.EventWorkflowCreated) {
		created[ev.Run.SourceRun] = append(created[ev.Run.SourceRun], ev.At)
	}
	for _, class := range []struct {
		source string
		runs   int
	}{
		{"cybermonklabs/legion:.github/workflows/dispatch-browser-nightly.yaml#schedule:schedule:once_at_recorded_time", 1},
		{"cybermonklabs/legion:.github/workflows/ci-results-push.yaml#push:branch_push:once_at_recorded_time", 9},
	} {
		i := slices.IndexFunc(sources.Sources, func(s capacity.EventSource) bool { return s.SourceID == class.source })
		if i < 0 {
			t.Fatalf("the manifest holds no source %s", class.source)
		}
		src := sources.Sources[i]
		runs := 0
		for _, id := range src.SourceEventIDs {
			n := 0
			for _, run := range in.Repositories["cybermonklabs/legion"].Runs {
				if id == strconv.FormatInt(run.ID, 10) {
					if moments := created[run.ID]; len(moments) != 1 || !moments[0].Equal(run.Created) {
						t.Fatalf("%s: run %d was created at %v; want once, at %s", class.source, run.ID, moments, run.Created)
					}
					n++
				}
			}
			runs += n
		}
		if runs != class.runs || src.RecordedCount != class.runs {
			t.Fatalf("%s: %d runs created of a recorded count of %d; want %d", class.source, runs, src.RecordedCount, class.runs)
		}
	}
}

// A copy's pull-request events keep their recorded offsets from its arrival. The source #101 was
// ready at 10:00, and a push to its head 300 s later, at 10:05, made the synchronize run 501 of
// ci.yaml. Two copies arrive at 10:00 and a third at 10:10: each copy's pr_event, the push's
// synchronize on the copy's clock, stands 300 s after its own arrival, at 10:05, 10:05 and
// 10:15, and starts the copy's ci.yaml run there, the recorded run 501 its template.
func TestACopysPullRequestEventsKeepTheirOffsets(t *testing.T) {
	t.Parallel()
	ready, created := jmAt(t, "10:00"), jmAt(t, "10:05")
	content := "name: CI\non:\n  pull_request:\n    types: [synchronize]\njobs:\n  lint:\n    runs-on: ubuntu-24.04-arm\n    steps:\n      - run: echo lint\n"
	in := capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{jmRepo: {
		Coverage: &raw.CapacityCoverage{Repository: jmRepo}, DefaultBranch: "main",
		Pulls: map[int]raw.PullRequest{101: {Number: 101, HeadRef: "feature-101", HeadSHA: "h101b", BaseRef: "main", Created: jmAt(t, "08:00")}},
		Runs: []raw.Run{{ID: 501, Event: "pull_request", Path: jmCI, HeadBranch: "feature-101", HeadSHA: "h101b", Status: "completed",
			Conclusion: "success", Attempt: 1, Created: created, PullRequests: []int{101}}},
		Activity: []raw.Activity{{ID: 1, Before: "h101", After: "h101b", Ref: "refs/heads/feature-101", At: created.Add(-2 * time.Second), Type: "push"}},
		Sources:  []raw.SourceFile{{Repository: jmRepo, Revision: jmRev, Path: jmCI, Content: &content}},
	}}}
	kind := capacity.SourceSelectedPR
	source := capacity.EventSource{SourceID: jmRepo + ":" + jmCI + "#pull_request:selected_pr:arrival_copy", SourceKind: &kind,
		ScalingRule: capacity.ScaleArrivalCopy, EventName: "pull_request", SourceEventIDs: []string{"501"}, RecordedCount: 1, WorkflowPaths: []string{jmCI},
		RuleParameters: capacity.RuleParameters{Repository: jmRepo, Copies: []capacity.CopiedEvent{
			{CreatedAt: created, OffsetNS: int64(300 * time.Second), PullRequest: jmRepo + "#101", ReadyAt: ready, RunID: "501"}}}}
	doc := selection.Document{Workload: selection.WorkloadHistorical, Events: []selection.EventSelection{{Repository: jmRepo, Event: "pull_request",
		HeadSHA: "h101b", HeadBranch: "feature-101", Created: created, Status: selection.StatusRun, Runs: []selection.RunSelection{{
			Run: 501, Attempt: 1, Workflow: jmCI, Status: selection.StatusRun,
			Provenance: &selection.Provenance{Repository: jmRepo, Run: 501, Attempt: 1, Event: "pull_request", Workflow: jmCI, Status: selection.Exact,
				WorkflowRevision: &selection.Revision{Commit: jmRev, Source: selection.SourceMerge}},
			Selection: &selection.Selection{Workflow: jmCI, Revision: jmRev, Status: selection.StatusRun,
				Jobs: []selection.JobSelection{{Key: "lint", Name: "lint", Workflow: jmCI, Revision: jmRev, Status: selection.JobSelected}}},
		}}}}}
	world := newJMWorld()
	world.run(jmCI, "pull_request", jmJob{key: "lint", work: 2 * time.Minute, outcome: "success"})
	arrivals := []sim.CapacityArrival{jmCopy(t, 101, 1, "10:00"), jmCopy(t, 101, 2, "10:00"), jmCopy(t, 101, 3, "10:10")}
	bound, err := jobs.Binding{Mode: sim.ModeSimulatedHistorical, Inputs: in, Sources: capacity.EventSources{Sources: []capacity.EventSource{source}},
		Document: doc, Arrivals: arrivals, Pools: []jobs.Pool{jmPool(4)}, From: jmAt(t, "08:00"), End: jmAt(t, "12:00")}.Bind()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := jmPlay(t, jmWindow(t, "12:00", 180, jmPull(t, 101, "10:00")), world, jobs.Config{Course: jmCourse(t), Pools: bound.Pools,
		Runs: bound.Runs, Triggered: bound.Triggered}, arrivals...)
	want := map[string]string{jmID(101, 1): "10:05", jmID(101, 2): "10:05", jmID(101, 3): "10:15"}
	events := jmEvents(got, sim.EventPREvent)
	if len(events) != len(want) {
		t.Fatalf("the run made the pr_events %+v; want one of each copy", events)
	}
	for _, ev := range events {
		at, held := want[ev.Copy]
		if pr := ev.PR; !held || !ev.At.Equal(jmAt(t, at)) || !ev.RecordedAt.Equal(created) || pr.Action != "synchronize" || pr.Event != "pull_request" ||
			pr.SourcePR != jmRepo+"#101" || pr.SourceHead != "h101b" || pr.SourceRun != 501 || pr.Rule != source.SourceID {
			t.Fatalf("the pr_event of %s at %s is %+v; want one at %s", ev.Copy, ev.At.Format("15:04:05"), *ev.PR, at)
		}
		delete(want, ev.Copy)
	}
	runs := 0
	for _, ev := range jmEvents(got, sim.EventWorkflowCreated) {
		if ev.Run.SourceRun == 501 {
			runs++
			if ev.Copy == jmID(101, 3) && !ev.At.Equal(jmAt(t, "10:15")) {
				t.Fatalf("the third copy's run was created at %s; want 10:15", ev.At)
			}
		}
	}
	if runs != 3 {
		t.Fatalf("the copies' events created %d runs of run 501's template; want 3", runs)
	}
}

// rsWeek is a fixture week of recorded runs: cybermonklabs/legion's, each proven at jmRev, where
// its ci.yaml is the content given, and cybermonklabs/oh-my-pi's, recorded as occupancy. On each
// day d of the seven, legion has a pull_request run of ci.yaml (800+d) created at 10:00, whose
// `lint` ran from 10:00:20 to 10:05:20 and passed and whose `test` ran from 10:01 to 10:19 and
// failed, and a merge_group run (900+d) created at 11:00, whose `build` ran from 11:00:30 to 11:12
// and passed; oh-my-pi has a push run (700+d) created at 09:00 whose `check` ran from 09:00:10 to
// 09:30 and passed. Each job was created 5 s after its run.
func rsWeek(t *testing.T, ciYAML string) capacity.Inputs {
	t.Helper()
	job := func(id, run int64, name, created, started, completed, conclusion string) raw.Job {
		c, s, e, runner := jmAt(t, created), jmAt(t, started), jmAt(t, completed), "runner-"+name
		step := raw.Step{Number: 1, Name: "Run " + name, Status: "completed", Conclusion: &conclusion, Started: &s, Completed: &e}
		return raw.Job{ID: id, Name: name, RunID: run, Attempt: 1, Created: &c, Started: &s, Completed: &e, Status: "completed",
			Conclusion: &conclusion, RunnerName: &runner, Labels: []string{jmLabel}, Steps: []raw.Step{step}}
	}
	legion := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: jmRepo}, DefaultBranch: "main", Jobs: map[int64][]raw.Job{},
		Sources: []raw.SourceFile{{Repository: jmRepo, Revision: jmRev, Path: jmCI, Content: &ciYAML}}}
	omp := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: "cybermonklabs/oh-my-pi", OccupancyOnly: true}, Jobs: map[int64][]raw.Job{}}
	facts := &selection.Facts{Provenance: []selection.Provenance{}, Paths: []selection.RunPaths{}}
	for day := 1; day <= 7; day++ {
		at := func(clock string) string { return strconv.Itoa(day) + "/" + clock }
		pr, group, push := int64(800+day), int64(900+day), int64(700+day)
		legion.Runs = append(legion.Runs,
			raw.Run{ID: pr, Event: "pull_request", Path: jmCI, HeadBranch: "feature", HeadSHA: jmRev, Status: "completed", Conclusion: "failure",
				Attempt: 1, Created: jmAt(t, at("10:00")), Started: jmAt(t, at("10:00")), Updated: jmAt(t, at("10:19")), PullRequests: []int{101}},
			raw.Run{ID: group, Event: "merge_group", Path: jmCI, HeadBranch: "gh-readonly-queue/main/pr-101-" + jmRev, HeadSHA: jmRev, Status: "completed",
				Conclusion: "success", Attempt: 1, Created: jmAt(t, at("11:00")), Started: jmAt(t, at("11:00")), Updated: jmAt(t, at("11:12")),
				Group: &raw.QueueGroup{Base: "main", PullRequest: 101, BaseSHA: jmRev}})
		legion.Jobs[pr] = []raw.Job{job(pr*10+1, pr, "lint", at("10:00:05"), at("10:00:20"), at("10:05:20"), "success"),
			job(pr*10+2, pr, "test", at("10:00:05"), at("10:01"), at("10:19"), "failure")}
		legion.Jobs[group] = []raw.Job{job(group*10+1, group, "build", at("11:00:05"), at("11:00:30"), at("11:12"), "success")}
		omp.Runs = append(omp.Runs, raw.Run{ID: push, Event: "push", Path: ".github/workflows/ci.yml", HeadBranch: "main", HeadSHA: "c" + jmRev[1:],
			Status: "completed", Conclusion: "success", Attempt: 1, Created: jmAt(t, at("09:00")), Started: jmAt(t, at("09:00")), Updated: jmAt(t, at("09:30"))})
		omp.Jobs[push] = []raw.Job{job(push*10+1, push, "check", at("09:00:05"), at("09:00:10"), at("09:30"), "success")}
		for _, run := range []int64{pr, group} {
			event := "pull_request"
			if run == group {
				event = "merge_group"
			}
			facts.Provenance = append(facts.Provenance, selection.Provenance{Repository: jmRepo, Run: run, Attempt: 1, Event: event, Workflow: jmCI,
				Status: selection.Exact, WorkflowRevision: &selection.Revision{Commit: jmRev, Source: selection.SourceHeadSHA}})
		}
	}
	return capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{jmRepo: legion, "cybermonklabs/oh-my-pi": omp},
		Selection: map[string]*selection.Facts{jmRepo: facts}}
}

// headCI is the head's ci.yaml.
func headCI(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", ".github", "workflows", "ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Recorded-schedule mode checks each run it plays against the workflow at its proven revision. The
// fixture week's runs are proven at a revision whose ci.yaml is a scratch copy of the head's
// without its pull_request trigger: that workflow would start none of the week's seven
// pull_request runs, so the mode fails and names each, runs 801 to 807, and none of the merge_group
// runs, which it would start. Against the head's own ci.yaml the same week does not fail.
func TestRecordedScheduleModeFailsARunItsWorkflowWouldNotStart(t *testing.T) {
	t.Parallel()
	head := headCI(t)
	removed := strings.Replace(head, "  pull_request:\n    types: [opened, reopened, synchronize, ready_for_review]\n", "", 1)
	if removed == head {
		t.Fatal("the head's ci.yaml holds no pull_request trigger to remove")
	}
	from, end := jmAt(t, "08:00"), jmAt(t, "8/00:00")
	for _, row := range []struct {
		name   string
		ciYAML string
		fails  bool
	}{{"without pull_request", removed, true}, {"the head's", head, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := rsWeek(t, row.ciYAML)
			doc, err := selection.SelectRecorded(in.Repositories, in.Selection, selection.SelectionInput{}, selection.WorkloadHistorical)
			if err != nil {
				t.Fatal(err)
			}
			_, err = capacity.RecordedSchedule(in, doc, from, end)
			if !row.fails {
				if err != nil {
					t.Fatalf("the week against the head's ci.yaml failed the mode: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("the week against a ci.yaml with no pull_request trigger did not fail the mode")
			}
			for day := 1; day <= 7; day++ {
				if !strings.Contains(err.Error(), "run "+strconv.Itoa(800+day)+" ") {
					t.Errorf("the mode's failure does not name run %d: %v", 800+day, err)
				}
				if strings.Contains(err.Error(), "run "+strconv.Itoa(900+day)) {
					t.Errorf("the mode's failure names the merge_group run %d: %v", 900+day, err)
				}
			}
		})
	}
}

// Recorded-schedule mode plays the observed jobs of both repositories: over the fixture week, each
// job of cybermonklabs/legion's runs and of oh-my-pi's stands at its raw ready (created_at), start
// and end, with its observed conclusion, as recorded facts; each run is created at its recorded
// creation; and the run makes no draw.
func TestRecordedScheduleModePlaysTheObservedJobs(t *testing.T) {
	t.Parallel()
	in := rsWeek(t, headCI(t))
	doc, err := selection.SelectRecorded(in.Repositories, in.Selection, selection.SelectionInput{}, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	play, err := capacity.RecordedSchedule(in, doc, jmAt(t, "08:00"), jmAt(t, "8/00:00"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := sim.Run(jmWindow(t, "8/00:00", 180, jmPull(t, 101, "10:00")), sim.Options{Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeRecordedSchedule, Arrivals: []sim.CapacityArrival{jmCopy(t, 101, 1, "10:00")},
			Scenario: sim.CopyScenarioFitted, Jobs: jobs.NewRecorded(play)}})
	if err != nil {
		t.Fatal(err)
	}
	records := map[sim.CapacityEventKind]map[string]sim.CapacityEvent{}
	for _, ev := range got.Capacity.Events {
		key := ""
		switch {
		case ev.Job != nil:
			key = ev.Job.Instance
		case ev.Run != nil && ev.Kind == sim.EventWorkflowCreated:
			key = ev.Run.Run
		default:
			continue
		}
		if records[ev.Kind] == nil {
			records[ev.Kind] = map[string]sim.CapacityEvent{}
		}
		if _, twice := records[ev.Kind][key]; twice {
			t.Fatalf("%s of %s stands twice", ev.Kind, key)
		}
		if ev.Provenance != sim.ProvenanceRecorded || !ev.RecordedAt.Equal(ev.At) {
			t.Fatalf("%s of %s at %s is %s, recorded at %s; want a recorded fact at its own moment", ev.Kind, key, ev.At, ev.Provenance, ev.RecordedAt)
		}
		records[ev.Kind][key] = ev
	}
	jobCount := 0
	for _, r := range in.Repositories {
		for _, run := range r.Runs {
			if created := records[sim.EventWorkflowCreated]["recorded:"+strconv.FormatInt(run.ID, 10)]; !created.At.Equal(run.Created) {
				t.Fatalf("run %d was created at %s; want %s", run.ID, created.At, run.Created)
			}
			for _, job := range r.Jobs[run.ID] {
				jobCount++
				id := "recorded:" + strconv.FormatInt(job.ID, 10)
				ready, started, ended := records[sim.EventJobReady][id], records[sim.EventJobStarted][id], records[sim.EventJobEnded][id]
				if ended.Job == nil || !ready.At.Equal(*job.Created) || !started.At.Equal(*job.Started) || !ended.At.Equal(*job.Completed) ||
					ended.Job.Outcome != *job.Conclusion || !ended.Job.SlotReleased || ended.Job.Source.JobID != job.ID {
					t.Fatalf("job %d stood ready at %s, started at %s and ended at %s as %+v; want %s, %s and %s, %s",
						job.ID, ready.At, started.At, ended.At, ended.Job, *job.Created, *job.Started, *job.Completed, *job.Conclusion)
				}
			}
		}
	}
	if jobCount != 7*4 || len(records[sim.EventJobEnded]) != jobCount {
		t.Fatalf("the week's %d jobs gave %d ends", jobCount, len(records[sim.EventJobEnded]))
	}
	if len(got.Capacity.Distributions) != 0 {
		t.Fatalf("the recorded run drew from %+v", got.Capacity.Distributions)
	}
}
