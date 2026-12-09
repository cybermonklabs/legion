package fit

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// fitted is the models of the two windows a forecast of the third reads.
func fitted(t *testing.T) Models {
	t.Helper()
	return Fit([]Window{
		fixture(t, "one", "2001-03-05", 0),
		fixture(t, "two", "2001-03-06", 20),
	}, "abc1234")
}

// forecastOf is the forecast of held out under models, over the seeds given.
func forecastOf(t *testing.T, held Window, models Models, seeds []uint64) Result {
	t.Helper()
	got, err := Forecast(Options{Window: held, Models: models, Seeds: seeds, Commit: "abc1234"})
	if err != nil {
		t.Fatalf("Forecast: %v", err)
	}
	return got
}

// forecasts is the forecast mean of each measure of a result, by the measure's name.
func forecasts(got Result) map[string]float64 {
	means := make(map[string]float64, len(got.Rows))
	for _, row := range got.Rows {
		means[row.Measure] = row.Mean
	}
	return means
}

// The queue signal's rate is the mean over the repositories whose merge queue the window holds:
// a repository the window holds no queue settings of runs no merge queue, and counting it would
// read every queue's wait as shorter than it was.
func TestTheQueueSignalsRateIsTheMeanOverTheQueuesAlone(t *testing.T) {
	t.Parallel()
	w := window.Window{Repositories: map[string]*window.Repository{
		"acme/repo-1": {BaseBranch: "main", QueueSettings: []window.QueueSettings{{Branch: "main", Source: "history"}}},
		"acme/repo-2": {BaseBranch: "main"},
	}}
	waits := map[string]float64{"acme/repo-1": 30}
	if got := meanOverQueues(w, func(repo string) float64 { return waits[repo] }); got != 30 {
		t.Errorf("the mean over the window's queues is %v; want 30, the one queue's own wait", got)
	}
}

// TestAForecastRefusesModelsFittedOnItsWindow proves R5's rule that no fit of a held-out
// window's forecast reads that window.
func TestAForecastRefusesModelsFittedOnItsWindow(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	for _, each := range []struct {
		name string
		held Window
	}{
		{name: "the same name and the same sha256", held: fixture(t, "one", "2001-03-05", 0)},
		{name: "the same sha256 under another name", held: Window{Name: "copy", SHA256: "one-sha"}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			_, err := Forecast(Options{Window: each.held, Models: models, Seeds: []uint64{1}})
			if err == nil {
				t.Fatal("the forecast read models fitted on its own window")
			}
			if !strings.Contains(err.Error(), "one") {
				t.Errorf("the refusal does not name the window: %v", err)
			}
		})
	}
}

// TestAForecastRunsUnderTheRulesTheWindowRan proves R5's "under the rule that its daemon ran":
// the admission rule is the one the window's parts name, the line is the order that rule's own
// line ran in — the recorded releases banded no priority, so `rank` — and the merge queue is
// GitHub's own, under the settings the window holds in force.
func TestAForecastRunsUnderTheRulesTheWindowRan(t *testing.T) {
	t.Parallel()
	got := forecastOf(t, fixture(t, "three", "2001-03-07", 10), fitted(t), []uint64{1, 2})
	want := map[sim.Kind]string{sim.Admission: fixtureRule, sim.Merge: "github-queue", sim.Priority: "rank"}
	for _, rule := range got.Rules {
		if rule.Rule != want[rule.Kind] {
			t.Errorf("the %s rule is %q, want %q", rule.Kind, rule.Rule, want[rule.Kind])
		}
		delete(want, rule.Kind)
	}
	for kind, rule := range want {
		t.Errorf("the forecast names no %s rule, want %q", kind, rule)
	}
	if len(got.Settings) == 0 {
		t.Error("the forecast names no merge queue settings of the window")
	}
}

