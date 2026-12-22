package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// todaysStoredSteps is the steps of a project that names no default_steps, as the walk stores
// them (stepsOfTask): today's line up to the owner's acceptance, each with the type of its role,
// the tester before the reviewer.
var todaysStoredSteps = []string{"planner/planning", "implementer/implementation", "tester/testing", "reviewer/review", "acceptance:owner/review"}

// engineRunningByDefault is returnEngine for a project whose default_steps are words
// (config.Project.RunsByDefault, which the daemon wires as Config.DefaultSteps).
func engineRunningByDefault(t *testing.T, words ...string) *Engine {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatal(err)
	}
	engine := returnEngine()
	engine.cfg.DefaultSteps = steps
	return engine
}

// assertDefaultPlan fails unless key's run at generation holds the plan of the default steps
// alone: version 0 of the source default, with no document and no giver, and one task,
// default, whose block text says so and whose steps are steps, run by default.
func assertDefaultPlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64, steps []string) {
	t.Helper()
	if stored == nil {
		t.Fatalf("%s at generation %d holds no plan rows, want the default steps", key, generation)
	}
	if v := stored.Version; v.Issue != key || v.Generation != generation || v.Version != 0 || v.Source != record.PlanSourceDefault ||
		v.ArtifactID != "" || v.GivenBy != "" {
		t.Fatalf("the version in force of %s = %+v, want version 0 of the source default with no document and no giver", key, v)
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("the tasks of %s = %+v, want the one task default", key, stored.Tasks)
	}
	if task := stored.Tasks[0]; task.Task != plan.DefaultTask || task.PlanVersion != 0 || task.BlockText != "The project's default steps." ||
		!task.StepsByDefault {
		t.Fatalf("the one task of %s = %+v, want default of version 0, its text the project's default steps, run by default", key, task)
	}
	if got := stepsOfTask(stored, plan.DefaultTask); !reflect.DeepEqual(got, steps) {
		t.Fatalf("the steps of default = %v, want %v", got, steps)
	}
}

// An issue whose owner gives no plan stores the project's default steps at the start of its work
// (StartFirstPhase's gateOpened): one version 0 of the source default, one task default, the
// project's default_steps, and the first of them running, which is planning for a project that
// names none and implementing for `default_steps: [implementer, reviewer]`, whose run starts no
// planner. An owner's plan whose one block names no steps stores the project's default steps under
// the block's id, and the first step writes no default plan beside it.
func TestAnIssueWithNoPlanStoresTheDefaultSteps(t *testing.T) {
	t.Parallel()
	t.Run("a project that names no default_steps stores today's line and starts planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		assertDefaultPlan(t, now.plan, root.Key, root.Generation, todaysStoredSteps)
		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 1 {
			t.Fatalf("the planner's starts = %+v, want one", planners)
		}
	})

	t.Run("default_steps implementer reviewer starts implementing, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		steps := []string{"implementer/implementation", "reviewer/review"}
		assertDefaultPlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation, steps)
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, steps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none: the project's default steps name no planner", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("an owner's block that names no steps stores the project's default steps under its id", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget."))))

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if task := now.task(t); task.Task != "a" || !task.StepsByDefault {
			t.Fatalf("the one task = %+v, want a, whose block named no steps", task)
		}
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v: the owner's task on the project's default steps, and no default plan", root.Key, got, want)
		}
	})
}

