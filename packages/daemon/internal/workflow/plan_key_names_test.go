package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A name a key held is that key's alone: a later version in which a step with no key would take it
// would run that agent in the name's claim and resume the key's session. Such a version is refused
// as a plan, 409 PLAN_REFUSED naming the key that holds the name, before anything is written; the
// fact stays unspent, and version 1's rows, with their names, stand. Another key at that role takes
// a numbered name instead (TestANewKeyAtADroppedKeysRoleTakesANumberedName).
func TestALaterVersionThatWouldGiveAKeysNameToAnotherAgentIsRefusedAsAPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		first     []string
		firstWant []claim.Agent
		later     []string
		place     int
		takes     string
		holder    string
	}{
		{name: "a step with no key", first: []string{"implementer:a", "tester:a", "reviewer"}, firstWant: []claim.Agent{"implementer", "implementer", "reviewer"},
			later: []string{"implementer", "tester:a", "reviewer"}, place: 1, takes: "implementer", holder: "a"},
		{name: "the key dropped and its step given to no key", first: []string{"implementer", "tester:k", "reviewer:k"}, firstWant: []claim.Agent{"implementer", "tester", "tester"},
			later: []string{"implementer", "tester", "reviewer"}, place: 2, takes: "tester", holder: "k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", tc.first...))))
			move(t, pool, engine, key, TriggerGateOpened, "", record.PhaseRow{})
			if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			before := planStandingOf(t, pool, engine, key, gen)
			if got := storedAgentNames(t, before.plan, "a"); !slices.Equal(got, tc.firstWant) {
				t.Fatalf("the agents of version 1 = %q, want %q", got, tc.firstWant)
			}

			id := planID(key, gen, 2)
			reason := intake.AgentUnnamed("a", tc.place, tc.takes, tc.holder)
			if !strings.Contains(reason.Reason, "key "+tc.holder) || !strings.Contains(reason.Reason, " "+tc.takes+",") {
				t.Fatalf("the refusal's reason %q names neither key %s nor the name %s", reason.Reason, tc.holder, tc.takes)
			}
			want := &intake.Refusal{Status: 409, Code: "PLAN_REFUSED", Message: "Legion refused this plan and recorded nothing: " + reason.Reason,
				Reasons: []plan.Refusal{reason}}
			assertPlanRefusal(t, pool, engine, key, gen, id,
				apply(id, ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", tc.later...))), want, before)
		})
	}
}

// A key that a later version gives the role of a key it dropped takes that role's first free
// numbered name, since the dropped key's name is that key's alone: version 1 names key k tester,
// and version 2, whose tester step has key m in k's place, is taken with m named tester-2, so m's
// agent never runs in k's claim. The control: pass 4 of record.NameAgents giving an agent of a key
// no numbered name (its case read as `case agent.Key == "" && noKey[name]:`), under which version
// 2 is refused AGENT_UNNAMED, naming key k and the name tester.
func TestANewKeyAtADroppedKeysRoleTakesANumberedName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester:k", "reviewer:k"))))
	move(t, pool, engine, key, TriggerGateOpened, "", record.PhaseRow{})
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
// version 3, whose tester step has no key, would take the name tester and so run in k's claim.
// Version 3 is refused as a plan, 409 PLAN_REFUSED naming key k, before anything is written: the
// name is read from the lasting record of the names keys held (record.KeyNames, plan_key_names),
// since no plan_steps row shows it any more. The fault: the record read nowhere, so version 3's
// tester takes the name tester.
func TestANameAKeyHeldStaysItsAfterAVersionDropsTheKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester:k", "reviewer:k"))))
	move(t, pool, engine, key, TriggerGateOpened, "", record.PhaseRow{})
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
	before := planStandingOf(t, pool, engine, key, gen)
	if got := storedAgentNames(t, before.plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "reviewer"}) {
		t.Fatalf("the agents of version 2 = %q, want implementer and reviewer, and no row showing key k's name", got)
	}

	id := planID(key, gen, 3)
	reason := intake.AgentUnnamed("a", 2, "tester", "k")
	want := &intake.Refusal{Status: 409, Code: "PLAN_REFUSED", Message: "Legion refused this plan and recorded nothing: " + reason.Reason,
		Reasons: []plan.Refusal{reason}}
	assertPlanRefusal(t, pool, engine, key, gen, id,
		apply(id, ownersPlan(t, key, gen, 3, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))), want, before)
}