// TestTheForecastsRebuiltGroupsComeFromTheQueueModel proves that the groups a queue rebuilt
// are the queue model's own count and not the held-out window's record: the record of the
// window shows one group built again, and the forecast, which builds the queue's groups
// itself from the runs the models give, shows another number.
func TestTheForecastsRebuiltGroupsComeFromTheQueueModel(t *testing.T) {
	t.Parallel()
	got := forecastOf(t, fixture(t, "three", "2001-03-07", 10), fitted(t), []uint64{1, 2, 3, 4, 5})
	measure := "queue[" + fixtureRepo + "].rebuiltGroups"
	for _, row := range got.Rows {
		if row.Measure != measure {
			continue
		}
		if row.Recorded != 1 {
			t.Fatalf("the record of the window shows %v groups built again, want 1", row.Recorded)
		}
		if row.Mean == row.Recorded {
			t.Errorf("the forecast gives the record's own %v groups built again, not the queue model's", row.Mean)
		}
		return
	}
	t.Fatalf("the forecast holds no row %q", measure)
}

// A forecast compares each measure the held-out window's record gives with its forecast of it,
// and no measure the record cannot give: the pod-hours of the issues that wait for a slot over a
// span in which an issue waits and before whose end the record observed no pod. The record of
// these fixtures observes no pod, and ACME-8, whose work falls before and after the span, waits
// with no turn through the whole of it; a pod of ACME-8 from 07:50 to 08:30 gives the record half
// an hour of it, which the forecast then compares.
func TestAForecastComparesNoMeasureItsRecordCannotGive(t *testing.T) {
	t.Parallel()
	const measure = "waitingPods.hours"
	models := fitted(t)
	row := func(held Window) (Row, bool) {
		for _, each := range forecastOf(t, held, models, []uint64{1}).Rows {
			if each.Measure == measure {
				return each, true
			}
		}
		return Row{}, false
	}
	if got, ok := row(fixture(t, "three", "2001-03-07", 10)); ok {
		t.Errorf("the forecast compares %s, recorded as %v, with %v, although the record observed no pod",
			measure, got.Recorded, got.Mean)
	}
	observed := fixture(t, "three", "2001-03-07", 10)
	observed.W.Issues["ACME-8"].Timeline.Pods = []window.PodSpan{{
		Start: at(t, "2001-03-07", "07:50"), End: at(t, "2001-03-07", "08:30"), Released: true,
	}}
	got, ok := row(observed)
	if !ok {
		t.Fatalf("the forecast compares no %s, which the record observing a pod gives", measure)
	}
	if got.Recorded != 0.5 {
		t.Errorf("the forecast's row of %s gives the record's value as %v; want 0.5", measure, got.Recorded)
	}
}

