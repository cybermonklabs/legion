package queue

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// startEveryIssueRule is the admission rule of these runs while the simulator's own, read from
// the record's releases, come with the step that builds them: every issue of the line starts as
// soon as it may, and none of them holds one of the cap's slots, so what a run gives here is the
// merge rule's own work.
type startEveryIssueRule struct{}

func (startEveryIssueRule) Pass(p sim.Pass) sim.Decision {
	var decision sim.Decision
	for _, state := range p.Line {
		decision.Start = append(decision.Start, sim.Start{Key: state.Key})
	}
	return decision
}

func (startEveryIssueRule) WaitStopsPhase(string) bool      { return false }
func (startEveryIssueRule) NextDeadline(sim.Pass) time.Time { return time.Time{} }

func init() {
	mustRegisterAdmission(sim.Rule[sim.AdmissionRule]{
		Name: "test-start-every-issue",
		Doc:  "start every issue of the line as soon as it may, holding no slot back",
		New:  func(sim.Params) (sim.AdmissionRule, error) { return startEveryIssueRule{}, nil },
	})
}

// mustRegisterAdmission registers the admission rule of these runs, as mustRegister does for
// the merge rules of this package: a refusal is this file's own mistake, which no run can meet.
func mustRegisterAdmission(rule sim.Rule[sim.AdmissionRule]) {
	if err := sim.Register(sim.Rules, sim.Admission, rule); err != nil {
		panic(err)
	}
}

// runFixture is the window these runs read: two issues that plan and then merge, each with a
// pull request of acme/repo-1 that the record shows entering the queue while the issue merges,
// each approved at its head, and git's verdict between the two heads showing that the one
// adds a conflict to the other. The record holds a group run of forty minutes for #10 and one
// of ten minutes for #20. The daemon takes each issue out of the workflow at done at the moment
// the record shows its pull request leaving the queue merged, so a run closes each issue when
// its own merge rule merges that pull request.
func runFixture(t *testing.T) window.Window {
	t.Helper()
	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at(t, "08:00"),
		To:           at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
	}
	for _, each := range []struct {
		key, todo, planned, merging, done, closed string
	}{
		{"ACME-1", "10:00", "11:00", "11:00", "11:15", "13:00"},
		{"ACME-2", "10:30", "11:30", "11:30", "11:45", "14:00"},
	} {
		w.Issues[each.key] = &window.Issue{
			Key: each.key, Project: "ACME", Repo: "acme/repo-1",
			Status: []window.StatusAt{{At: at(t, each.todo), Status: "todo"}},
			Labels: []window.LabelsAt{{At: at(t, each.todo), Labels: []string{"legion"}}},
			Timeline: window.IssueTimeline{
				Segments: []window.WorkSegment{
					{Phase: string(phase.Planning), Start: at(t, each.todo), End: at(t, each.planned), EndedBy: "move"},
					{Phase: string(phase.Merging), Start: at(t, each.merging), End: at(t, each.done), EndedBy: "move"},
				},
				Leaves: []window.Leave{{At: at(t, each.closed), Status: "done"}},
			},
		}
	}
	w.Repositories = map[string]*window.Repository{"acme/repo-1": {
		BaseBranch: "main",
		PullRequests: []window.PullRequest{
			{
				Number: 10, Issue: "ACME-1", Base: "main",
				Heads:      []window.PRHead{{SHA: "a1", At: at(t, "09:00"), PathSet: -1}},
				Reviews:    []window.Review{{At: at(t, "10:00"), Actor: "person-1", Head: "a1", State: "approved"}},
				QueueStays: []window.QueueStay{{Entered: at(t, "11:10"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged"}},
			},
			{
				Number: 20, Issue: "ACME-2", Base: "main",
				Heads:      []window.PRHead{{SHA: "b2", At: at(t, "09:00"), PathSet: -1}},
				Reviews:    []window.Review{{At: at(t, "10:30"), Actor: "person-1", Head: "b2", State: "approved"}},
				QueueStays: []window.QueueStay{{Entered: at(t, "11:40"), Exited: at(t, "14:00"), Merged: true, ExitCause: "merged"}},
			},
		},
		MergeGroups: []window.MergeGroup{
			{PullRequest: 10, Base: "main", Start: at(t, "09:00"), End: at(t, "09:40"), Conclusion: "success"},
			{PullRequest: 20, Base: "main", Start: at(t, "09:00"), End: at(t, "09:10"), Conclusion: "success"},
		},
		HeadSHAs:     []string{"a1", "b2"},
		PairVerdicts: []window.PairVerdict{{PR1: 20, Head1: 1, PR2: 10, Head2: 0, Conflict: true, PathCount: 1}},
	}}
	return w
}

// A run of a window hands each queue the pull requests whose stay the record shows, and takes
// the merges the rule makes: an issue leaves the workflow when its pull request has merged, and
// its pull request waits in the merge window as long as that rule holds it.
func TestARunReadsItsQueueThroughTheMergeRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rule string
		done map[string]string
	}{
		{
			// GitHub's queue takes both: #10 enters at 11:10 and its group runs to 11:50:10,
			// #20 enters at 11:40 and its group, built on #10, ends with it, and the two merge
			// together 13.5 seconds later.
			name: "github's queue", rule: "github-queue",
			done: map[string]string{"ACME-1": "11:50:23.5", "ACME-2": "11:50:23.5"},
		},
		{
			// The merge window holds #20 out of the queue while #10, which ranks above it and
			// whose merge it would conflict with, stands in the queue ready. #20 enters when
			// #10 has merged, and merges when its own group has passed.
			name: "the merge window in front of it", rule: "merge-window",
			done: map[string]string{"ACME-1": "11:50:23.5", "ACME-2": "12:00:47"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := sim.Run(runFixture(t), sim.Options{
				Admission: "test-start-every-issue", Merge: row.rule, Priority: "rank", Seed: 1,
			})
			if err != nil {
				t.Fatalf("the run under %s: %v", row.rule, err)
			}
			for key, want := range row.done {
				if done := clock(got.Issues[key].Done); done != want {
					t.Errorf("%s was done at %s; want %s", key, done, want)
				}
			}
		})
	}
}

