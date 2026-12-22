package workflow

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unattestedReason is the reason the workflow gives for task, whose one step is the implementer and
// whose work no step attests.
func unattestedReason(task string) plan.Refusal {
	return plan.Refusal{Task: task, Reason: "task " + task + " has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, " +
		"implementer at step 1, or a task that needs " + task + " with a tester or reviewer step and no step of the type implementation."}
}

// seedInForce writes version 1 of planDocument as LEGION-208's plan in force at generation 1, as a
// release before the check of attestation took it from the architect of LEGION-208: one task a
// whose steps are words, each `role` or `role:key`, with the type plan.BuiltinRoles gives its role,
// waiting at no act.
func seedInForce(t *testing.T, pool *pgxpool.Pool, words ...string) {
	t.Helper()
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: "a", Position: i + 1, Role: role, AgentKey: key, Type: roles[role].Type})
	}
	v := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
		GivenBy: architectOf(t), GivenAt: stepClock}
	task := record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	})
}

// The workflow holds each version of an owner's plan to R24, each implementation task with a step
// that attests its work, in the three cases compareVersion sorts a give into. New input is refused,
// unspent, writing nothing, with one Info line, event plan_refused_unattested, naming the version,
// each refused task and its reason: a first plan with such a task, and a later version that adds
// one, changes one (its steps, only its text or only its needs), or takes off the step that
// attested it. Stored input is taken with one Warn line, event plan_would_refuse, naming each such
// task and its reason: the version in force given again, and a later version that leaves such a
// task as the plan in force held it (plan.CompareTasks does not list it as changed). The controls are a later
// version that attests the task, and a first plan that attests it, each taken with no line of
// either. LEGION-208 stands admitted, before its work, and the plan in force, where a row has one,
// is version 1, which the architect of LEGION-208 gave before this check.
func TestTheWorkflowRefusesNewInputNoStepAttestsAndWarnsOfAStoredTask(t *testing.T) {
	t.Parallel()
	task := func(t *testing.T, id string, words ...string) plan.Task {
		given := givenTask(t, "Build the widget.", words...)
		given.ID = id
		return given
	}
	for _, tc := range []struct {
		name    string
		inForce []string // the steps of task a in version 1, none for no plan in force
		version int
		tasks   func(t *testing.T) []plan.Task
		refused []plan.Refusal
		warned  []plan.Refusal
		rows    [3]int // issue_plans, plan_tasks and plan_steps after the give: one task row of each id, one step row of each place
	}{
		{name: "a first plan with a task no step attests", version: 1,
			tasks:   func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer")} },
			refused: []plan.Refusal{unattestedReason("a")}},
		{name: "a first plan that attests the task", version: 1,
			tasks: func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer", "reviewer")} },
			rows:  [3]int{1, 1, 2}},
		{name: "a give again of the version in force", inForce: []string{"implementer"}, version: 1,
			tasks:  func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer")} },
			warned: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 1, 1}},
		{name: "a later version that leaves the task as it was", inForce: []string{"implementer"}, version: 2,
			tasks:  func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer")} },
			warned: []plan.Refusal{unattestedReason("a")}, rows: [3]int{2, 1, 1}},
		{name: "a later version that adds a task no step attests", inForce: []string{"implementer", "reviewer"}, version: 2,
			tasks: func(t *testing.T) []plan.Task {
				a, b := task(t, "a", "implementer", "reviewer"), task(t, "b", "implementer")
				a.Needs = []string{"b"}
				return []plan.Task{a, b}
			},
			refused: []plan.Refusal{unattestedReason("b")}, rows: [3]int{1, 1, 2}},
		// a is left as it was, and would be warned of; b is new, so the give is refused for b
		// alone, and nothing is logged as warned, since nothing is taken.
		{name: "a later version that leaves one such task as it was and adds another", inForce: []string{"implementer"}, version: 2,
			tasks: func(t *testing.T) []plan.Task {
				a, b := task(t, "a", "implementer"), task(t, "b", "implementer")
				b.Needs = []string{"a"}
				return []plan.Task{a, b}
			},
			refused: []plan.Refusal{unattestedReason("b")}, rows: [3]int{1, 1, 1}},
		{name: "a later version that changes the steps of the task", inForce: []string{"implementer"}, version: 2,
			tasks:   func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer", "planner")} },
			refused: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 1, 1}},
		{name: "a later version that changes only the needs of the task", inForce: []string{"implementer"}, version: 2,
			tasks: func(t *testing.T) []plan.Task {
				a, b := task(t, "a", "implementer"), task(t, "b", "implementer", "reviewer")
				a.Needs = []string{"b"}
				return []plan.Task{a, b}
			},
			refused: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 1, 1}},
		{name: "a later version that changes only the text of the task", inForce: []string{"implementer"}, version: 2,
			tasks: func(t *testing.T) []plan.Task {
				a := task(t, "a", "implementer")
				a.Text = "Build the widget again."
				return []plan.Task{a}
			},
			refused: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 1, 1}},
		{name: "a later version that takes off the task's tester", inForce: []string{"implementer", "tester"}, version: 2,
			tasks:   func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer")} },
			refused: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 1, 2}},
		{name: "a later version that attests the task", inForce: []string{"implementer"}, version: 2,
			tasks: func(t *testing.T) []plan.Task { return []plan.Task{task(t, "a", "implementer", "reviewer")} },
			rows:  [3]int{2, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, logged := loggedEngine()
			recordedAt(t, pool, "LEGION-208", "LEGION-208")
			if tc.inForce != nil {
				seedInForce(t, pool, tc.inForce...)
			}
			result := applyFacts(t, pool, engine)(planID("LEGION-208", 1, tc.version), ownersPlan(t, "LEGION-208", 1, tc.version, tc.tasks(t)...))
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			refusedLines := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, "event="+unattestedRefusedEvent) })
			warnedLines := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, "event="+unattestedEvent) })
			if tc.refused != nil {
				if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !reflect.DeepEqual(result.Refusal.Reasons, tc.refused) || !result.Unspent {
					t.Fatalf("version %d = %+v (refusal %+v), want the unspent PLAN_REFUSED %+v", tc.version, result, result.Refusal, tc.refused)
				}
				if len(refusedLines) != 1 || !strings.Contains(refusedLines[0], "level=INFO") || !strings.Contains(refusedLines[0], fmt.Sprintf("version=%d", tc.version)) ||
					slices.ContainsFunc(tc.refused, func(r plan.Refusal) bool { return !strings.Contains(refusedLines[0], r.Reason) }) || len(warnedLines) != 0 {
					t.Fatalf("the engine logged %q, want one Info %s line for version %d with the reasons %+v, and no %s line", lines, unattestedRefusedEvent, tc.version, tc.refused, unattestedEvent)
				}
			} else {
				mustTake(t, fmt.Sprintf("version %d", tc.version), result)
				if len(refusedLines) != 0 {
					t.Fatalf("the engine logged %q, want no %s line", refusedLines, unattestedRefusedEvent)
				}
				switch {
				case tc.warned != nil && (len(warnedLines) != 1 || !strings.Contains(warnedLines[0], "level=WARN") ||
					!strings.Contains(warnedLines[0], fmt.Sprintf("version=%d", tc.version)) || !strings.Contains(warnedLines[0], tc.warned[0].Reason)):
					t.Fatalf("the engine logged %q, want one Warn %s line for version %d with the reason %q", lines, unattestedEvent, tc.version, tc.warned[0].Reason)
				case tc.warned == nil && len(warnedLines) != 0:
					t.Fatalf("the engine logged %q, want no %s line", warnedLines, unattestedEvent)
				}
			}
			if got := planRowsOf(t, pool, "LEGION-208"); got != tc.rows {
				t.Fatalf("the plan rows of LEGION-208 after version %d = %v, want %v: versions, tasks and steps", tc.version, got, tc.rows)
			}
		})
	}
}