// TestAForecastTakesOnlyArrivalsDependenciesAndOtherEntriesFromItsWindow proves R5: a forecast
// reads from the held-out window its arrivals with their priorities and ranks, its
// dependencies and its queues' entries of other projects, and every length and outcome from
// the models. Replacing every length, outcome and turn inside the window moves no forecast, and
// neither does a second send-back round in the record, of another cause; replacing an arrival
// moves one. The send-backs and their rework are the models' alone: models that always send the
// work back after a review run rounds of rework, and models that never do run none.
func TestAForecastTakesOnlyArrivalsDependenciesAndOtherEntriesFromItsWindow(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	seeds := []uint64{1, 2, 3}
	was := forecasts(forecastOf(t, fixture(t, "three", "2001-03-07", 10), models, seeds))

	replaced := fixture(t, "three", "2001-03-07", 10)
	replaceWork(&replaced)
	if got := forecasts(forecastOf(t, replaced, models, seeds)); !reflect.DeepEqual(got, was) {
		for _, name := range sortedNames(was) {
			if got[name] != was[name] {
				t.Errorf("%s forecast %v after every length and outcome was replaced, want %v", name, got[name], was[name])
			}
		}
	}

	// ACME-1's rework after its review asked for changes, implementing from 12:20 to 13:00,
	// becomes ten minutes of implementing, a review of ten minutes that sends the work back
	// again for another cause, and twenty minutes of implementing: the record's forward work,
	// and every moment the issue's other facts stand at, are what they were.
	twice := fixture(t, "three", "2001-03-07", 10)
	one := twice.W.Issues["ACME-1"]
	rework := one.Timeline.Segments[3]
	if one.Timeline.Segments[2].Outcome != "review_rejected" || rework.Phase != string(phase.Implementing) {
		t.Fatalf("the fixture's ACME-1 is not the review round this test reads: %+v", one.Timeline.Segments)
	}
	sentAgain, backAgain := rework.Start.Add(10*time.Minute), rework.Start.Add(20*time.Minute)
	split := []window.WorkSegment{
		{Phase: string(phase.Implementing), Start: rework.Start, End: sentAgain, EndedBy: "move", Outcome: "implementer_completed"},
		{Phase: string(phase.Reviewing), Start: sentAgain, End: backAgain, EndedBy: "move", Outcome: "review_rejected"},
		{Phase: string(phase.Implementing), Start: backAgain, End: rework.End, EndedBy: "move", Outcome: "implementer_completed"},
	}
	one.Timeline.Segments = slices.Replace(one.Timeline.Segments, 3, 4, split...)
	one.Timeline.Turns = slices.Replace(one.Timeline.Turns, 3, 4,
		window.Turn{Role: "implementer", Generation: 1, Start: rework.Start, End: sentAgain, EndedBy: "ended"},
		window.Turn{Role: "reviewer", Generation: 1, Start: sentAgain, End: backAgain, EndedBy: "ended"},
		window.Turn{Role: "implementer", Generation: 1, Start: backAgain, End: rework.End, EndedBy: "ended"})
	one.Timeline.Moves = append(one.Timeline.Moves, window.PhaseMove{
		At: backAgain, From: string(phase.Reviewing), To: string(phase.Implementing),
		Trigger: "review_rejected", Cause: "other_backward",
	})
	if got := forecasts(forecastOf(t, twice, models, seeds)); !reflect.DeepEqual(got, was) {
		for _, name := range sortedNames(was) {
			if got[name] != was[name] {
				t.Errorf("%s forecast %v once the held-out window's record held a second review round, want %v: "+
					"the forecast ran the window's own send-back round", name, got[name], was[name])
			}
		}
	}

	sendsBack := func(chance bool) Models {
		each := fitted(t)
		for at := range each.SendBacks {
			if each.SendBacks[at].Phase != phase.Reviewing {
				continue
			}
			each.SendBacks[at].Causes, each.SendBacks[at].Moves = nil, nil
			if segments := each.SendBacks[at].Segments; chance {
				each.SendBacks[at].Causes = []CauseCount{{Cause: "review_changes", Count: segments}}
				each.SendBacks[at].Moves = []MoveCount{{Cause: "review_changes", To: phase.Implementing, Count: segments}}
			}
		}
		return each
	}
	segmentsDrawn := func(got Result) int {
		for _, drawn := range got.Distributions {
			if drawn.Name == string(sim.DrawnSegment) {
				return drawn.Draws
			}
		}
		return 0
	}
	always := forecastOf(t, fixture(t, "three", "2001-03-07", 10), sendsBack(true), seeds)
	never := forecastOf(t, fixture(t, "three", "2001-03-07", 10), sendsBack(false), seeds)
	if rounds := forecasts(always)["loops[review_changes].rounds"]; rounds == 0 {
		t.Error("models that send the work back after every review ran no round of review_changes")
	}
	if rounds := forecasts(never)["loops[review_changes].rounds"]; rounds != 0 {
		t.Errorf("models that never send the work back after a review ran %v rounds of review_changes, want none", rounds)
	}
	if more, fewer := segmentsDrawn(always), segmentsDrawn(never); more <= fewer {
		t.Errorf("models that send the work back after every review drew %d work segments and models that never do "+
			"%d: each round adds its rework and the review the issue comes back in", more, fewer)
	}

	t.Run("held-out terminal dispositions", checkForecastTerminalDispositions)

	moved := fixture(t, "three", "2001-03-07", 10)
	for at := range moved.W.Issues["ACME-2"].Status {
		moved.W.Issues["ACME-2"].Status[at].At = moved.W.Issues["ACME-2"].Status[at].At.Add(3 * time.Hour)
	}
	for at := range moved.W.Issues["ACME-2"].Labels {
		moved.W.Issues["ACME-2"].Labels[at].At = moved.W.Issues["ACME-2"].Labels[at].At.Add(3 * time.Hour)
	}
	if got := forecasts(forecastOf(t, moved, models, seeds)); reflect.DeepEqual(got, was) {
		t.Error("a later arrival moved no forecast")
	}
}