// A merge queue is the queue of one base branch, and its settings are those of that branch in
// force at the moment: the settings of another branch of the same repository are none of its
// own, and a version of the ruleset's history with no merge queue rule takes the settings away
// rather than leaving the earlier ones standing.
func TestAQueueTakesTheSettingsOfItsOwnBranchAndOfItsOwnTime(t *testing.T) {
	t.Parallel()
	settings := func(branch, from string, params *window.QueueParams) window.QueueSettings {
		return window.QueueSettings{Branch: branch, From: at(t, from), Params: params, Source: "history"}
	}
	oneAtATime := &window.QueueParams{MaxEntriesToBuild: 2, MaxEntriesToMerge: 1, MinEntriesToMerge: 1}
	bothAtOnce := &window.QueueParams{MaxEntriesToBuild: 2, MaxEntriesToMerge: 2, MinEntriesToMerge: 1}
	for _, row := range []struct {
		name     string
		settings []window.QueueSettings
		// together says the two pull requests merge in one group, at one moment.
		together bool
	}{
		{
			name: "the settings of another branch are no settings of this queue",
			settings: []window.QueueSettings{
				settings("main", "08:00", oneAtATime),
				settings("release", "09:00", bothAtOnce),
			},
			together: false,
		},
		{
			name: "a version of the history with no merge queue rule takes the settings away",
			settings: []window.QueueSettings{
				settings("main", "08:00", oneAtATime),
				settings("main", "11:00", nil),
			},
			together: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := runFixture(t)
			w.Repositories["acme/repo-1"].QueueSettings = row.settings
			got, err := sim.Run(w, sim.Options{
				Admission: "test-start-every-issue", Merge: "github-queue", Priority: "rank", Seed: 1,
			})
			if err != nil {
				t.Fatalf("the run: %v", err)
			}
			first, second := got.Issues["ACME-1"].Done, got.Issues["ACME-2"].Done
			if first.Equal(second) != row.together {
				t.Errorf("ACME-1 merged at %s and ACME-2 at %s; want them %s",
					clock(first), clock(second), map[bool]string{true: "merged in one group", false: "merged one at a time"}[row.together])
			}
		})
	}
}

