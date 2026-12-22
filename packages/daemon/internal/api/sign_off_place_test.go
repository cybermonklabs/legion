package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownerAcceptsTwice is the steps of a task whose owner accepts it before its implementation and
// again last (`acceptance:owner implementer reviewer acceptance:owner`), as register_plan stores
// them.
var ownerAcceptsTwice = []record.PlanStep{ownersAcceptance(), {Role: "implementer", Type: plan.TypeImplementation},
	{Role: "reviewer", Type: plan.TypeReview}, ownersAcceptance()}

// ownerAcceptsOnce is `implementer reviewer acceptance:owner`, as register_plan stores it.
var ownerAcceptsOnce = []record.PlanStep{{Role: "implementer", Type: plan.TypeImplementation}, {Role: "reviewer", Type: plan.TypeReview},
	ownersAcceptance()}

// ownersAcceptance is the step `acceptance:owner` as register_plan stores it.
func ownersAcceptance() record.PlanStep {
	return record.PlanStep{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"}
}

// seedAcceptancePlan replaces the plan rows of LEGION-208 at treeGeneration with one task, a,
// whose steps are steps, running at the step at place, and ends each run of LEGION-208 the seed
// left open. The route then reads no open run of a step (openStep), so the fence on the run it read
// cannot tell one acceptance of a from another, and only the place a sign-off names can.
func seedAcceptancePlan(t *testing.T, h *harness, place int, steps []record.PlanStep) {
	t.Helper()
	const key = "LEGION-208"
	version := record.PlanVersion{Issue: key, Generation: treeGeneration, Version: 5, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: rootArchitect208, GivenAt: time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)}
	task := record.PlanTask{Issue: key, Generation: treeGeneration, Task: "a", PlanVersion: 5, BlockText: "Task a.", State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
	rows := make([]record.PlanStep, len(steps))
	for i, step := range steps {
		step.Issue, step.Generation, step.Task, step.Position = key, treeGeneration, "a", i+1
		rows[i] = step
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "delete from plan_tasks where issue = $1 and generation = $2", key, int64(treeGeneration)); err != nil {
			return err
		}
		if err := record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, rows)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "update step_starts set run = 'ended' where issue = $1 and run = 'open'", key)
		return err
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	if entry := openStepOf(t.Context(), t, h, key); entry != (record.StepEntry{}) {
		t.Fatalf("the seed of %s left the run %+v open, want none", key, entry)
	}
}

// standTaskAt moves task of LEGION-208 to the step at place, running, as a move of the record
// between a route's read and its fact would.
func standTaskAt(ctx context.Context, t *testing.T, h *harness, task string, place int) {
	t.Helper()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, records, "LEGION-208", treeGeneration, task)
		if err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("stand task %s of LEGION-208 at step %d: %v", task, place, err)
	}
}

// taskPlaceOf is where the record stands task of LEGION-208.
func taskPlaceOf(t *testing.T, h *harness, task string) record.TaskPlace {
	t.Helper()
	var place record.TaskPlace
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, "LEGION-208", treeGeneration)
		if err != nil {
			return err
		}
		for _, each := range stored.Tasks {
			if each.Task == task {
				place = each.Place
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read where task %s of LEGION-208 stands: %v", task, err)
	}
	return place
}

// signOffPlaceCase is one sign-off of LEGION-208, whose task a runs steps and stands at the step at
// place with no run of a step open: the place the request names (nil for none), and the refusal it
// is answered, or none where it is taken. A refusal's words are held to message, whole, or, where
// golden names a fixture, to that fixture, which the route's own answer writes (`-update`).
type signOffPlaceCase struct {
	name    string
	place   any
	status  int
	code    string
	message string
	golden  string
}

// runSignOffPlaceCases sends each case's sign-off on a workflow of its own. A refused sign-off
// writes nothing in Dispatch and leaves task a in accepting at place; a taken one writes the
// acceptance and moves the issue on.
func runSignOffPlaceCases(t *testing.T, steps []record.PlanStep, place int, cases []signOffPlaceCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, statuses := newWorkflowAcceptanceHarness(t, func(context.Context, *harness, *workflow.Engine) {})
			seedAcceptancePlan(t, h, place, steps)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			body := map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}
			if tc.place != nil {
				body["place"] = tc.place
			}
			answer := h.request(http.MethodPost, "/legion/v1/signoff", body, nil)
			if tc.code == "" {
				if answer.Code != http.StatusOK {
					t.Fatalf("the sign-off %v = %d %s, want 200", body["place"], answer.Code, answer.Body)
				}
				if at := recordedPhase(t, h, "LEGION-208"); at == phase.Accepting {
					t.Fatalf("LEGION-208 is recorded in accepting after its sign-off was taken, want it moved on")
				}
				return
			}
			if tc.golden != "" {
				golden(t, tc.golden, Failure{Code: tc.code, Error: refused(t, answer, tc.status, tc.code)})
			} else {
				refusedSaying(t, answer, tc.status, tc.code, tc.message)
			}
			if len(statuses.writes) != 0 || len(statuses.acceptances) != 0 {
				t.Fatalf("the refused sign-off wrote %+v (acceptances %q) in Dispatch, want nothing", statuses.writes, statuses.acceptances)
			}
			if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
				t.Fatalf("LEGION-208 is recorded in %s after the refused sign-off, want accepting", at)
			}
			if got, want := taskPlaceOf(t, h, "a"), (record.TaskPlace{Kind: record.PlaceStep, Position: place}); got != want {
				t.Fatalf("task a stands at %+v after the refused sign-off, want %+v", got, want)
			}
		})
	}
}