// An owner's plan starts its first step: `implementer reviewer` given while the root stands
// at admitted starts implementing at its first step, and no planner claim starts. A plan the owner
// gave at generation 0 for a child the daemon had not recorded is carried to the child's
// generation when its first step starts (StartFirstPhase), each task from its start, and the child
// walks it; the rows at generation 0 stay. Where the first step passes over an earlier owner's
// plan of the child's own generation and carries the owner's plan of generation 0, the log line
// and the notice name the plan it runs: the carried one. The twin: a child whose owner gave no
// plan runs the default steps, from planning.
func TestAnOwnersPlanStartsItsFirstStep(t *testing.T) {
	t.Parallel()
	const notTaken = "workflow: a plan of an earlier owner is not taken"

	t.Run("a plan given at admitted starts its first step, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

		firstStep(t, pool, engine, root.Key)

		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := planStandingOf(t, pool, engine, root.Key, root.Generation).versions; !reflect.DeepEqual(got, []string{"1 owner"}) {
			t.Fatalf("the versions of %s = %v, want the owner's alone", root.Key, got)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("a plan given at generation 0 for a child is carried to its generation", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 1),
			ownersPlan(t, "LEGION-209", 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v, the owner's plan carried from generation 0", got, want)
		}
		if got := planRowsOf(t, pool, "LEGION-209"); got != [3]int{2, 2, 4} {
			t.Fatalf("the plan rows of LEGION-209 = %v, want the plan at generation 0 and its copy at generation 1", got)
		}
		if planners := roleStartsOf(t, pool, "LEGION-209", claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if strings.Contains(logged.String(), notTaken) || len(noticesOf(t, pool, "LEGION-209", "plan-not-taken")) != 0 {
			t.Fatalf("the carry of the owner's plan logged or told a plan not taken:\n%s", logged.String())
		}
		// The child's architect is told the phase the child starts, its plan's first step.
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts implementing under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})

	t.Run("a plan passed over at the child's generation names the carried plan it runs", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		earlier, owner := architectOf(t), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		mustTake(t, "the earlier owner's version 1", applyFacts(t, pool, engine)(planID("LEGION-209", 1, 1),
			ownersPlan(t, "LEGION-209", 1, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-209")
		given := ownersPlan(t, "LEGION-209", 0, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		given.GivenBy = owner
		mustTake(t, "the owner's version 2 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 2), given))
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		assertWalksAt(t, pool, engine, "LEGION-209", phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := stepsOfTask(planStandingOf(t, pool, engine, "LEGION-209", 1).plan, "a"); !reflect.DeepEqual(got, []string{"implementer/implementation", "reviewer/review"}) {
			t.Fatalf("the steps LEGION-209 walks = %v, want the owner's, carried", got)
		}
		runs := "version 2 of document " + planArtifact + ", given by " + string(owner)
		if line := `msg="` + notTaken + `" issue=LEGION-209 generation=1 version=1 document=` + planArtifact + " giver=" + string(earlier) + ` runs="` + runs + `"`; strings.Count(logged.String(), notTaken) != 1 || !strings.Contains(logged.String(), line) {
			t.Fatalf("the log =\n%s\nwant the one line %s", logged.String(), line)
		}
		want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of LEGION-209 took no plan of an earlier owner: version 1 of document " +
			planArtifact + ", given by " + string(earlier) + ". It runs " + runs + ". To run a plan it did not take, give it again with register_plan as your own."}}
		if got := noticesOf(t, pool, "LEGION-209", "plan-not-taken"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, want)
		}
	})

	t.Run("the twin: a child whose owner gave no plan runs the default steps from planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-209", "LEGION-208")

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v", got, want)
		}
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts planning under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})
}

func TestFirstStartAgreesWithChildrenFirstOnTheOwnersPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := gatedStepEngine(config.DesignGateRootIssues, nil)
	root := stepRoot(t, pool, phase.Admitted)
	const child = "LEGION-209"
	approved := 1
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved})
	seedMirrorChild(t, pool, child, "todo", root.Key)

	readWait := func() (wait record.ChildWait, waits bool) {
		t.Helper()
		counts := &firstPlanReadCount{Store: engine.store}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			facts, err := record.ReadLineFactsUnder(t.Context(), tx, counts, root.Project, []record.Issue{root}, engine.GatedSteps(),
				record.SlotRule{}, ghrepo.Renames{})
			if err != nil {
				return err
			}
			wait, waits = record.ChildWaitsOf(facts)[root.Key]
			return nil
		})
		if counts.plans != 0 {
			t.Errorf("admission loaded %d full plans for a first start with no earlier owner's work to retain, want none", counts.plans)
		}
		return
	}
	if wait, waits := readWait(); !waits || len(wait.Open) != 1 || wait.Open[0].Key != child {
		t.Fatalf("before the owner gives a plan, admission has wait %+v, want a wait on %s", wait, child)
	}
	seedStepsPlan(t, pool, root.Key, 0, "implementer", "reviewer")
	if stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan; stored != nil {
		t.Fatalf("before the first step, generation %d holds %+v, want no plan there", root.Generation, stored.Version)
	}

	if wait, waits := readWait(); waits {
		t.Errorf("admission holds the first step on %+v, want no children-first wait with the owner's generation-zero plan", wait.Open)
	}
	firstStep(t, pool, engine, root.Key)
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	if stored == nil {
		t.Fatal("the first step stored no plan")
	}
	if got := stored.Version; got.Source != record.PlanSourceOwner || got.Version != 2 || got.ArtifactID != "plan-artifact" {
		t.Fatalf("the first step stored %+v, want version 2 of the owner's plan from generation zero", got)
	}
}