// The workflow judges a version's attestation at the steps it will run (compareVersion): a step the
// version keeps keeps the type stored with it, the type the engine judges it at
// (record.AttestingStep), and only a step the version writes takes the type its role has now.
// Version 1 of LEGION-208's plan was stored before the deployment changed the type of the role
// checker: task a, and task b, `checker`, needing a, b's step stored at the type planning. The
// engine's deployment now gives checker the type review. A later version that takes a's reviewer
// off and leaves b as it was is refused naming a, since b's stored planning step attests nothing,
// and stores nothing; a give again of version 1, a with the one step implementer, is taken with one
// warning naming a. The controls are the same gives over a version 1 whose b was stored at the type
// review, where b attests a: the later version and the give again are each taken with no line.
func TestTheWorkflowJudgesTheStepsAVersionKeepsAtTheirStoredTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		aSteps  []string  // the steps of task a in version 1
		bType   plan.Type // the type b's step checker is stored at in version 1
		version int
		refused []plan.Refusal
		warned  bool
		rows    [3]int // issue_plans, plan_tasks and plan_steps after the give
	}{
		{name: "a later version that takes a's reviewer off, b stored at planning", aSteps: []string{"implementer", "reviewer"}, bType: plan.TypePlanning, version: 2,
			refused: []plan.Refusal{unattestedReason("a")}, rows: [3]int{1, 2, 3}},
		{name: "control: the later version, b stored at review", aSteps: []string{"implementer", "reviewer"}, bType: plan.TypeReview, version: 2,
			rows: [3]int{2, 2, 2}},
		{name: "a give again of version 1, b stored at planning", aSteps: []string{"implementer"}, bType: plan.TypePlanning, version: 1,
			warned: true, rows: [3]int{1, 2, 2}},
		{name: "control: the give again, b stored at review", aSteps: []string{"implementer"}, bType: plan.TypeReview, version: 1,
			rows: [3]int{1, 2, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, logged := loggedEngine()
			roles := plan.BuiltinRoles()
			roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeReview}
			engine.cfg.Deployment = plan.Deployment{Roles: roles}
			recordedAt(t, pool, "LEGION-208", "LEGION-208")
			var steps []record.PlanStep
			for i, role := range tc.aSteps {
				steps = append(steps, record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: "a", Position: i + 1, Role: role, Type: roles[role].Type})
			}
			steps = append(steps, record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: "b", Position: 1, Role: "checker", Type: tc.bType})
			v := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
				GivenBy: architectOf(t), GivenAt: stepClock}
			tasks := []record.PlanTask{
				{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
				{Issue: "LEGION-208", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Check the widget.", Needs: []string{"a"}, State: record.TaskWaiting},
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutPlan(t.Context(), tx, v, tasks, record.NameAgents(nil, nil, nil, steps))
			})
			a := givenTask(t, "Build the widget.", tc.aSteps...)
			if tc.version == 2 {
				a = givenTask(t, "Build the widget.", "implementer")
			}
			a.ID = "a"
			b := givenTask(t, "Check the widget.", "checker")
			b.ID, b.Needs = "b", []string{"a"}
			result := applyFacts(t, pool, engine)(planID("LEGION-208", 1, tc.version), ownersPlan(t, "LEGION-208", 1, tc.version, a, b))
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			refusedLines := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, "event="+unattestedRefusedEvent) })
			warnedLines := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, "event="+unattestedEvent) })
			switch {
			case tc.refused != nil:
				if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !reflect.DeepEqual(result.Refusal.Reasons, tc.refused) || !result.Unspent {
					t.Fatalf("version %d = %+v (refusal %+v), want the unspent PLAN_REFUSED %+v", tc.version, result, result.Refusal, tc.refused)
				}
				if len(refusedLines) != 1 || len(warnedLines) != 0 {
					t.Fatalf("the engine logged %q, want one %s line and no %s line", lines, unattestedRefusedEvent, unattestedEvent)
				}
			default:
				mustTake(t, fmt.Sprintf("version %d", tc.version), result)
				if len(refusedLines) != 0 {
					t.Fatalf("the engine logged %q, want no %s line", refusedLines, unattestedRefusedEvent)
				}
				if want := unattestedReason("a").Reason; tc.warned && (len(warnedLines) != 1 || !strings.Contains(warnedLines[0], want)) {
					t.Fatalf("the engine logged %q, want one %s line with the reason %q", lines, unattestedEvent, want)
				}
				if !tc.warned && len(warnedLines) != 0 {
					t.Fatalf("the engine logged %q, want no %s line", warnedLines, unattestedEvent)
				}
			}
			if got := planRowsOf(t, pool, "LEGION-208"); got != tc.rows {
				t.Fatalf("the plan rows of LEGION-208 after version %d = %v, want %v: versions, tasks and steps", tc.version, got, tc.rows)
			}
		})
	}
}

