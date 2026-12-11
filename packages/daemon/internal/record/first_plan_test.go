package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// ReadFirstPlan takes the plan in force of the run's own generation where it is not an earlier
// owner's, else the newest plan an owner gave, else none, the steps Legion writes for the run; an
// issue whose group takes no plan takes only its own generation's plan of another source than an
// owner's, and a run of a next change takes only the plan of its own generation that an owner gave
// for it. An owner is an architect of the issue's tree now (GivenByOwner): here the root's
// architect, while LEGION-300's architect, of another tree, is an earlier owner. Each row gives
// its plans in order, a later one given later, and reads the plan the first step of a run of
// LEGION-208 at generation 1 walks.
//
// The control: the newest plan an owner gave read before the plan of the run's own generation
// fails the first two rows and the last, whose plan of generation 0, an owner's, is given after
// the plan of the run's own generation; a next change read as any run fails the row before the
// last, which then takes that plan of generation 0.
func TestFirstPlanTakesItsOwnGenerationThenTheNewestOwnersThenTheDefaultSteps(t *testing.T) {
	t.Parallel()
	// given is a plan in force of LEGION-208: of generation, at version, given by giver, the
	// project's default steps where giver is "".
	type given struct {
		generation uint64
		version    int
		giver      claim.Token
	}
	for _, tc := range []struct {
		name        string
		plans       []given
		takesNoPlan bool
		nextChange  bool
		// want is the generation of the plan taken, and none where the run takes no stored plan.
		want uint64
		none bool
	}{
		{name: "the owner's plan of its own generation", plans: []given{{1, 5, planOwner}, {0, 3, planOwner}}, want: 1},
		{name: "a default of its own generation", plans: []given{{1, 0, ""}, {0, 3, planOwner}}, want: 1},
		{name: "an earlier owner's plan of its own generation, then the owner's newest",
			plans: []given{{0, 3, planOwner}, {1, 5, otherOwner}, {3, 7, otherOwner}}, want: 0},
		{name: "the newest an owner gave, a default of another generation passed", plans: []given{{0, 3, planOwner}, {2, 0, ""}}, want: 0},
		{name: "only earlier owners' plans", plans: []given{{0, 3, otherOwner}}, none: true},
		{name: "no plan", none: true},
		{name: "a group that takes no plan, the owner's plan of its own generation", plans: []given{{1, 5, planOwner}}, takesNoPlan: true, none: true},
		{name: "a group that takes no plan, a default of its own generation", plans: []given{{0, 3, planOwner}, {1, 0, ""}}, takesNoPlan: true, want: 1},
		{name: "a next change, the owner's plan of another generation", plans: []given{{0, 3, planOwner}}, nextChange: true, none: true},
		{name: "a next change, the owner's plan given for it", plans: []given{{1, 5, planOwner}, {0, 3, planOwner}}, nextChange: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				for i, plan := range tc.plans {
					at := planGivenAt.Add(time.Duration(i) * time.Hour)
					if plan.giver != "" {
						version, tasks, steps := ownersPlan(planIssue, plan.generation, plan.version, plan.giver, at)
						putPlan(t, tx, version, tasks, steps)
						continue
					}
					version := PlanVersion{Issue: planIssue, Generation: plan.generation, Version: 0, Source: PlanSourceDefault, GivenAt: at}
					tasks := []PlanTask{{Issue: planIssue, Generation: plan.generation, Task: "default", BlockText: "The project's default steps.", State: TaskWaiting}}
					steps := []PlanStep{{Issue: planIssue, Generation: plan.generation, Task: "default", Position: 1, Role: planStepOne, Type: "implementation"}}
					putPlan(t, tx, version, tasks, steps)
				}
			})
			run := issueFixture(planIssue)
			run.Generation = 1
			if tc.nextChange {
				run.NextChange = 1
			}
			var taken *StoredPlan
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				taken, err = ReadFirstPlan(context.Background(), NewStore(), tx, run, tc.takesNoPlan)
				must(t, err)
			})
			if (taken == nil) != tc.none || taken != nil && taken.Version.Generation != tc.want {
				t.Fatalf("ReadFirstPlan = %+v; want the plan of generation %d, none: %t", taken, tc.want, tc.none)
			}
		})
	}
}