// A forecast takes another project's entries of its window's queues from the held-out window, and
// every outcome of them from the models fitted on the other windows, the build slot each holds
// included (R5): a group of another project's pull request that the held-out window ran is an
// outcome of it. The held-out window's queue builds one group at a time, the models give another
// project's stay eight hours, and the record shows the other project's pull request 30 building a
// group from 11:00 to 11:05; the same window with that group's recorded end moved to 19:00 must
// give the same forecast.
func TestAForecastTakesNoBuildOfAnotherProjectsEntryFromItsWindow(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	for at := range models.Queues {
		if models.Queues[at].Other {
			models.Queues[at].Merged, models.Queues[at].Removed = []sim.Duration{sim.Duration(8 * time.Hour)}, nil
		}
	}
	seeds := []uint64{1, 2, 3}
	held := func(ends string) Window {
		each := fixture(t, "three", "2001-03-07", 10)
		repo := each.W.Repositories[fixtureRepo]
		repo.QueueSettings[0].Params.MaxEntriesToBuild = 1
		repo.MergeGroups = append(repo.MergeGroups, window.MergeGroup{
			PullRequest: otherPull, Base: "main", BaseSHA: "c1", HeadBranch: "gh-readonly-queue/main/4",
			Start: at(t, "2001-03-07", "11:00"), End: at(t, "2001-03-07", ends), Conclusion: "success",
		})
		return each
	}
	was := forecasts(forecastOf(t, held("11:05"), models, seeds))
	got := forecasts(forecastOf(t, held("19:00"), models, seeds))
	for _, name := range sortedNames(was) {
		if got[name] != was[name] {
			t.Errorf("%s forecast %v once another project's group in the held-out window ended at 19:00, want %v: "+
				"the forecast held the build slot for the window's own group", name, got[name], was[name])
		}
	}
}

// A forecast whose models hold no conflict loop, fitted on windows that hold no whole one, still
// adds the loop a conflict decision finds: its rework and its return are each a length of the
// work segments the models hold, as every draw of a kind the models hold nothing of takes a
// wider pool of the same models. The output names that source: the 26 work segments of the two
// fitted windows, the thirteen of ACME-1, ACME-2 and ACME-3 in each window's span.
func TestAForecastWithNoFittedLoopDrawsItsLoopsFromTheFittedSegments(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	models.Loops = nil
	got := forecastOf(t, fixture(t, "three", "2001-03-07", 10), models, []uint64{1, 2, 3, 4, 5})
	const want = "no conflict loop the models hold: each loop's rework and return are lengths of " +
		"the 26 work segments of the windows the models were fitted on"
	for _, drawn := range got.Distributions {
		if drawn.Name != string(sim.DrawnConflictLoop) {
			continue
		}
		if drawn.From != want || drawn.Draws == 0 {
			t.Errorf("the forecast drew %d conflict loops from %q; want at least one from %q", drawn.Draws, drawn.From, want)
		}
		return
	}
	t.Errorf("the forecast added no conflict loop; its distributions are %+v", got.Distributions)
}