// A give whose plan in force the issue's first step passes over, one only earlier owners gave, is
// judged as the run's first plan (compareVersion), whatever the route read before the fact: a task
// no step attests in it is refused with the reason of attestation, stores nothing and logs no
// warning. Version 2, given by the architect of the tree LEGION-209 stood in, holds the lone
// implementer, and LEGION-209 moves to a tree of its own before the fact. Its new architect gives
// a version that leaves the task as it was, read by the route as a version it compares with: read
// against version 2 itself, a later version or an older one; or read against version 1, an earlier
// version of the same architect, which version 2 followed between the route's read and the fact.
// The control is a later version given by the architect of the tree version 2 was given in, which
// compares it with version 2 and takes it with a warning.
func TestAGiveOverAPlanAnEarlierOwnerGaveIsJudgedAsAFirstPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		tree    string
		version int
		read    int // the version in force the route read before the fact, as intake.HeldPlan holds it
		refused bool
	}{
		{name: "the owner changed, a later version read against version 2", tree: "LEGION-209", version: 3, read: 2, refused: true},
		{name: "the owner changed, an older version read against version 2", tree: "LEGION-209", version: 1, read: 2, refused: true},
		{name: "the owner changed, a later version read against version 1, which version 2 followed before the fact", tree: "LEGION-209", version: 3, read: 1, refused: true},
		{name: "the owner stayed", tree: "LEGION-208", version: 3, read: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, logged := loggedEngine()
			recordedAt(t, pool, "LEGION-209", "LEGION-208")
			roles := plan.BuiltinRoles()
			v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 2, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
				GivenBy: architectOf(t), GivenAt: stepClock}
			task := record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
			step := record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: roles["implementer"].Type}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, []record.PlanStep{step}))
			})
			recordedAt(t, pool, "LEGION-209", tc.tree)
			given := ownersPlan(t, "LEGION-209", 1, tc.version, givenTask(t, "Build the widget.", "implementer"))
			given.GivenBy = claim.Token(treeRoleToken(t, tc.tree, claim.RoleArchitect))
			given.Held = intake.HeldPlan{ArtifactID: planArtifact, Version: tc.read}
			result := applyFacts(t, pool, engine)(planID("LEGION-209", 1, tc.version), given)
			if !tc.refused {
				mustTake(t, fmt.Sprintf("version %d by the architect of %s", tc.version, tc.tree), result)
				if !strings.Contains(logged.String(), "event="+unattestedEvent) {
					t.Fatalf("the engine logged %q, want a %s line", logged.String(), unattestedEvent)
				}
				return
			}
			if strings.Contains(logged.String(), "event="+unattestedEvent) || !strings.Contains(logged.String(), "event="+unattestedRefusedEvent) {
				t.Fatalf("the engine logged %q, want a %s line and no %s line", logged.String(), unattestedRefusedEvent, unattestedEvent)
			}
			want := []plan.Refusal{unattestedReason("a")}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !reflect.DeepEqual(result.Refusal.Reasons, want) || !result.Unspent {
				t.Fatalf("version %d = %+v (refusal %+v), want the unspent PLAN_REFUSED %+v", tc.version, result, result.Refusal, want)
			}
			if got := planRowsOf(t, pool, "LEGION-209"); got != [3]int{1, 1, 1} {
				t.Fatalf("the plan rows of LEGION-209 after the refused give = %v, want version 2 alone", got)
			}
		})
	}
}

