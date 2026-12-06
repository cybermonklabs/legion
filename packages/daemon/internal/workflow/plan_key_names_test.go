package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A name a key held is that key's alone: in a later version where a step with no key, or another
// key, would take it, the key keeps its name and the other agent gets a name of its own, the role
// with the first free number from 2 (record.NameAgents). The version is taken.
// Control: ignore held names in NameAgents' name allocation; a later step takes the key's name.
func TestALaterVersionThatWouldTakeAKeysNameNumbersTheOtherAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		first     []string
		firstWant []claim.Agent
		later     []string
		laterWant []claim.Agent
	}{
		{name: "a step with no key", first: []string{"implementer:a", "tester:a", "reviewer"}, firstWant: []claim.Agent{"implementer", "implementer", "reviewer"},
			later: []string{"implementer", "tester:a", "reviewer"}, laterWant: []claim.Agent{"implementer-2", "implementer", "reviewer"}},
		{name: "the key dropped and its step given to no key", first: []string{"implementer", "tester:k", "reviewer:k"}, firstWant: []claim.Agent{"implementer", "tester", "tester"},
			later: []string{"implementer", "tester", "reviewer"}, laterWant: []claim.Agent{"implementer", "tester-2", "reviewer"}},
		{name: "the key dropped and its step given to another key", first: []string{"implementer", "tester:k", "reviewer:k"}, firstWant: []claim.Agent{"implementer", "tester", "tester"},
			later: []string{"implementer", "tester:m", "reviewer"}, laterWant: []claim.Agent{"implementer", "tester-2", "reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", tc.first...))))
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, tc.firstWant) {
				t.Fatalf("the agents of version 1 = %q, want %q", got, tc.firstWant)
			}
			mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", tc.later...))))
			if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, tc.laterWant) {
				t.Fatalf("the agents of version 2 = %q, want %q: the fresh step takes a numbered name and the key keeps its own", got, tc.laterWant)
			}
		})
	}
}

// A key that a later version gives the role of a key it dropped takes that role's first free
// numbered name, since the dropped key's name is that key's alone: version 1 names key k tester,
// and version 2, whose tester step has key m in k's place, is taken with m named tester-2, so m's
// agent never runs in k's claim. Control: ignore the lasting held names in record.NameAgents;
// version 2 names m tester instead of tester-2.
func TestANewKeyAtADroppedKeysRoleTakesANumberedName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester:k", "reviewer:k"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "tester:m", "reviewer"))))
	if got, want := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"), []claim.Agent{"implementer", "tester-2", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the agents of version 2 = %q, want %q: key m takes tester-2, since key k holds tester", got, want)
	}
}

// A version that gives a task again names its keys from the rows read before it replaces the
// task's steps, so a key keeps the name it had, even where its first step is now of another role.
func TestARegivenTaskKeepsTheNamesOfItsKeys(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester:a", "reviewer"))))
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "tester", "reviewer"}) {
		t.Fatalf("the agents of version 1 = %q, want implementer, key a named tester, and reviewer", got)
	}
	mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget, and its manual.", "implementer:a", "tester:a", "reviewer"))))
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"tester", "tester", "reviewer"}) {
		t.Fatalf("the agents of version 2 = %q, want key a still named tester at steps 1 and 2, and reviewer", got)
	}
}

// A name a key held stays that key's after a later version drops the key: version 1 names key k
// tester, version 2 drops k and its step, which writes over the rows that showed k's name, and
// version 3's tester step has no key. Version 3 is taken with that tester named tester-2: the
// name is read from the lasting record of the names keys held (record.KeyNames, plan_key_names),
// since no plan_steps row shows it any more. Control: omit that record from NameAgents, so
// version 3's tester takes the name tester.
func TestANameAKeyHeldStaysItsAfterAVersionDropsTheKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester:k", "reviewer:k"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "tester", "tester"}) {
		t.Fatalf("the agents of version 1 = %q, want key k named tester", got)
	}
	if result := apply("stop-1", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's first stop was refused: %+v", result.Refusal)
	}
	mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	if result := apply("stop-2", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's second stop was refused: %+v", result.Refusal)
	}
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "reviewer"}) {
		t.Fatalf("the agents of version 2 = %q, want implementer and reviewer, and no row showing key k's name", got)
	}
	mustTake(t, "version 3", apply(planID(key, gen, 3), ownersPlan(t, key, gen, 3, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))))
	if got, want := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"), []claim.Agent{"implementer", "tester-2", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("the agents of version 3 = %q, want %q: its tester takes no name key k held", got, want)
	}
}