// The owner's sign-off of a task that accepts twice names the acceptance it signs off, and the
// workflow judges that place against the acceptance the task stands at, whether or not a run of
// it is open. At the last acceptance a sign-off that names no place, as a plugin of an earlier
// contract sends it and as its restart retry sends again, is refused 400 PLACE_REQUIRED naming
// both acceptances and the one the task stands at; an explicit 0 is refused 400 INVALID_PLACE;
// and the sign-off of the first acceptance, sent again, 409 SIGNOFF_STALE_ENTRY. The control is
// the sign-off of the place the task stands at, which is taken. The words of the PLACE_REQUIRED
// and SIGNOFF_STALE_ENTRY refusals are fixtures, written from what the route answers here:
// packages/contracts parses each as a refusal, and the `legion` tool's restart test answers its
// sign_off with them (packages/pi-legion/src/tools-daemon-restart.test.ts).
func TestASignOffOfATaskThatAcceptsTwiceNamesItsAcceptanceGolden(t *testing.T) {
	runSignOffPlaceCases(t, ownerAcceptsTwice, 4, []signOffPlaceCase{
		{name: "no place", status: http.StatusBadRequest, code: "PLACE_REQUIRED", golden: "signoff-place-required.json"},
		{name: "place 0", place: 0, status: http.StatusBadRequest, code: "INVALID_PLACE",
			message: "place is the place of the acceptance step the sign-off is of, from 1"},
		{name: "the first acceptance's place", place: 1, status: http.StatusConflict, code: "SIGNOFF_STALE_ENTRY",
			golden: "signoff-place-stale.json"},
		{name: "control: the place it stands at", place: 4},
	})
}

// A task with one acceptance is signed off as before the sign-off-place entry: a sign-off that
// names no place, as a plugin of an earlier contract sends it, is of the acceptance the task stands
// at, and is taken. A place it names is judged all the same: 0 is refused 400 INVALID_PLACE, and
// the place of another step 409 SIGNOFF_STALE_ENTRY.
func TestASignOffOfATaskThatAcceptsOnceNeedsNoPlace(t *testing.T) {
	runSignOffPlaceCases(t, ownerAcceptsOnce, 3, []signOffPlaceCase{
		{name: "no place"},
		{name: "its place", place: 3},
		{name: "place 0", place: 0, status: http.StatusBadRequest, code: "INVALID_PLACE",
			message: "place is the place of the acceptance step the sign-off is of, from 1"},
		{name: "another step's place", place: 2, status: http.StatusConflict, code: "SIGNOFF_STALE_ENTRY",
			message: "the sign-off names step 2 of task a of LEGION-208, and LEGION-208 stands at the step at place 3 of that task now. " +
				"Read the evidence of the run that stands before you sign it off. This sign-off changed nothing."},
	})
}

// The place is judged where the sign-off's fact applies, under the fact lock, and not only where
// its route reads the record. Task a stands at its last acceptance when the route judges the
// sign-off of place 4 and writes retro in Dispatch; the record then moves a back to its first
// acceptance before the fact applies, with no run of either acceptance open. The fact is refused
// SIGNOFF_STALE_ENTRY, a stays at its first acceptance, and Dispatch gets back the needs_review it
// showed before the write.
func TestASignOffIsJudgedAtTheAcceptanceItsTaskStandsAtWhenItsFactApplies(t *testing.T) {
	h, statuses := newWorkflowAcceptanceHarness(t, func(ctx context.Context, h *harness, _ *workflow.Engine) {
		standTaskAt(ctx, t, h, "a", 1)
	})
	seedAcceptancePlan(t, h, 4, ownerAcceptsTwice)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refusedSaying(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "place": 4}, nil),
		http.StatusConflict, "SIGNOFF_STALE_ENTRY",
		"the sign-off names step 4 of task a of LEGION-208, and LEGION-208 stands at the step at place 1 of that task now. "+
			"Read the evidence of the run that stands before you sign it off. This sign-off changed nothing.")
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
	if got, want := taskPlaceOf(t, h, "a"), (record.TaskPlace{Kind: record.PlaceStep, Position: 1}); got != want {
		t.Fatalf("task a stands at %+v after the refused fact, want %+v", got, want)
	}
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}
}