// A line of either event names the tasks a version leaves unattested and their reasons, the first
// plan.MostReasons of them, and gives the reason that counts the rest as left_out, never as a
// task's reason (unattestedArgs). The plan is a chain of 25 tasks with the one step implementer,
// each needing the next.
func TestALineOfAnUnattestedPlanNamesTheFirstTasksAndGivesTheCountOfTheRestApart(t *testing.T) {
	t.Parallel()
	var chain plan.Plan
	for i := range 25 {
		task := plan.Task{ID: fmt.Sprintf("t%02d", i), Steps: []plan.Step{{Role: "implementer"}}}
		if i < 24 {
			task.Needs = []string{fmt.Sprintf("t%02d", i+1)}
		}
		chain.Tasks = append(chain.Tasks, task)
	}
	found := plan.Unattested(chain, plan.Deployment{Roles: plan.BuiltinRoles()})
	if len(found) != plan.MostReasons+1 {
		t.Fatalf("Unattested named %d, want %d and one count", len(found), plan.MostReasons)
	}
	var logged strings.Builder
	slog.New(slog.NewJSONHandler(&logged, nil)).Warn("the line", unattestedArgs(unattestedEvent, intake.PlanGiven{Issue: "LEGION-209", Generation: 1,
		Plan: plan.Plan{ArtifactID: planArtifact, Version: 2}}, found)...)
	var line struct {
		Tasks, Reasons []string
		LeftOut        string `json:"left_out"`
	}
	if err := json.Unmarshal([]byte(logged.String()), &line); err != nil {
		t.Fatalf("decode the line %q: %v", logged.String(), err)
	}
	if len(line.Tasks) != plan.MostReasons || len(line.Reasons) != plan.MostReasons || slices.Contains(line.Tasks, "") ||
		!strings.Contains(line.LeftOut, "leaves out 5 more") || slices.Contains(line.Reasons, line.LeftOut) {
		t.Fatalf("the line = %q, want %d tasks and reasons, none empty, and left_out counting the 5 more", logged.String(), plan.MostReasons)
	}
}