// A repository's queue is the queue of its default branch, whatever branch the window's earliest
// merge stands on. The reader's raw directory stack-branch-first records main as the default
// branch of acme/repo-1, and its earliest merge is on the stack branch stack-ACME-7; main's queue
// merges one entry at a time and the stack branch's two. A run of the base branch and the
// settings the reader built from it merges the two pull requests one at a time, under main's
// settings. A repository whose default branch the window could not read has no base branch, and
// its queue runs under no branch's settings, which are GitHub's own: a group merges up to five
// entries, so the two merge together.
func TestAQueueRunsUnderTheSettingsOfItsRepositorysDefaultBranch(t *testing.T) {
	t.Parallel()
	built, err := raw.Build(filepath.Join("..", "raw", "testdata", "raw", "stack-branch-first"), raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build(stack-branch-first): %v", err)
	}
	read := built.Repositories["acme/repo-1"]
	if read == nil {
		t.Fatal("the reader built no acme/repo-1")
	}
	for _, row := range []struct {
		name       string
		baseBranch string
		together   bool
	}{
		{name: "the base branch the reader read", baseBranch: read.BaseBranch, together: false},
		{name: "a base branch the window could not read", baseBranch: "", together: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := runFixture(t)
			repo := w.Repositories["acme/repo-1"]
			repo.BaseBranch, repo.QueueSettings = row.baseBranch, read.QueueSettings
			got, err := sim.Run(w, sim.Options{
				Admission: "test-start-every-issue", Merge: "github-queue", Priority: "rank", Seed: 1,
			})
			if err != nil {
				t.Fatalf("the run: %v", err)
			}
			first, second := got.Issues["ACME-1"].Done, got.Issues["ACME-2"].Done
			if first.Equal(second) != row.together {
				t.Errorf("under the base branch %q ACME-1 merged at %s and ACME-2 at %s; want them %s", row.baseBranch,
					clock(first), clock(second), map[bool]string{true: "merged in one group", false: "merged one at a time"}[row.together])
			}
		})
	}
}

// rebuildFixture is a window whose record shows no group built again, of issues that each plan
// for an hour from their arrival and then merge for a quarter of an hour, each with one pull
// request of acme/repo-1 that asks to enter the queue ten minutes into that merging: ACME-1's
// #10 at 11:10, ACME-3's #30 at 11:40 and, where conflicting is set, ACME-2's #20 at 11:45. An
// approving review stands on each head from its issue's arrival, but on #20's only from 11:42,
// after #30 asked. The record holds one group run of each pull request, of forty minutes for
// #10, which fails, and of ten minutes for each other, which passes, and git's verdict between
// each two heads, of which only #20's and #30's conflict. It shows #10 leaving the queue at
// 11:50 for its failed checks, with ACME-1 left open, and closes each other issue as its pull
// request leaves the queue merged, so a run closes it at its own merge.
func rebuildFixture(t *testing.T, conflicting bool) window.Window {
	t.Helper()
	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at(t, "08:00"),
		To:           at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: 3}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
	}
	repo := &window.Repository{
		BaseBranch: "main",
		HeadSHAs:   []string{"a1", "b2", "c3"},
		PairVerdicts: []window.PairVerdict{
			{PR1: 10, Head1: 0, PR2: 20, Head2: 1},
			{PR1: 10, Head1: 0, PR2: 30, Head2: 2},
			{PR1: 20, Head1: 1, PR2: 30, Head2: 2, Conflict: true, PathCount: 1},
		},
	}
	w.Repositories = map[string]*window.Repository{"acme/repo-1": repo}
	for _, each := range []struct {
		key, head, arrives, approved string
		number                       int
		group                        time.Duration
		conclusion                   string
		// exited is the moment the record shows the pull request leaving the queue, merged
		// where merged says so, which is also the moment it closes the issue.
		exited string
		merged bool
	}{
		{"ACME-1", "a1", "10:00", "10:00", 10, 40 * time.Minute, "failure", "11:50", false},
		{"ACME-3", "c3", "10:30", "10:30", 30, 10 * time.Minute, "success", "13:30", true},
		{"ACME-2", "b2", "10:35", "11:42", 20, 10 * time.Minute, "success", "14:00", true},
	} {
		if each.number == 20 && !conflicting {
			continue
		}
		arrives := at(t, each.arrives)
		planned := arrives.Add(time.Hour)
		issue := &window.Issue{
			Key: each.key, Project: "ACME", Repo: "acme/repo-1",
			Status: []window.StatusAt{{At: arrives, Status: "todo"}},
			Labels: []window.LabelsAt{{At: arrives, Labels: []string{"legion"}}},
			Timeline: window.IssueTimeline{
				Segments: []window.WorkSegment{
					{Phase: string(phase.Planning), Start: arrives, End: planned, EndedBy: "move"},
					{Phase: string(phase.Merging), Start: planned, End: planned.Add(15 * time.Minute), EndedBy: "move"},
				},
			},
		}
		stay := window.QueueStay{Entered: planned.Add(10 * time.Minute), Exited: at(t, each.exited), ExitCause: "failed-checks"}
		if each.merged {
			stay.Merged, stay.ExitCause = true, "merged"
			issue.Timeline.Leaves = []window.Leave{{At: at(t, each.exited), Status: "done"}}
		}
		w.Issues[each.key] = issue
		repo.PullRequests = append(repo.PullRequests, window.PullRequest{
			Number: each.number, Issue: each.key, Base: "main",
			Heads:      []window.PRHead{{SHA: each.head, At: at(t, "09:00"), PathSet: -1}},
			Reviews:    []window.Review{{At: at(t, each.approved), Actor: "person-1", Head: each.head, State: "approved"}},
			QueueStays: []window.QueueStay{stay},
		})
		repo.MergeGroups = append(repo.MergeGroups, window.MergeGroup{
			PullRequest: each.number, Base: "main", Start: at(t, "09:00"), End: at(t, "09:00").Add(each.group),
			Conclusion: each.conclusion,
		})
	}
	return w
}

