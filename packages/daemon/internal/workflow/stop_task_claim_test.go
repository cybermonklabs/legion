package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's stop of task a beside task b suspends no claim b's step holds. a's and b's steps of
// one role run on the role's one claim, as record.NameAgents names their agents: a's agent is
// named for the role and b's has none, and both names end the role's own token. So:
//
//   - Where a's implementer's step waits for that claim while b's implementer's step runs on it, a
//     state one act at a time per claim leads to (waitForAgent), the stop queues no step stop and
//     no suspend: a's act never ran there, and the claim's process works b's.
//   - Where a's step runs beside b's on that claim, at the implementer's step, held at the retro or
//     at the merge, which only a run from before one act at a time per claim holds, the stop
//     queues none either: the claim is b's step's too.
//   - Where a's step alone runs on its claim, a's merge on the merger's claim beside b at its
//     implementer's step, the stop still queues the step stop of that claim, the role's own, which
//     names none.
//   - Where a keyed agent works a's step on a claim of its own beside b's step on the role's own,
//     a claim no release writes yet (plan.Supported takes no key but the owner's), the step stop
//     names the keyed agent's claim, read from a's own row.
//
// b's own work goes on in each: it stays running at its place, its step waiting for nothing.
//
// The fault it catches is a stop that suspends the claim of the stopped task's step whatever other
// task's step holds it: the step stop of the role named for a's step, whose claim is the role's own
// token, under which b's step loses the process it runs in and nothing starts it again.
func TestAStopOfATaskSuspendsNoClaimAnotherTasksStepHolds(t *testing.T) {
	t.Parallel()
	named := [2]claim.Agent{claim.Agent(claim.RoleImplementer), ""}
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		agents [2]claim.Agent
		a, b   record.TaskPlace
		// held holds a where it stands before the stop, and waits leaves a's step waiting for its
		// agent.
		held, waits bool
		// stopped is the role the one step stop names, "" for none; keyed the agent whose claim a's
		// row names and the step stop names, "" for the role's own.
		stopped claim.Role
		keyed   claim.Agent
	}{
		{name: "a waits for the implementer's claim at its implementer's step, which b's implementer's step runs on",
			at: phase.Implementing, agents: named, a: stepPlace(1), b: stepPlace(1), waits: true},
		{name: "a at its implementer's step beside b's, both on the implementer's claim",
			at: phase.Implementing, agents: named, a: stepPlace(1), b: stepPlace(1)},
		{name: "a held at its retro beside b at its retro, both on the implementer's claim",
			at: phase.Retro, agents: named, a: atRetro, b: atRetro, held: true},
		{name: "a at its merge beside b at its merge, both on the merger's claim",
			at: phase.Merging, agents: named, a: atMerge, b: atMerge},
		{name: "a at its merge beside b at its implementer's step: the merger's claim is a's alone",
			at: phase.Merging, agents: named, a: atMerge, b: stepPlace(1), stopped: claim.RoleMerger},
		{name: "a keyed agent at a's implementer's step beside b's on the implementer's own claim",
			at: phase.Implementing, agents: [2]claim.Agent{"keyed", claim.Agent(claim.RoleImplementer)}, a: stepPlace(1), b: stepPlace(1),
			stopped: claim.RoleImplementer, keyed: "keyed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			seedMergingPairOf(t, pool, root, tc.agents, tc.a, tc.b, true)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				switch {
				case tc.held:
					return engine.store.HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
				case tc.waits:
					return engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "a", record.StepWaitAgent, new(stepClock))
				}
				return nil
			})
			if tc.keyed != "" {
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: tc.stopped, Claim: agentClaim(t, root.Key, tc.keyed), Entry: 1,
					StepTask: "a", StepPlace: tc.a.Position})
			}

			mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskStopped, tc.a)
			assertWaits(t, tasks, "b", tc.b, record.StepWaitNone)
			stops := superviseRowsOf(t, pool, root.Key, "step_stop")
			switch {
			case tc.stopped == "" && len(stops) != 0:
				t.Fatalf("the stop of a wrote the step stops %+v, want none: b's step holds a's claim", stops)
			case tc.stopped != "":
				var want claim.Token
				if tc.keyed != "" {
					want = agentClaim(t, root.Key, tc.keyed)
				}
				if len(stops) != 1 || stops[0].Role != tc.stopped || stops[0].Claim != want {
					t.Fatalf("the step stops of %s = %+v, want the one of a's %s naming the claim %q", root.Key, stops, tc.stopped, want)
				}
			}
			if suspends := superviseRowsOf(t, pool, root.Key, "suspend"); len(suspends) != 0 {
				t.Fatalf("the stop of a wrote the suspends %+v, want none: b's work goes on", suspends)
			}
		})
	}
}

// The owner's stop of task a, whose implementer's step runs on the implementer's one claim while
// task b's implementer's step waits for that claim (record.NameAgents' names: a's agent is named
// for the role and b's has none), ends a's act on the claim and leaves the claim to b. The stop
// queues the step stop of the implementer's claim, the role's own, since a's process works a's act
// there; in the same fact the settle hands the freed claim on (handOn), and b's step starts on it,
// its start queued after the step stop and naming b's task, so the outbox resumes the claim its own
// suspension holds with b's work, and no stop of the claim comes after b's start. b holds the claim
// and keeps it.
//
// It is the outcome of a stop beside a step that waits for the claim, which a stop that suspends
// the claim of the stopped task's step whatever other task's step holds it reaches too; it fails
// under a stop that suspends nothing where another task's step waits (a's turn would run on with
// b's task queued behind it, and no step stop would come before b's start), and under a stop whose
// step stop is queued after the hand-on's start (which would stop b's step).
func TestAStopOfATaskHandsItsClaimToTheStepThatWaitsForIt(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitAgent)

	mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")
	var ops []string
	stop, start := -1, -1
	for _, row := range issueOutboxOf(t, pool, root.Key, "supervise") {
		request := decodeSupervise(t, row)
		if request.Role != claim.RoleImplementer {
			continue
		}
		ops = append(ops, string(request.Op)+" "+request.PlanTask)
		switch {
		case request.Op == "step_stop" && request.Claim == "":
			stop = len(ops) - 1
		case request.Op == "start" && request.PlanTask == "b":
			start = len(ops) - 1
		}
	}
	if stop < 0 || start < stop {
		t.Fatalf("the implementer's supervise rows of %s = %q, want the step stop of the implementer's own claim, then b's start", root.Key, ops)
	}
	if after := slices.IndexFunc(ops[start+1:], func(op string) bool { return op == "step_stop " || op == "suspend " }); after >= 0 {
		t.Fatalf("the implementer's supervise rows of %s = %q, want no stop of the claim after b's start: b keeps the claim", root.Key, ops)
	}
}