// The project's default steps are named from the earlier rows and the lasting record of the names
// keys held, as an owner's version is: a default step whose agent would take a name a key held
// takes its role's first free numbered name, and the other steps are named for their roles. Here
// key k held tester at generation 2, a record no row shows any more, so generation 3's default
// tester is tester-2. The control: with no record, the tester is named tester; and the steps of a
// key in the default steps share one name.
func TestTheDefaultStepsGiveNoAgentANameAKeyHeld(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	engine.cfg.DefaultSteps = []plan.Step{{Role: "tester"}, {Role: "reviewer"}}
	issue := record.Issue{Key: "LEGION-208", Generation: 3}
	held := []record.KeyName{{Name: "tester", AgentKey: "k", Generation: 2}}
	for _, tc := range []struct {
		name string
		held []record.KeyName
		want []claim.Agent
	}{
		{"the record holds tester for key k", held, []claim.Agent{"tester-2", "reviewer"}},
		{"the control: no record", nil, []claim.Agent{"tester", "reviewer"}},
	} {
		_, _, steps := engine.defaultRows(issue, nil, tc.held, nil)
		var names []claim.Agent
		for _, step := range steps {
			names = append(names, step.Agent)
		}
		if !slices.Equal(names, tc.want) {
			t.Fatalf("%s: the default steps are named %q, want %q", tc.name, names, tc.want)
		}
	}
	engine.cfg.DefaultSteps = []plan.Step{{Role: "implementer"}, {Role: "tester", Key: "r"}, {Role: "reviewer", Key: "r"}}
	_, _, steps := engine.defaultRows(issue, nil, nil, nil)
	var names []claim.Agent
	for _, step := range steps {
		names = append(names, step.Agent)
	}
	if want := []claim.Agent{"implementer", "tester", "tester"}; !slices.Equal(names, want) {
		t.Fatalf("the keyed default steps are named %q, want %q", names, want)
	}
}

// A task a version keeps keeps its stored steps with their names, including a numbered default
// step and a legacy row with no name. Only a task the version writes anew is named. The owner
// first reserves implementer for key a, then joins a group whose default implementer gets
// implementer-2. A version changing only default's text keeps that name, or the legacy empty name,
// and is taken again as the version in force. Control: name kept steps again in planGiven.
func TestAVersionThatKeepsATaskIsNotRefusedForANameItsStoredStepsLack(t *testing.T) {
	t.Parallel()
	for _, unnamed := range []bool{false, true} {
		name := "a numbered default step"
		if unnamed {
			name = "a legacy default step with no name"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			mustTake(t, "the owner's plan at generation 0", apply(planID(key, 0, 1), ownersPlan(t, key, 0, 1, givenTask(t, "Build the widget.", "implementer:a", "tester", "reviewer"))))
			drawnInto(t, pool, key, "planning", "b", "default")
			firstStep(t, pool, engine, key)
			want := []claim.Agent{"planner", "implementer-2", "tester", "reviewer", ""}
			if unnamed {
				unnameDefaultImplementer(t, pool, engine, key, gen)
				want = []claim.Agent{"planner", "", "tester", "reviewer", ""}
			} else if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, want) {
				t.Fatalf("the default steps after the first step are named %q, want %q, since key a holds implementer", got, want)
			}

			const now = "Start with the changelog entry."
			mustTake(t, "version 1, which changes only the text of default", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
			after := planStandingOf(t, pool, engine, key, gen)
			if text := after.task(t).BlockText; text != now {
				t.Fatalf("the text of default after version 1 = %q, want %q", text, now)
			}
			if got := storedAgentNames(t, after.plan, plan.DefaultTask); !slices.Equal(got, want) {
				t.Fatalf("the default steps after version 1 are named %q, want the names they held, %q", got, want)
			}
			mustTake(t, "version 1 given again", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
		})
	}
}