// R4's count of the groups a queue built again is the run's own under the merge window, as it is
// under GitHub's queue: the groups that the queue behind the window built, and never the
// record's. In a run of rebuildFixture, #10's group, built at 11:10:10, fails at 11:50:10, and #10
// leaves the queue. #30 entered at 11:40, its merge adding no conflict to #10's, and its group,
// built on #10 at 11:40:10, is taken back then; the queue builds it again at 11:50:30, once the
// rebuild lag has run, and #30 merges at 12:00:43.5. #20 ranks above #30, since the line orders
// work that came back with no moment due by its issue's key, and its merge would add a conflict
// to #30's entry, so the merge window holds it out of the queue from its ask at 11:45 to #30's
// merge (R25 of the merge window's spec, version 37), and the queue builds no group of it before
// then. GitHub's queue alone takes #20 in at 11:45, builds its group on #10 and #30 at 11:45:10,
// and builds that group again at 11:50:30 too.
func TestARunCountsTheGroupsItsQueueBuiltAgain(t *testing.T) {
	t.Parallel()
	const name = "queue[acme/repo-1].rebuiltGroups"
	measured := func(t *testing.T, card sim.Scorecard) float64 {
		t.Helper()
		for _, each := range sim.MeasuresOf(card) {
			if each.Name == name {
				return each.Value
			}
		}
		t.Fatalf("the %s's scorecard holds no measure %s", card.Source, name)
		return 0
	}
	for _, row := range []struct {
		name        string
		rule        string
		conflicting bool
		want        float64
	}{
		{name: "the queue behind the merge window builds #30's group again", rule: "merge-window", want: 1},
		{
			name: "the queue behind the merge window builds #30's group again while the window holds #20 out",
			rule: "merge-window", conflicting: true, want: 1,
		},
		{name: "github's queue alone builds the groups of #30 and #20 again", rule: "github-queue", conflicting: true, want: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := rebuildFixture(t, row.conflicting)
			if recorded := measured(t, sim.Score(w)); recorded != 0 {
				t.Fatalf("the record gives %s as %g; want 0, so that a run's own count stands apart from it", name, recorded)
			}
			got, err := sim.Run(w, sim.Options{
				Admission: "test-start-every-issue", Merge: row.rule, Priority: "rank", Seed: 1,
			})
			if err != nil {
				t.Fatalf("the run under %s: %v", row.rule, err)
			}
			if count := measured(t, got.Scorecard); count != row.want {
				t.Errorf("the run under %s gives %s as %g; want %g", row.rule, name, count, row.want)
			}
		})
	}
}
