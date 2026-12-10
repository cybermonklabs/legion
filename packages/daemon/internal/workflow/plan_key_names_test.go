package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A name a key held is that key's alone: in a later version where a step with no key, or another
// key, would take it, the key keeps its name and the other agent gets a name of its own, the role
// with the first free number from 2 (record.NameAgents). The version is taken, and version 1's
// rows, with their names, stand.
func TestALaterVersionThatWouldTakeAKeysNameNumbersTheOtherAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		first     []string
		firstWant []claim.Agent
		later     []string
		laterWant []claim.Agent
	}{
		{name: "a step with no key", first: []string{"implementer:a", "tester", "reviewer"}, firstWant: []claim.Agent{"implementer", "tester", "reviewer"},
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
				t.Fatalf("the agents of version 2 = %q, want %q", got, tc.laterWant)
			}
		})
	}
}

// A version that gives a task again names its keys from the rows read before it replaces the
// task's steps, so a key keeps the name it had, even where its first step is now of another role:
// key a, named tester at version 1, holds the implementer's step at version 2, and the tester of
// no key there takes a name of its own. No step that attests names the implementer's key a.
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
	mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget, and its manual.", "implementer:a", "tester", "reviewer"))))
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"tester", "tester-2", "reviewer"}) {
		t.Fatalf("the agents of version 2 = %q, want key a still named tester at step 1, the tester of no key tester-2, and reviewer", got)
	}
}

// A name a key held stays that key's after a later version drops the key: version 1 names key k
// tester, version 2 drops k and its step, which writes over the rows that showed k's name, and
// version 3's tester step has no key. Version 3 is taken, and its tester gets a name of its own,
// tester-2, read from the lasting record of the names keys held (record.KeyNames, plan_key_names),
// since no plan_steps row shows k's name any more: the name tester stays key k's.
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
	before := planStandingOf(t, pool, engine, key, gen)
	if got := storedAgentNames(t, before.plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "reviewer"}) {
		t.Fatalf("the agents of version 2 = %q, want implementer and reviewer, and no row showing key k's name", got)
	}

	mustTake(t, "version 3", apply(planID(key, gen, 3), ownersPlan(t, key, gen, 3, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))))
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "tester-2", "reviewer"}) {
		t.Fatalf("the agents of version 3 = %q, want implementer, tester-2, and reviewer (key k keeps tester)", got)
	}
}

// The project's default steps are named from the earlier rows and the lasting record of the names
// keys held, but they cannot be refused as an owner's version is: a default step whose agent would
// take a name a key held gets a name of its own instead, the role with the first free number from 2.
// Here key k held tester at generation 2, a record no row shows any more, so generation 3's default
// tester is named tester-2. The control: with no record, the tester is named tester; and the steps
// of a key in the default steps share one name.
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

// A task a version keeps keeps its stored steps with the names they hold, a default step named for
// its role with a free number among them, so only a task the version writes anew can be refused for
// a name. The owner gives `implementer:a tester reviewer` at generation 0, which records key a's
// name implementer; the issue is drawn into a group that runs the project's default steps, so its
// first step passes that plan over and stores the default implementer as implementer-2, since key a
// holds implementer. The one version that group takes, a new text for its running task default, is
// taken all the same, and so is that version given again, as the version in force.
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
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "implementer-2", "tester", "reviewer", ""}) {
		t.Fatalf("the default steps after the first step are named %q, want the implementer named implementer-2, since key a holds implementer", got)
	}

	const now = "Start with the changelog entry."
	mustTake(t, "version 1, which changes only the text of default", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
	after := planStandingOf(t, pool, engine, key, gen)
	if text := after.task(t).BlockText; text != now {
		t.Fatalf("the text of default after version 1 = %q, want %q", text, now)
	}
	if got := storedAgentNames(t, after.plan, plan.DefaultTask); !slices.Equal(got, []claim.Agent{"planner", "implementer-2", "tester", "reviewer", ""}) {
		t.Fatalf("the default steps after version 1 are named %q, want the names they held", got)
	}
	mustTake(t, "version 1 given again", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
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

// numberedImplementerAtTesting follows a legal one-task revision: key a reserves implementer,
// the owner stops the task, and version 2 gives its unkeyed implementation step implementer-2.
// That claim completes normally, leaving its stored run ended while the tester works.
func numberedImplementerAtTesting(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, record.Run, record.Run) {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "version 1", apply(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer:a", "tester", "reviewer"))))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	mustTake(t, "stop version 1", apply("stop-numbered-fixture", ownersStop(t, root, "a")))
	mustTake(t, "version 2", apply(planID(root.Key, root.Generation, 2),
		ownersPlan(t, root.Key, root.Generation, 2, givenTask(t, "Build the widget.", "implementer", "tester:a", "reviewer"))))
	if names := storedAgentNames(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, "a"); !slices.Equal(names, []claim.Agent{"implementer-2", "implementer", "reviewer"}) {
		t.Fatalf("version 2's legal agent allocation = %q, want implementer-2, implementer, reviewer", names)
	}
	implemented := entryOf(t, pool, root.Key, claim.RoleImplementer)
	want, err := claim.AgentToken("legion", root.Key, "implementer-2")
	if err != nil || implemented.Claim != want || implemented.Ref.Task().String() != "a" || implemented.Ref.Position() != 1 {
		t.Fatalf("version 2's implementation run = %+v, want task a's step 1 under %s: %v", implemented, want, err)
	}
	mustTake(t, "numbered implementer's completion", apply("numbered-implemented", intake.HandoffComplete{
		Issue: root.Key, Generation: root.Generation, Task: "a", Role: claim.RoleImplementer,
		Claim: implemented.Claim, Entry: implemented.Entry.Entry, Commit: "head", Summary: "implemented",
		HandoffRecord: "numbered-implementation", HandoffVersion: 1}))
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		implemented, found, err = engine.store.Run(ctx, tx, implemented.Ref)
		if err == nil && (!found || implemented.Mark != record.RunEnded) {
			t.Fatalf("the completed numbered run = %+v, found %t; want the same stored run ended", implemented, found)
		}
		return err
	})
	tester := entryOf(t, pool, root.Key, claim.RoleTester)
	if tester.Ref.Task() != implemented.Ref.Task() || tester.Ref.Position() != 2 || tester.Mark != record.RunOpen {
		t.Fatalf("the tester's run = %+v, want task a's open step 2 beside ended run %+v", tester, implemented.Ref)
	}
	return root, implemented, tester
}
