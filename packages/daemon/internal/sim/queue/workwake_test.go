package queue

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

type observedAdmission struct {
	sim.AdmissionRule
	passes *[]time.Time
}

func (r observedAdmission) Pass(p sim.Pass) sim.Decision {
	*r.passes = append(*r.passes, p.At)
	return r.AdmissionRule.Pass(p)
}

type observedMerge struct {
	sim.MergeRule
	entered map[int]time.Time
}

func (r observedMerge) Step(q sim.Queue, at time.Time) sim.MergeStep {
	step := r.MergeRule.Step(q, at)
	for _, number := range step.Enters {
		r.entered[number] = at
	}
	return step
}

// The merge window waits for facts of stopped work, not for the clock. #10 waits behind the
// approved head of #20 while both issues wait on children, which stop their acceptance (the
// daemon's own rule stops a phase an open child holds the start of, accepting among them, and
// not merging). #20's work stops at 10:05, resumes at 11:00, and reaches its recorded 10:10 push
// at 11:05. The new head has no approval, so #10 enters then. ACME-2's record closes it done at
// its pull request's recorded merge. No admission pass falls between those facts just to ask the
// stopped work again.
func TestARunLetsHeldWorkIntoTheMergeWindowWhenItsNextFactArrives(t *testing.T) {
	t.Parallel()
	w := window.Window{
		Format: window.Format, Project: "ACME", From: at(t, "08:00"), To: at(t, "14:00"),
		Caps:   []window.CapAt{{At: at(t, "10:00"), Cap: 2}},
		Issues: map[string]*window.Issue{},
	}
	for _, row := range []struct {
		key, child, stopped, ended, closed string
	}{
		{key: "ACME-1", child: "ACME-3", stopped: "10:05", ended: "12:00"},
		{key: "ACME-2", child: "ACME-4", stopped: "10:15", ended: "10:30", closed: "13:00"},
	} {
		w.Issues[row.key] = &window.Issue{
			Key: row.key, Project: "ACME", Repo: "acme/repo-1",
			Priority: []window.PriorityAt{{At: at(t, "10:00"), Priority: map[string]string{"ACME-1": "P0", "ACME-2": "P1"}[row.key]}},
			Status:   []window.StatusAt{{At: at(t, "10:00"), Status: "todo"}},
			Timeline: window.IssueTimeline{Segments: []window.WorkSegment{{
				Phase: string(phase.Accepting), Start: at(t, "10:00"), End: at(t, row.ended), EndedBy: "move",
			}}},
		}
		if row.closed != "" {
			w.Issues[row.key].Timeline.Leaves = []window.Leave{{At: at(t, row.closed), Status: "done"}}
		}
		w.Issues[row.child] = &window.Issue{
			Key: row.child, Project: "ACME",
			Status: []window.StatusAt{
				{At: at(t, row.stopped), Status: "todo"}, {At: at(t, "11:00"), Status: "done"},
			},
			Parents: []window.ParentLink{{Parent: row.key, From: at(t, row.stopped), To: at(t, "11:00")}},
		}
	}
	w.Repositories = map[string]*window.Repository{"acme/repo-1": {
		BaseBranch: "main",
		PullRequests: []window.PullRequest{
			{
				Number: 20, Issue: "ACME-1", Base: "main",
				Heads: []window.PRHead{
					{SHA: "a1", At: at(t, "09:00"), PathSet: -1},
					{SHA: "a2", At: at(t, "10:10"), PathSet: -1},
				},
				Reviews: []window.Review{{At: at(t, "09:00"), Actor: "person-1", Head: "a1", State: "approved"}},
			},
			{
				Number: 10, Issue: "ACME-2", Base: "main",
				Heads: []window.PRHead{{SHA: "b1", At: at(t, "09:00"), PathSet: -1}},
				QueueStays: []window.QueueStay{{
					Entered: at(t, "10:10"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged",
				}},
			},
		},
		MergeGroups: []window.MergeGroup{{
			PullRequest: 10, Base: "main", Start: at(t, "09:00"), End: at(t, "09:01"), Conclusion: "success",
		}},
		HeadSHAs:     []string{"a1", "b1"},
		PairVerdicts: []window.PairVerdict{{PR1: 20, Head1: 0, PR2: 10, Head2: 1, Conflict: true, PathCount: 1}},
	}}
	admission, err := sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, "main")
	if err != nil {
		t.Fatal(err)
	}
	merge, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	priority, err := sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "priority-first")
	if err != nil {
		t.Fatal(err)
	}
	var passes []time.Time
	entered := map[int]time.Time{}
	rules := sim.NewRegistry()
	if err := sim.Register(rules, sim.Admission, sim.Rule[sim.AdmissionRule]{
		Name: "observed", Doc: "observe each admission pass under the main rule",
		New: func(sim.Params) (sim.AdmissionRule, error) { return observedAdmission{admission, &passes}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := sim.Register(rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "observed", Doc: "observe each entry allowed by the merge window",
		New: func(sim.Params) (sim.MergeRule, error) { return observedMerge{merge, entered}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := sim.Register(rules, sim.Priority, sim.Rule[sim.PriorityRule]{
		Name: "priority-first", Doc: "order the line by priority then the recorded rule",
		New: func(sim.Params) (sim.PriorityRule, error) { return priority, nil },
	}); err != nil {
		t.Fatal(err)
	}
	got, err := sim.Run(w, sim.Options{Rules: rules, Admission: "observed", Merge: "observed", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if when := clock(entered[10]); when != "11:05:00" {
		t.Errorf("#10 entered at %s; want 11:05:00, when #20's work reaches its new head", when)
	}
	if done := clock(got.Issues["ACME-2"].Done); done != "11:15:00" {
		t.Errorf("ACME-2 finished at %s; want 11:15:00, after its stopped work resumes and its pull merges", done)
	}
	facts := []string{
		"10:00:00", "10:05:00", "10:10:00", "10:15:00", "11:00:00", "11:05:00",
		"11:05:10", "11:06:10", "11:06:20", "11:06:23.5", "11:06:33.5", "11:15:00", "12:55:00",
	}
	for _, pass := range passes {
		if moment := clock(pass); !slices.Contains(facts, moment) {
			t.Errorf("an admission pass ran at %s, where no arrival, wait, work, head or queue fact falls", moment)
		}
	}
}