func TestFirstStartAgreesWithChildrenFirstOnARetainedEarlierOwnersPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := gatedStepEngine(config.DesignGateRootIssues, nil)
	root := stepRoot(t, pool, phase.Admitted)
	const child, former = "LEGION-209", "LEGION-210"
	approved := 1
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved})
	seedMirrorChild(t, pool, child, "todo", root.Key)
	seedIssue(t, pool, record.Issue{Key: former, Tree: former, Project: root.Project,
		Repo: root.Repo, GitHubRepo: root.GitHubRepo, DefaultBranch: root.DefaultBranch,
		Generation: 1, OwnState: record.IssueDone, Phase: phase.Done, Status: "backlog"})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"implementer:b", "tester"}, agents: []claim.Agent{"impl-b", "tester"}, state: record.TaskWaiting})
	branch := claim.IssueBranch(root.Key)
	seedTaskBranch(t, pool, root.Key, "b", branch)
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 43, Branch: branch, Base: root.DefaultBranch,
		HeadSHA: "head-b", State: record.PullRequestOpen})
	execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
		root.Key, string(treeRoleToken(t, former, claim.RoleArchitect)))

	var waits bool
	seedRecord(t, pool, func(tx pgx.Tx) error {
		facts, err := record.ReadLineFactsUnder(t.Context(), tx, engine.store, root.Project, []record.Issue{root}, engine.GatedSteps(),
			record.SlotRule{}, ghrepo.Renames{})
		if err == nil {
			_, waits = record.ChildWaitsOf(facts)[root.Key]
		}
		return err
	})
	firstStep(t, pool, engine, root.Key)
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	if _, ok := stored.TaskOf("b"); !ok || !stored.Explicit() {
		t.Fatalf("the first step did not keep the former owner's task with work: %+v", stored)
	}
	if waits == stored.Explicit() {
		t.Fatalf("admission waits for %s: %t; first step took the former owner's explicit plan: %t; want both to judge the same plan",
			child, waits, stored.Explicit())
	}
}