// replaceWork replaces every length, outcome and turn inside the window: each work segment
// runs for a third of its recorded length and ends with another word, each send-back takes
// another cause, each stay in a merge queue ends at another moment with another outcome, each
// ask is answered at another moment, and each check and each merge group ends at another
// moment with another result. Each segment keeps its start, which is where the work of the
// issue stands in the order of its own work.
func replaceWork(each *Window) {
	for _, iss := range each.W.Issues {
		for at := range iss.Timeline.Segments {
			segment := &iss.Timeline.Segments[at]
			segment.End = segment.Start.Add(segment.End.Sub(segment.Start) / 3)
			segment.Outcome = "tester_failed"
		}
		for at := range iss.Timeline.Turns {
			turn := &iss.Timeline.Turns[at]
			turn.End = turn.Start.Add(turn.End.Sub(turn.Start) / 4)
			turn.Role = "tester"
		}
		for at := range iss.Timeline.Moves {
			iss.Timeline.Moves[at].Cause = "test_failed"
			iss.Timeline.Moves[at].Trigger = "tester_failed"
		}
		for at := range iss.Timeline.MergeStateReads {
			iss.Timeline.MergeStateReads[at].Mergeable = "CONFLICTING"
			iss.Timeline.MergeStateReads[at].MergeState = "dirty"
		}
		for at := range iss.Asks {
			ask := &iss.Asks[at]
			ask.Answered = ask.Opened.Add(4 * time.Hour)
		}
	}
	for _, repo := range each.W.Repositories {
		for at := range repo.PullRequests {
			pull := &repo.PullRequests[at]
			for stay := range pull.QueueStays {
				pull.QueueStays[stay].Exited = pull.QueueStays[stay].Entered.Add(97 * time.Minute)
				pull.QueueStays[stay].Merged = !pull.QueueStays[stay].Merged
				pull.QueueStays[stay].ExitCause = "head-pushed"
			}
			for check := range pull.Checks {
				pull.Checks[check].Ended = pull.Checks[check].Started.Add(44 * time.Minute)
				pull.Checks[check].Conclusion = "cancelled"
			}
		}
		for at := range repo.MergeGroups {
			group := &repo.MergeGroups[at]
			group.End = group.Start.Add(51 * time.Minute)
			group.Conclusion = "cancelled"
		}
	}
}

