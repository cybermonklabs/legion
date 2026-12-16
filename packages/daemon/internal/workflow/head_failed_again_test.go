package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	coreflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// againKey is the issue the tests of a settlement repeated at one head seed.
const againKey = "LEGION-208"

// againSeed records LEGION-208 in testing on a plan of one task, a, `implementer` then `tester`,
// standing at its tester with that step's run open at entry 1 after its implementer ran at entry 1,
// its own pull request #42 open at head on the issue's branch.
func againSeed(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation, planTask{id: "a", steps: []string{"implementer", "tester"},
		agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "tester"), record.RunEntry{Entry: 1}, stepClock, true)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1}, stepClock, false)
	return pool, engine
}

// lastReturnOf is task's last head_failed return as LEGION-208's record holds it now, the zero
// return for none.
func lastReturnOf(t *testing.T, pool *pgxpool.Pool, task string) record.LastReturn {
	t.Helper()
	var returns map[string]record.LastReturn
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		returns, err = record.LastReturnsOf(t.Context(), tx, againKey, 1)
		return err
	})
	return returns[task]
}

// capPromptsTo is each kept prompt LEGION-208's outbox holds for token, oldest first.
func capPromptsTo(t *testing.T, pool *pgxpool.Pool, token claim.Token) []record.CapPrompt {
	t.Helper()
	var prompts []record.CapPrompt
	for _, row := range issueOutboxOf(t, pool, againKey, string(record.OutboxKindCapPrompt)) {
		var prompt record.CapPrompt
		if err := json.Unmarshal(row.payload, &prompt); err != nil {
			t.Fatalf("decode kept prompt %d of %s: %v", row.id, againKey, err)
		}
		if prompt.Claim == token {
			prompts = append(prompts, prompt)
		}
	}
	return prompts
}

// deliver applies the workflow core's delivered event of the task owe effect owed, as the daemon's
// runtime applies it once the supervisor hands the start to its worker (owedTaskDelivered).
func deliver(t *testing.T, pool *pgxpool.Pool, engine *Engine, owed core.EffectID) {
	t.Helper()
	runner := workflowcore.Runner(nil, workflowcore.New(adapterStore(engine), engine)).WithClock(engine)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := runner.ApplyIn(ctx, tx, againKey, workflowcore.DeliveredKey(owed), workflowcore.Event(againKey, coreflow.NewDelivered(0, owed)))
		return err
	})
}