// The admission pass's children-first read and the first step choose one first plan, also where
// the first step keeps an earlier plan for its work (selectFirstPlan): a root re-admitted at a
// second generation whose first generation's owner plan has a run of step 1 that did not merge. In
// the first case an earlier owner, no architect of the tree now, gave that plan and no current
// owner gave one; in the second the root's experiment group runs the project's default steps and
// its owner gave that plan. In each the first step keeps that owner's plan, whose tasks bind no
// child, so admission holds no children-first wait on the open child. The control of each is the
// same root with no run of the earlier plan: the first step passes the plan over and takes the
// default steps, and admission holds the wait. Each root's pull request #42 is deleted, so the run
// is the earlier plan's only work: #42 is on the issue's branch, which the plan's one task takes, so
// it would be that task's work in each case. The fault it catches is admission choosing by
// record.FirstPlanVersion alone, which keeps no earlier plan: it holds the wait where the first
// step takes the kept owner's plan.
func TestFirstStartAgreesWithChildrenFirstOnAKeptEarlierPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		defaultGroup bool
		ran          bool
	}{
		{name: "an earlier owner's plan with work", ran: true},
		{name: "control: an earlier owner's plan with no work"},
		{name: "a default group's owner plan with work", defaultGroup: true, ran: true},
		{name: "control: a default group's owner plan with no work", defaultGroup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := gatedStepEngine(config.DesignGateRootIssues, nil)
			root := stepRoot(t, pool, phase.Admitted)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			const present, former, child = "LEGION-209", "LEGION-210", "LEGION-211"
			recordedAt(t, pool, present, root.Tree)
			giver := former
			if tc.defaultGroup {
				giver = present
				drawnInto(t, pool, root.Key, "planning", "b", "default")
			}
			first := root.Generation
			fact := ownersPlan(t, root.Key, first, 1, keyed(t, "a", "", []string{"implementer:a", "reviewer:a"}))
			fact.GivenBy = claim.Token(treeRoleToken(t, giver, claim.RoleArchitect))
			version, tasks, steps := givenRows(fact, givenVersion{source: record.PlanSourceOwner}, engine.cfg.DefaultSteps, engine.cfg.Deployment, stepClock)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.PutPlan(t.Context(), tx, version, tasks, steps)
			})
			if tc.ran {
				seedRun(t, pool, root.Key, first, "a", 1, claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), false)
			}
			next := first + 1
			execSQL(t, pool, `update issues set generation = $2, phase = 'admitted' where key = $1`, root.Key, int64(next))
			approved := 1
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved})
			seedMirrorChild(t, pool, child, "todo", root.Key)

			readmitted := issueOf(t, pool, engine, root.Key)
			var waits bool
			seedRecord(t, pool, func(tx pgx.Tx) error {
				facts, err := record.ReadLineFactsUnder(t.Context(), tx, engine.store, readmitted.Project, []record.Issue{readmitted}, engine.GatedSteps(),
					record.SlotRule{}, ghrepo.Renames{})
				if err != nil {
					return err
				}
				_, waits = record.ChildWaitsOf(facts)[root.Key]
				return nil
			})
			firstStep(t, pool, engine, root.Key)
			stored := planStandingOf(t, pool, engine, root.Key, next).plan
			if stored == nil {
				t.Fatalf("the first step of %s stored no plan at generation %d", root.Key, next)
			}
			kept := stored.Version.Source == record.PlanSourceOwner
			if kept != tc.ran {
				t.Fatalf("the first step took %+v; want the owner's plan kept exactly where its task has a run: the case's own premise", stored.Version)
			}
			if waits == kept {
				t.Errorf("admission holds a children-first wait on %s: %t, and the first step took a plan of source %q; want the wait exactly where the first step takes no owner's plan",
					child, waits, stored.Version.Source)
			}
		})
	}
}

type firstPlanReadCount struct {
	record.Store
	current, inForce, trees, plans int
}

func (s *firstPlanReadCount) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	s.plans++
	return s.Store.Plan(ctx, tx, issue, generation)
}

func (s *firstPlanReadCount) CurrentPlanVersions(ctx context.Context, tx pgx.Tx, issues []string) (map[string]record.PlanVersion, error) {
	s.current++
	return s.Store.CurrentPlanVersions(ctx, tx, issues)
}

func (s *firstPlanReadCount) PlansInForce(ctx context.Context, tx pgx.Tx, issue string) ([]record.PlanVersion, error) {
	s.inForce++
	return s.Store.PlansInForce(ctx, tx, issue)
}

func (s *firstPlanReadCount) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	s.trees++
	return s.Store.TreeIssues(ctx, tx, tree)
}