// The batched read of where each admitted issue's first step starts (ReadFirstPhases) decides each
// issue by ReadFirstPlan's rule, in its order, over each of that rule's branches: the phase of the
// first step of the first task with no needs of the plan ReadFirstPlan takes, else of the steps
// Legion writes for the issue's group (the tester's here), as the run's first step starts it. Each
// plan's first step is of a role of its own generation (the planner at 0, the implementer at 1,
// the reviewer at 2 and the acceptance at 3), so a phase names the plan it came from. Each row
// gives its plans in order, a later one given later, and reads LEGION-208 standing at admitted at
// generation 1 under an open gate; the phase is read against ReadFirstPlan's plan in the same
// transaction.
//
// The control: a batched read that took the plan rows of the run's own generation whoever gave
// them fails the row of an earlier owner's plan of its own generation; one that read the first
// task's first step whatever its needs fails the two rows of a first task that waits on another.
func TestTheFirstPhasesReadDecidesEachIssueByReadFirstPlansRule(t *testing.T) {
	t.Parallel()
	roles := map[uint64]string{0: "planner", 1: "implementer", 2: "reviewer", 3: "acceptance"}
	// given is a plan in force of LEGION-208: of generation, at version, given by giver, the
	// project's default steps where giver is "". Its task a has one step, of the role of its
	// generation; where waits is set, a needs a task b, whose one step is of the role second, and
	// which has no step where second is "".
	type given struct {
		generation uint64
		version    int
		giver      claim.Token
		waits      bool
		second     string
	}
	for _, tc := range []struct {
		name        string
		plans       []given
		takesNoPlan bool
		nextChange  bool
		want        phase.Phase
	}{
		{name: "the owner's plan of its own generation", plans: []given{{1, 5, planOwner, false, ""}, {0, 3, planOwner, false, ""}}, want: phase.Implementing},
		{name: "a default of its own generation", plans: []given{{1, 0, "", false, ""}, {0, 3, planOwner, false, ""}}, want: phase.Implementing},
		{name: "an earlier owner's plan of its own generation, then the owner's newest",
			plans: []given{{0, 3, planOwner, false, ""}, {1, 5, otherOwner, false, ""}, {3, 7, otherOwner, false, ""}}, want: phase.Planning},
		{name: "the newest an owner gave, a default of another generation passed", plans: []given{{0, 3, planOwner, false, ""}, {2, 0, "", false, ""}}, want: phase.Planning},
		{name: "only earlier owners' plans", plans: []given{{0, 3, otherOwner, false, ""}}, want: phase.Testing},
		{name: "no plan", want: phase.Testing},
		{name: "a group that takes no plan, the owner's plan of its own generation", plans: []given{{1, 5, planOwner, false, ""}}, takesNoPlan: true, want: phase.Testing},
		{name: "a group that takes no plan, a default of its own generation", plans: []given{{0, 3, planOwner, false, ""}, {1, 0, "", false, ""}}, takesNoPlan: true, want: phase.Implementing},
		{name: "a next change, the owner's plan of another generation", plans: []given{{0, 3, planOwner, false, ""}}, nextChange: true, want: phase.Testing},
		{name: "a next change, the owner's plan given for it", plans: []given{{1, 5, planOwner, false, ""}, {0, 3, planOwner, false, ""}}, nextChange: true, want: phase.Implementing},
		{name: "the owner's plan of its own generation, whose first task waits on a task with no step",
			plans: []given{{1, 5, planOwner, true, ""}}, want: phase.Testing},
		{name: "the owner's plan of its own generation, whose first task waits on the second",
			plans: []given{{1, 5, planOwner, true, "reviewer"}}, want: phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				for i, given := range tc.plans {
					version := PlanVersion{Issue: planIssue, Generation: given.generation, Version: given.version, ArtifactID: planAuthor,
						Source: PlanSourceOwner, GivenBy: given.giver, GivenAt: planGivenAt.Add(time.Duration(i) * time.Hour)}
					if given.giver == "" {
						version.Source, version.ArtifactID = PlanSourceDefault, ""
					}
					tasks := []PlanTask{{Issue: planIssue, Generation: given.generation, Task: "a", PlanVersion: given.version, BlockText: "Build the widget.", State: TaskWaiting}}
					steps := []PlanStep{{Issue: planIssue, Generation: given.generation, Task: "a", Position: 1, Role: roles[given.generation]}}
					if given.waits {
						tasks[0].Needs = []string{"b"}
						tasks = append(tasks, PlanTask{Issue: planIssue, Generation: given.generation, Task: "b", PlanVersion: given.version, BlockText: "Ready the widget.", State: TaskWaiting})
						if given.second != "" {
							steps = append(steps, PlanStep{Issue: planIssue, Generation: given.generation, Task: "b", Position: 1, Role: given.second})
						}
					}
					putPlan(t, tx, version, tasks, steps)
				}
			})
			run := issueFixture(planIssue)
			run.Generation, run.Phase = 1, phase.Admitted
			if tc.nextChange {
				run.NextChange = 1
			}
			first := FirstSteps{
				Defaults:    func([]Assignment) []plan.Step { return []plan.Step{{Role: "tester"}} },
				TakesNoPlan: func([]Assignment) bool { return tc.takesNoPlan },
			}
			approved := 1
			open := map[string]TreeGate{run.Tree: {Rows: map[DesignStep]DesignGate{DesignStepSpec: {LatestVersion: 1, ApprovedVersion: &approved}}}}
			inTx(t, st, func(tx pgx.Tx) {
				phases, err := ReadFirstPhases(context.Background(), tx, NewStore(), []Issue{run}, open, first)
				must(t, err)
				taken, err := ReadFirstPlan(context.Background(), NewStore(), tx, run, tc.takesNoPlan)
				must(t, err)
				ruled := phase.Testing
				if taken != nil && taken.FirstRole() != "" {
					ruled = plan.RunsAs(taken.FirstRole())
				}
				if got := phases[planIssue]; got != tc.want || got != ruled {
					t.Fatalf("the batched read starts %s at %q, want %s, the phase of ReadFirstPlan's plan (%q)", planIssue, got, tc.want, ruled)
				}
			})
		})
	}
}