// A red CI settlement repeated at the head a task returned at makes no second return (design row 1
// of INFRA-3570, the repeated settlement; LEGION, 00:01Z). Task a, which implements, fails unit at
// head and goes back to its implementer, counted once, its last return {head, [unit]} and one start
// of its implementer owed; that start is delivered. A second settlement of head failing build and
// unit (a newer generation, which applies) raises head_failed again under a key that names the head
// and the failing set, and the core grows the last return to [unit, build] and tells the implementer
// of a once of build alone, with no second start, no move and no second round. A third settlement of
// the same failing set applies nothing more. Where the start is not yet delivered at the second
// settlement, the return grows and nobody is told: the start the carrier queued is the one the
// worker reads.
//
// The fault it catches is a key that names the head alone (its control: review.go's ciFailedAt key
// as it stood before, head_failed:ci:<repo>#<n>:<head>), under which the second settlement applies
// nothing: the newly failing check is dropped, and the last return stays [unit].
func TestARepeatedRedSettlementAtOneHeadGrowsTheReturnAndTellsOnce(t *testing.T) {
	t.Parallel()
	implementer := agentClaim(t, againKey, "implementer")
	backAtImplementer := hfStands{state: record.TaskRunning, place: stepPlace(1), pass: 1, rounds: 1}
	for _, tc := range []struct {
		name      string
		delivered bool
		told      []string
	}{
		{name: "the start delivered between them tells the implementer once of the check newly failing", delivered: true,
			told: []string{"more checks fail at head head of task a of LEGION-208: build"}},
		{name: "a start not yet delivered tells nobody"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := againSeed(t)
			apply := applyFacts(t, pool, engine)
			hfApplied(t, "the first red settlement of head", apply("settled-head-1", settledAt("head", 1, "unit")))
			if got, want := lastReturnOf(t, pool, "a"), (record.LastReturn{Head: "head", Failing: []string{"unit"}}); !reflect.DeepEqual(got, want) {
				t.Fatalf("after the first red settlement a's last return is %+v, want %+v", got, want)
			}
			starts := startsOfTask(t, pool, againKey, claim.RoleImplementer, "a")
			if len(starts) != 1 || starts[0].Obligation == nil {
				t.Fatalf("after the first red settlement the implementer's starts of a = %+v, want one that names its obligation", starts)
			}
			if tc.delivered {
				deliver(t, pool, engine, core.EffectID(starts[0].Obligation.Episode))
			}

			hfApplied(t, "the second red settlement of head", apply("settled-head-2", settledAt("head", 2, "build", "unit")))
			grown := record.LastReturn{Head: "head", Failing: []string{"unit", "build"}}
			if got := lastReturnOf(t, pool, "a"); !reflect.DeepEqual(got, grown) {
				t.Fatalf("after a second red settlement of head that newly fails build a's last return is %+v, want %+v", got, grown)
			}
			if got := hfStandsOf(t, pool, engine, "a"); got != backAtImplementer {
				t.Fatalf("after the second red settlement a stands %+v, want %+v: no second return", got, backAtImplementer)
			}
			if starts := startsOfTask(t, pool, againKey, claim.RoleImplementer, "a"); len(starts) != 1 {
				t.Fatalf("after the second red settlement the implementer's starts of a = %d, want still one", len(starts))
			}
			var told []string
			for _, prompt := range capPromptsTo(t, pool, implementer) {
				if prompt.Role != claim.RoleImplementer {
					t.Fatalf("a kept prompt to a's implementer names the role %s, want implementer", prompt.Role)
				}
				told = append(told, prompt.Body)
			}
			if !reflect.DeepEqual(told, tc.told) {
				t.Fatalf("after the second red settlement a's implementer is told %q, want %q", told, tc.told)
			}

			hfApplied(t, "the third red settlement of head", apply("settled-head-3", settledAt("head", 3, "unit", "build")))
			if got := lastReturnOf(t, pool, "a"); !reflect.DeepEqual(got, grown) {
				t.Fatalf("after a third red settlement of the same checks a's last return is %+v, want %+v", got, grown)
			}
			if prompts := capPromptsTo(t, pool, implementer); len(prompts) != len(tc.told) {
				t.Fatalf("after a third red settlement of the same checks a's implementer holds %d kept prompts, want %d", len(prompts), len(tc.told))
			}
			if starts := startsOfTask(t, pool, againKey, claim.RoleImplementer, "a"); len(starts) != 1 {
				t.Fatalf("after the third red settlement the implementer's starts of a = %d, want still one", len(starts))
			}
		})
	}
}

// A push that moves the head of a task's own pull request away from the head of its last head_failed
// return clears that return (design row 1 of INFRA-3570): the core makes no second return at a head
// it returned at, and a failure at the new head is a new failure. The write that clears it is the
// engine's putPullRequest of the synchronize (clearLastReturnOnHeadMove). A settlement that keeps the
// head, the green one of head, leaves the return as it stands.
//
// The fault it catches is a synchronize that clears nothing (its control: putPullRequest without its
// call of clearLastReturnOnHeadMove), under which a's last return stays {head, [unit]} at head-2.
func TestAMovedHeadClearsTheTasksLastReturn(t *testing.T) {
	t.Parallel()
	pool, engine := againSeed(t)
	apply := applyFacts(t, pool, engine)
	hfApplied(t, "the red settlement of head", apply("settled-head-1", settledAt("head", 1, "unit")))
	returned := record.LastReturn{Head: "head", Failing: []string{"unit"}}
	if got := lastReturnOf(t, pool, "a"); !reflect.DeepEqual(got, returned) {
		t.Fatalf("after the red settlement a's last return is %+v, want %+v: this case proves nothing", got, returned)
	}
	hfApplied(t, "the green settlement of head", apply("settled-head-2", settledAt("head", 2)))
	if got := lastReturnOf(t, pool, "a"); !reflect.DeepEqual(got, returned) {
		t.Fatalf("after a green settlement of the same head a's last return is %+v, want %+v", got, returned)
	}
	hfApplied(t, "the push to head-2", apply("synchronized-head-2", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(againKey), Before: "head", HeadSHA: "head-2", Sender: "legion-implementer[bot]"}))
	if pr := recordedPR(t, pool, againKey); pr.HeadSHA != "head-2" {
		t.Fatalf("after the push #42 stands at %s, want head-2: this case proves nothing", pr.HeadSHA)
	}
	if got := lastReturnOf(t, pool, "a"); got.Head != "" || len(got.Failing) != 0 {
		t.Fatalf("after the push to head-2 a's last return is %+v, want none", got)
	}
}