func TestFirstStepReadsAndJudgesItsOwnerPlansOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		group  string
		source string
	}{
		{name: "owner plan", source: record.PlanSourceOwner},
		{name: "default group", group: "default", source: record.PlanSourceDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			const present, former = "LEGION-209", "LEGION-210"
			recordedAt(t, pool, present, root.Tree)
			for gen, giver := range []string{present, former} {
				fact := ownersPlan(t, root.Key, uint64(gen), gen+1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
				fact.GivenBy = claim.Token(treeRoleToken(t, giver, claim.RoleArchitect))
				version, tasks, steps := givenRows(fact, givenVersion{source: record.PlanSourceOwner}, engine.cfg.DefaultSteps, engine.cfg.Deployment, stepClock)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return engine.store.PutPlan(t.Context(), tx, version, tasks, steps)
				})
			}
			if tc.group != "" {
				// #42, on the issue's branch, is work of the owner plan's task, and a default group
				// keeps an owner plan with work (record.KeepFirstPlan); the group's case reads plans
				// with none.
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
				})
				drawnInto(t, pool, root.Key, "planning", "b", tc.group)
			}
			counts := &firstPlanReadCount{Store: engine.store}
			engine.store = counts

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.planFirstStep(ctx, tx, root)
			})

			if counts.current != 1 || counts.inForce != 1 || counts.trees != 2 {
				t.Errorf("reads: %d current, %d in force, %d trees; want 1, 1, 2 (one tree read for each non-root giver)",
					counts.current, counts.inForce, counts.trees)
			}
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
			if stored == nil || stored.Version.Source != tc.source {
				t.Fatalf("stored plan = %+v, want source %s", stored, tc.source)
			}
			if tc.source == record.PlanSourceOwner && stored.Version.Version != 1 {
				t.Fatalf("stored version = %+v, want the present owner's version 1, not the former owner's version 2", stored.Version)
			}
		})
	}
}

// givenAs stores version of a plan of the one task id task, its implementer and reviewer keyed by
// it, as the architect of giver gave it for key at generation.
func givenAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, giver string, generation uint64, version int, task string) {
	t.Helper()
	fact := ownersPlan(t, key, generation, version, keyed(t, task, "", []string{"implementer:" + task, "reviewer:" + task}))
	fact.GivenBy = claim.Token(treeRoleToken(t, giver, claim.RoleArchitect))
	given, tasks, steps := givenRows(fact, givenVersion{source: record.PlanSourceOwner}, engine.cfg.DefaultSteps, engine.cfg.Deployment, stepClock)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.PutPlan(t.Context(), tx, given, tasks, steps)
	})
}

// A first step passes over an earlier owner's plan whose work sits only on task ids its owner's
// plan keeps (record.KeepFirstPlan): the root's present owner gave a plan of task a at generation
// 0, and a former owner, no architect of the tree now, gave a plan of task a at the root's
// generation, whose task holds the root's pull request #42 on the issue's branch. The first step
// deletes the former owner's rows and carries the present owner's plan, and #42 stays the work of
// task a. The control: the former owner's task is z, which the owner's plan leaves out, so the first
// step keeps the former owner's plan for its work. The fault it catches is a first step that
// neither passes over nor keeps such a plan: its rows stay, and the carry of the owner's plan fails,
// since the generation holds a plan already.
func TestAFirstStepPassesOverAnEarlierOwnersPlanWhoseWorkItsOwnPlanKeeps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, former string
		version      int
	}{
		{name: "a task id the owner's plan keeps", former: "a", version: 1},
		{name: "control: a task id the owner's plan leaves out", former: "z", version: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			const present, former = "LEGION-209", "LEGION-210"
			recordedAt(t, pool, present, root.Tree)
			givenAs(t, pool, engine, root.Key, present, 0, 1, "a")
			givenAs(t, pool, engine, root.Key, former, root.Generation, 2, tc.former)
			if got := pullRequestsOf(t, pool, root.Key)[42].Task; got != tc.former {
				t.Fatalf("before the first step #42 is the work of task %q, want the former owner's task %q: the case's own premise", got, tc.former)
			}

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.planFirstStep(ctx, tx, root)
			})

			now := planStandingOf(t, pool, engine, root.Key, root.Generation)
			if now.plan == nil || now.plan.Version.Source != record.PlanSourceOwner || now.plan.Version.Version != tc.version || len(now.versions) != 1 {
				t.Fatalf("generation %d holds %+v (versions %v), want version %d of an owner's plan alone", root.Generation, now.plan, now.versions, tc.version)
			}
			if got := pullRequestsOf(t, pool, root.Key)[42].Task; got != tc.former {
				t.Errorf("after the first step #42 is the work of task %q, want task %q: the work stays with its task id", got, tc.former)
			}
		})
	}
}