// A default step stored with no name, as a row the release before wrote holds none, runs on its
// role's own claim all the same, and its entry keeps its worker's design news on the record of
// that claim's name. The owner gives `implementer:a tester reviewer` at generation 0, which records
// key a's name implementer; the issue is drawn into a group that runs the project's default steps,
// so its first step passes that plan over, and the test leaves the default implementer with no name
// (unnameDefaultImplementer). The tree's gate stands approved at version 3. The planner's
// completion moves the issue into implementing, whose running step names the implementer's claim,
// and whose entry writes the record implementer for the session of the implementer's claim, from
// the planner's before it, and writes nothing on the issue's own record (agent ""), the key owner's.
// The fault: the step and its entry name the stored name, none, so the entry writes the issue's own
// record, and the implementer has none.
func TestADefaultStepStoredWithNoNameKeepsItsWorkersNewsOnTheRecordOfItsRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
	seedClaimSession(t, pool, seedPhaseWorker(t, pool, key, claim.RoleImplementer, ""), "ses-implementer")
	mustTake(t, "the owner's plan at generation 0", apply(planID(key, 0, 1), ownersPlan(t, key, 0, 1, givenTask(t, "Build the widget.", "implementer:a", "tester", "reviewer"))))
	drawnInto(t, pool, key, "planning", "b", "default")
	firstStep(t, pool, engine, key)
	unnameDefaultImplementer(t, pool, engine, key, gen)
	if own, held := holderRecords(t, pool, key, key)[""]; held {
		t.Fatalf("premise: the issue's own record before the implementer's entry is %+v, want none", own)
	}

	move(t, pool, engine, key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	issue := issueOf(t, pool, engine, key)
	if issue.Phase != phase.Implementing {
		t.Fatalf("premise: %s after the planner's completion stands in %s, want implementing", key, issue.Phase)
	}
	records := holderRecords(t, pool, key, key)
	if own, held := records[""]; held {
		t.Fatalf("the implementer's entry wrote the issue's own record %+v, the key owner's, want none", own)
	}
	implementer := claim.Agent(claim.RoleImplementer)
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	if got, held := records[implementer]; !held || got.Session != "ses-implementer" || !reflect.DeepEqual(got.Versions, took3) {
		t.Fatalf("the record %s after its entry = %+v (held %t), want its own for the session ses-implementer at %v; the holder records are %+v",
			implementer, got, held, took3, records)
	}
	if len(issue.Running) != 1 || issue.Running[0].RunsAsAgent != implementer {
		t.Fatalf("%s's running steps in implementing are %+v, want one, its agent %s, the name of the claim it runs on", key, issue.Running, implementer)
	}
}

// unnameDefaultImplementer holds that key's issue's first step stored the default implementer as
// implementer-2, since key a holds implementer, and then leaves that row with no name, as a row the
// release before wrote holds none, and holds that the default steps are then named planner, none,
// tester, reviewer and none (the owner's acceptance).
func unnameDefaultImplementer(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, gen uint64) {
	t.Helper()
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "implementer-2", "tester", "reviewer", ""}) {
		t.Fatalf("premise: the default steps after the first step are named %q, want the implementer implementer-2, since key a holds implementer", got)
	}
	if _, err := pool.Exec(t.Context(), `update plan_steps set agent = '' where issue = $1 and generation = $2 and task = $3 and role = 'implementer'`,
		key, int64(gen), plan.DefaultTask); err != nil {
		t.Fatalf("leave the default implementer with no name: %v", err)
	}
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "", "tester", "reviewer", ""}) {
		t.Fatalf("premise: the default steps are named %q, want the implementer with no name", got)
	}
}

// The version in force given again is taken and names nothing, whatever names its rows hold: its
// give writes nothing but its giver. Version 1's tester row here holds no name and key k holds the
// name tester, as rows a version kept over default steps that left an agent with no name do (the
// test above). The fault: the given version's steps named again, and the give refused.
func TestTheVersionInForceGivenAgainIsTakenWhateverNamesItsRowsHold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	version1 := ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))
	mustTake(t, "version 1", apply(planID(key, gen, 1), version1))
	if _, err := pool.Exec(t.Context(), `update plan_steps set agent = '' where issue = $1 and role = 'tester'`, key); err != nil {
		t.Fatalf("leave the tester with no name: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `insert into plan_key_names (issue, name, agent_key, generation) values ($1, 'tester', 'k', $2)`, key, int64(gen)); err != nil {
		t.Fatalf("record key k's name tester: %v", err)
	}
	before := planStandingOf(t, pool, engine, key, gen)
	mustTake(t, "version 1 given again", apply(planID(key, gen, 1), version1))
	if after := planStandingOf(t, pool, engine, key, gen); !slices.Equal(storedAgentNames(t, after.plan, "a"), storedAgentNames(t, before.plan, "a")) {
		t.Fatalf("the agents after version 1 given again = %q, want %q as they stood", storedAgentNames(t, after.plan, "a"), storedAgentNames(t, before.plan, "a"))
	}
}