// The project's default steps are named from the earlier rows and the lasting record of the names
// keys held, but they cannot be refused as an owner's version is: a default step whose agent would
// take a name a key held is stored with no name, and the other steps are named for their roles.
// Here key k held tester at generation 2, a record no row shows any more, so generation 3's default
// tester gets none. The control: with no record, the tester is named tester; and the steps of a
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
		{"the record holds tester for key k", held, []claim.Agent{"", "reviewer"}},
		{"the control: no record", nil, []claim.Agent{"tester", "reviewer"}},
	} {
		_, _, steps := engine.defaultRows(issue, nil, tc.held)
		var names []claim.Agent
		for _, step := range steps {
			names = append(names, step.Agent)
		}
		if !slices.Equal(names, tc.want) {
			t.Fatalf("%s: the default steps are named %q, want %q", tc.name, names, tc.want)
		}
	}
	engine.cfg.DefaultSteps = []plan.Step{{Role: "implementer"}, {Role: "tester", Key: "r"}, {Role: "reviewer", Key: "r"}}
	_, _, steps := engine.defaultRows(issue, nil, nil)
	var names []claim.Agent
	for _, step := range steps {
		names = append(names, step.Agent)
	}
	if want := []claim.Agent{"implementer", "tester", "tester"}; !slices.Equal(names, want) {
		t.Fatalf("the keyed default steps are named %q, want %q", names, want)
	}
}

// A task a version keeps keeps its stored steps with the names they hold, one stored with no name
// among them, so only a task the version writes anew can be refused for a name. The owner gives
// `implementer:a tester reviewer` at generation 0, which records key a's name implementer; the
// issue is drawn into a group that runs the project's default steps, so its first step passes that
// plan over and stores the default implementer with no name, since key a holds implementer. The
// one version that group takes, a new text for its running task default, is taken all the same,
// and so is that version given again, as the version in force. The fault: the stored steps named
// again, and the version refused for the default implementer it does not change.
func TestAVersionThatKeepsATaskIsNotRefusedForANameItsStoredStepsLack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "the owner's plan at generation 0", apply(planID(key, 0, 1), ownersPlan(t, key, 0, 1, givenTask(t, "Build the widget.", "implementer:a", "tester", "reviewer"))))
	drawnInto(t, pool, key, "planning", "b", "default")
	firstStep(t, pool, engine, key)
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "", "tester", "reviewer", ""}) {
		t.Fatalf("the default steps after the first step are named %q, want the implementer with no name, since key a holds implementer", got)
	}

	const now = "Start with the changelog entry."
	mustTake(t, "version 1, which changes only the text of default", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
	after := planStandingOf(t, pool, engine, key, gen)
	if text := after.task(t).BlockText; text != now {
		t.Fatalf("the text of default after version 1 = %q, want %q", text, now)
	}
	if got := storedAgentNames(t, after.plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "", "tester", "reviewer", ""}) {
		t.Fatalf("the default steps after version 1 are named %q, want the names they held", got)
	}
	mustTake(t, "version 1 given again", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
}

// A default step stored with no name, since a key holds its role's name, runs on its role's own
// claim all the same, and its entry keeps its worker's design news on the record of that claim's
// name. The owner gives `implementer:a tester reviewer` at generation 0, which records key a's name
// implementer; the issue is drawn into a group that runs the project's default steps, so its first
// step passes that plan over and stores the default implementer with no name. The tree's gate
// stands approved at version 3. The planner's completion moves the issue into implementing, whose
// running step names the implementer's claim, and whose entry writes the record implementer for
// the session of the implementer's claim, from the planner's before it, and writes nothing on the
// issue's own record (agent ""), the key owner's. The fault: the step and its entry name the
// stored name, none, so the entry writes the issue's own record, and the implementer has none.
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
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "", "tester", "reviewer", ""}) {
		t.Fatalf("premise: the default steps after the first step are named %q, want the implementer with no name, since key a holds implementer", got)
	}
	if own, held := holderRecords(t, pool, key, key)[""]; held {
		t.Fatalf("premise: the issue's own record before the implementer's entry is %+v, want none", own)
	}

	move(t, pool, engine, key, TriggerPlannerCompleted, "", record.PhaseRow{})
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
	if len(issue.Running) != 1 || issue.Running[0].Agent != implementer {
		t.Fatalf("%s's running steps in implementing are %+v, want one, its agent %s, the name of the claim it runs on", key, issue.Running, implementer)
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