// A first step that keeps an earlier plan for its work (record.KeepFirstPlan) passes over no other
// earlier plan whose tasks hold work, even work its owner's plan would keep, since the plan it walks
// is the kept one. The root stands at generation 3. A former owner, no architect of the tree now,
// gave a plan of task b at generation 1 and one of task a at generation 2, each with a run of step 1
// that did not merge; the present owner gave a plan of task b at generation 0. The first step keeps
// generation 2's plan, since the owner's plan leaves out a's work, and carries it, and generation 1's
// rows stay, so b's work stays an earlier task's (record.IssueWork.Earlier). The control: with no run
// of b, generation 1's plan holds no work and is passed over. The fault it catches is a first step
// that passes over each plan whose work its owner's plan keeps, also where it walks another plan:
// generation 1's rows go, and b's work leaves the record of earlier tasks.
func TestAFirstStepThatKeepsAnEarlierPlanPassesOverNoOtherWithWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ran  bool
	}{
		{name: "an earlier plan with work the owner's plan keeps", ran: true},
		{name: "control: an earlier plan with no work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 3)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			const present, former = "LEGION-209", "LEGION-210"
			recordedAt(t, pool, present, root.Tree)
			givenAs(t, pool, engine, root.Key, present, 0, 1, "b")
			givenAs(t, pool, engine, root.Key, former, 1, 2, "b")
			givenAs(t, pool, engine, root.Key, former, 2, 3, "a")
			implementer := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
			if tc.ran {
				seedRun(t, pool, root.Key, 1, "b", 1, implementer, false)
			}
			seedRun(t, pool, root.Key, 2, "a", 1, implementer, false)

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.planFirstStep(ctx, tx, root)
			})

			if walked := planStandingOf(t, pool, engine, root.Key, root.Generation).plan; walked == nil || walked.Version.Version != 3 {
				t.Fatalf("generation %d holds %+v, want the former owner's version 3, kept for a's work: the case's own premise", root.Generation, walked)
			}
			if stands := planStandingOf(t, pool, engine, root.Key, 1).plan != nil; stands != tc.ran {
				t.Errorf("generation 1's plan stands: %t, want it to stand exactly where its task b holds work", stands)
			}
		})
	}
}

// An issue admitted in this release that its owner gave no plan holds the rows of the task
// default from its first step, so a plan its owner gives later is judged as a later version over
// them, never with the text of an issue that started its work before Legion took plans: a version
// that replaces default is refused while default runs, and still once the owner stopped it, since
// default holds implementation work (its branch, the issue's pull request and the run of its step
// 1) whose removal needs a recorded disposition; a version that keeps default and gives it new
// steps is taken once it is stopped, and default starts again at its first step. The twin: an issue
// that started its work before the release, with no plan rows, is refused with that earlier
// release's text.
func TestAnIssueOfThisReleaseJudgesALaterPlanAsALaterVersion(t *testing.T) {
	t.Parallel()
	t.Run("the default task's work refuses its removal, running or stopped, and the stopped default takes new steps", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		firstStep(t, pool, engine, key)
		id, version1 := planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		refused := intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved(plan.DefaultTask,
			[]string{"the branch " + claim.IssueBranch(key), "pull request #42", "a run of step 1"})})

		before := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, before)

		if result := apply("stop", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
			t.Fatalf("the owner's stop of default was refused: %+v", result.Refusal)
		}
		stopped := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, stopped)

		kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
		kept.ID = plan.DefaultTask
		mustTake(t, "version 2, which keeps default with new steps", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, kept)))

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default", "2 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, key, gen); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after version 2 stands at %+v, want %+v", key, got, want)
		}
	})

	t.Run("the twin: an issue recorded past admitted with no plan rows is refused with StartedBeforePlans", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		// An issue that left the workflow before Legion took plans stands at done (OwnState
		// IssueDone) with no plan rows; its generation is still refused StartedBeforePlans.
		root := stepRoot(t, pool, phase.Done)
		seedAt(t, pool, root, phase.Done)
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)
		id := planID(root.Key, root.Generation, 1)
		assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id,
			applyFacts(t, pool, engine)(id, ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))),
			intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(root.Key)}), before)
	})
}