// Admission reads the usual no-current-plan case in a bounded number of statements. Each issue
// rejects a newer former owner's plan and takes the same current sub-owner's earlier plan.
// The tree and plans are read once for the batch, not once per issue or giver.
func TestFirstPhasesBatchesPlansAndReadsEachTreeOnce(t *testing.T) {
	t.Parallel()
	st, records := migratedStore(t), NewStore()
	root, member := issueFixture(planIssue), issueFixture("LEGION-300")
	member.Tree = root.Tree
	var issues []Issue
	for _, key := range []string{"LEGION-211", "LEGION-212", "LEGION-213", "LEGION-214", "LEGION-215", "LEGION-216"} {
		issue := issueFixture(key)
		issue.Tree, issue.Phase = root.Tree, phase.Admitted
		issues = append(issues, issue)
	}
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		must(t, records.PutIssue(ctx, tx, root))
		must(t, records.PutIssue(ctx, tx, member))
		for _, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
			for _, given := range []struct {
				generation uint64
				giver      claim.Token
			}{{0, otherOwner}, {1, "legion-legion-legion-400-architect"}} {
				version, tasks, steps := ownersPlan(issue.Key, given.generation, 1, given.giver, planGivenAt.Add(time.Duration(given.generation)*time.Hour))
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: given.generation, Task: "b",
					PlanVersion: 1, BlockText: "Review the widget.", State: TaskWaiting})
				steps = append(steps, PlanStep{Issue: issue.Key, Generation: given.generation, Task: "b", Position: 1, Role: "reviewer", Type: "review"})
				putPlan(t, tx, version, tasks, steps)
			}
		}
		approved := 1
		gates := map[string]TreeGate{root.Tree: {Rows: map[DesignStep]DesignGate{DesignStepSpec: {LatestVersion: 1, ApprovedVersion: &approved}}}}
		first := FirstSteps{
			Defaults:    func([]Assignment) []plan.Step { return []plan.Step{{Role: "tester"}} },
			TakesNoPlan: func([]Assignment) bool { return false },
		}
		counting := &queryCountingTx{Tx: tx}
		got, err := ReadFirstPhases(ctx, counting, records, issues, gates, first)
		must(t, err)
		if counting.statements != 4 || len(got) != len(issues) {
			t.Fatalf("first phases = %v in %d statements, want %d phases in four: assignments, own rows, plans in force and one tree", got, counting.statements, len(issues))
		}
		for _, issue := range issues {
			chosen, err := ReadFirstPlan(ctx, records, tx, issue, false)
			must(t, err)
			if chosen == nil || chosen.Version.Generation != 0 || chosen.FirstRole() != "reviewer" ||
				got[issue.Key] != phase.Reviewing || got[issue.Key] != plan.RunsAs(chosen.FirstRole()) {
				t.Fatalf("%s first phase = %s with scalar plan %+v, want its current sub-owner's generation-0 plan, first runnable task b's review", issue.Key, got[issue.Key], chosen)
			}
		}
	})
}