// sortedNames is the names of a map of measures in order, so that a failure reads the same way
// each time.
func sortedNames(means map[string]float64) []string {
	names := make([]string, 0, len(means))
	for name := range means {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// TestTheForecastIsTheSameFromTheSameWindowsAndSeeds proves k15's premise: one held-out
// window, one fit and one set of seeds give one forecast.
func TestTheForecastIsTheSameFromTheSameWindowsAndSeeds(t *testing.T) {
	t.Parallel()
	seeds := []uint64{1, 2, 3, 4, 5}
	first := forecastOf(t, fixture(t, "three", "2001-03-07", 10), fitted(t), seeds)
	again := forecastOf(t, fixture(t, "three", "2001-03-07", 10), fitted(t), seeds)
	if !reflect.DeepEqual(first, again) {
		t.Error("two forecasts of one window under one fit and one set of seeds differ")
	}
}

// A forecast draws every conflict of the held-out window through the conflict model fitted on
// the other windows (R2, R5): it takes no outcome of the window it forecasts, so each read of
// a merge state it reaches is the model's draw, and the conflicts it reports by phase are
// those draws. A forecast that counted conflicts as plain send-backs instead would report
// none of them here.
func TestAForecastDrawsItsConflictsThroughTheFittedModel(t *testing.T) {
	t.Parallel()
	got := forecastOf(t, fixture(t, "three", "2001-03-07", 10), fitted(t), []uint64{1, 2, 3, 4, 5})
	drawn := 0.0
	for _, each := range got.Conflicts {
		drawn += each.Forecast
	}
	if drawn <= 0 {
		t.Errorf("the forecast drew %v conflicts over its phases; want the model's own draws", drawn)
	}
	if got.ReadsLogged+got.ReadsBuilt == 0 {
		t.Error("the forecast answered no read of a merge state, so it drew no conflict of the model")
	}
}

// TestTheForecastDocumentHoldsEveryRowTheCheckNames is the inventory of k5-forecast's negative
// control: a document fails the check when it leaves out, for a measure of R4, the recorded
// value, the forecast mean with its 95% interval or the error; when it leaves out the waits in
// the admission line, the waits in each merge queue or the rebuilt groups; when it names fewer
// than five measures with the largest errors, or one without its cause or the words "no cause
// found" and the assumption of R3 that it puts in doubt; when it has no run with recorded
// lengths and outcomes; or when the fit manifest of a held-out window's forecast names that
// window. The document also says where each merge queue's settings came from and from when:
// a version of the ruleset's history from its time on, or the branch's rules that the
// collection read, at the time it read them, for the whole window.
func TestTheForecastDocumentHoldsEveryRowTheCheckNames(t *testing.T) {
	t.Parallel()
	// This presence test needs a record that gives every measure. The fixture's reach-only
	// ACME-8 ends its implementing work at 07:50 and records no move before its merging work
	// at 20:10, so its capacity-only readiness is unestablished and the record cannot give
	// waitOnlyForSlot (TestAForecastComparesNoMeasureItsRecordCannotGive covers that refusal).
	// Here its implementing work stays under way up to the merging work, an independent witness.
	held := fixture(t, "three", "2001-03-07", 10)
	reach := held.W.Issues["ACME-8"]
	reach.Timeline.Segments[0].End = reach.Timeline.Segments[1].Start
	got := forecastOf(t, held, fitted(t), []uint64{1, 2, 3, 4, 5})
	got.Settings = append(got.Settings, sim.QueueSettingsUsed{
		Repo: "acme/repo-2", Branch: "main", Source: "taken", ReadAt: at(t, "2001-03-09", "10:00"),
	})
	var doc strings.Builder
	if err := got.Write(&doc); err != nil {
		t.Fatalf("Write: %v", err)
	}
	text := doc.String()

	for _, says := range []string{
		"The merge queue of " + fixtureRepo + " on the branch main ran with the settings of a version of its ruleset's history, in force from 2001-03-07T08:00:00Z on.\n",
		"The merge queue of acme/repo-2 on the branch main ran with the settings of the branch's rules that the collection read at 2001-03-09T10:00:00Z.\n",
		"GitHub refused the ruleset's history, so the window takes these settings for the whole window.\n",
	} {
		if !strings.Contains(text, says) {
			t.Errorf("the document holds no %q:\n%s", says, text)
		}
	}
	for _, measure := range []string{
		"done", "waitOnlyForSlot.average", "startedWithoutSlot.average", "pastReview.holding.average",
		"lineWait.firstStart.medianMinutes", "lineWait.return.medianMinutes", "priorityTaken",
		"loops[conflict].rounds", "waits[blocker_done].count", "slotHours.inTurn", "inFlight.average",
		"urgent.P0.issues", "queue[" + fixtureRepo + "].toMerge.medianMinutes",
		"queue[" + fixtureRepo + "].toRemoval.medianMinutes", "queue[" + fixtureRepo + "].rebuiltGroups",
	} {
		if !strings.Contains(text, measure) {
			t.Errorf("the document names no measure %q", measure)
		}
	}
	for _, heading := range []string{
		"## The measures", "## The five largest errors", "## The signals", "## The conflicts by phase",
		"## The classifier", "## The fit", "| recorded | forecast mean | 95% interval | error | relative error | recorded lengths |",
	} {
		if !strings.Contains(text, heading) {
			t.Errorf("the document holds no %q", heading)
		}
	}
	// The run with the window's recorded lengths and outcomes gives the last value of each row.
	if !slices.ContainsFunc(got.Rows, func(row Row) bool { return row.WithRecorded != 0 }) {
		t.Error("no measure holds a value of the run with the window's recorded lengths and outcomes")
	}
	for _, row := range got.Rows {
		line, _, _ := strings.Cut(text[strings.Index(text, "\n| "+row.Measure+" | ")+1:], "\n")
		if !strings.HasSuffix(line, " | "+sim.Number(row.WithRecorded)+" |") {
			t.Errorf("the document's row of %s is %q; want it to end with %s, the run with recorded lengths",
				row.Measure, line, sim.Number(row.WithRecorded))
		}
	}
	if len(got.Largest) != 5 {
		t.Errorf("the document names %d measures with the largest errors, want 5", len(got.Largest))
	}
	for _, miss := range got.Largest {
		if miss.Cause == "" {
			t.Errorf("%s has no cause and not the words \"no cause found\"", miss.Measure)
		}
		if len(miss.Assumptions) == 0 {
			t.Errorf("%s names no assumption of R3 that it puts in doubt", miss.Measure)
		}
	}
	if len(got.Signals) == 0 {
		t.Error("the document gives no signal its recorded and forecast rate")
	}
	for _, each := range got.Manifest.Windows {
		if each.SHA256 == got.SHA256 {
			t.Errorf("the fit manifest names the held-out window %s", each.Name)
		}
	}
	if got.Agreement.Removals == 0 {
		t.Error("the document counts no removal whose cause came from the classifier")
	}
}

// A forecast draws every conflict from the models, so a reader weighs its conflicts by how
// many of them git could have answered at all. The document names each read of a merge state
// and each question between two heads the window holds no verdict of git's for: the pull
// request, the head it names, the base commit or the other pull request with its own head,
// and what the window records of the input it lacks, so that a window whose repository no
// clone held says so of each of its reads.
func TestTheDocumentNamesEachReadGitCouldNotAnswer(t *testing.T) {
	t.Parallel()
	lacking := "no clone of " + fixtureRepo + " was given, so git read nothing of it"
	tooMany := "the repository holds more pairs than a collection merges"
	held := fixture(t, "three", "2001-03-07", 10)
	held.W.Unreadable = []window.UnreadableInput{{
		Kind: "git", Subject: fmt.Sprintf("%s#%d@h1", fixtureRepo, firstPull), Reason: "head-unreachable",
		Detail: lacking,
	}}
	got := forecastOf(t, held, fitted(t), []uint64{1, 2, 3})
	want := sim.UnansweredRead{
		Repo: fixtureRepo, PullRequest: firstPull, Head: "h1", Base: "c1", Reason: "missing",
		Lacks: "head-unreachable", Detail: lacking,
	}
	if !slices.Contains(got.Unanswered, want) {
		t.Errorf("the forecast named the reads git could not answer %+v; want %+v among them", got.Unanswered, want)
	}
	// A question between two heads names the other pull request with the head it stood on,
	// where a read of a merge state names the base commit.
	got.Unanswered = append(got.Unanswered, sim.UnansweredRead{
		Repo: fixtureRepo, PullRequest: firstPull, With: secondPull, Head: "h1", OtherHead: "h2",
		Reason: "missing", Lacks: "pair-bound", Detail: tooMany,
	})
	var doc strings.Builder
	if err := got.Write(&doc); err != nil {
		t.Fatalf("Write: %v", err)
	}
	text := doc.String()
	for _, says := range []string{
		"## The reads git could not answer",
		"| " + fixtureRepo + " | #10 | h1 | c1 | head-unreachable | " + lacking + " |",
		"| " + fixtureRepo + " | #10 | h1 | #20 h2 | pair-bound | " + tooMany + " |",
	} {
		if !strings.Contains(text, says) {
			t.Errorf("the document holds no %q:\n%s", says, text)
		}
	}
}
