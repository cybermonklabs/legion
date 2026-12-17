// The plan an owner gives for a child of its tree before the daemon records the child, through the
// re-admission of the tree's root. The test boots the whole daemon over the real Dispatch of this
// package's tests and walks the root from its owner's plan (ownerStepsRig, owner_steps_rig_test.go);
// each fact reaches the daemon through its own routes, its own reads and the stream it consumes.
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The architect of a tree gives the plan `implementer reviewer` for a child the daemon has not
// recorded, which stores it at generation 0. The root walks its own plan to its merge, where it
// waits in verifying, since the child in triage holds its close (Dispatch lists it open). A person
// closes the root, which queues the close of its tree, and a person sets the root todo again. The
// root's work merged, so that request starts the root's next change at generation 2 (D17 of the
// done-by-checks plan, admission's continuation mode): no clear runs, and the gate stands. The
// child's rows at generation 0 stand as given, and the root's plan stays at generation 1 as it ran.
// The architect of a tree is the claim of its root's key at every generation
// (record.ArchitectOfTree), so the root's architect, which the change's promotion resumes, still
// owns both plans. Nothing shows the daemon the child before the change's first phase, planning,
// starts: the rig relays no Dispatch event of it, and no controller tick runs until the test sends
// one. That tick's read of Dispatch lists the open child under the root, and the root plans on,
// since an open child holds a parent's next start and stops no phase under way. The architect's
// own todo on the child in Dispatch, from triage, then starts the child at implementing, the first
// step of the plan given for it, carried to the child's generation from its start; no planner of
// the child runs. The control: the same todo on a child its owner gave no plan starts planning, the
// first of the project's default steps, and runs no implementer.
func TestAPlanGivenBeforeAChildIsReleasedWaitsThroughItsRootsReadmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		given        bool
		first        phase.Phase
		starts, none claim.Role
	}{
		{"the plan given at generation 0 starts the released child at implementing", true, phase.Implementing, claim.RoleImplementer, claim.RolePlanner},
		{"control: a child its owner gave no plan starts planning", false, phase.Planning, claim.RolePlanner, claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ticks := make(chan time.Time)
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{},
				func(r *ownerStepsRig) { r.tune = func(o *overrides) { o.controllerTicks = ticks } })
			root, architect := r.key, r.token(claim.RoleArchitect)
			child := r.childFiledInTriage()
			var given *record.StoredPlan
			if tc.given {
				artifact := r.documentOf(child, "plan.md", planOf("implementer", "reviewer"))
				if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
					t.Fatalf("register_plan of %s's plan = %d %s, want 200", child, status, body)
				}
				given = r.storedPlan(child, 0)
				if given == nil || given.Version.Source != record.PlanSourceOwner || given.Version.ArtifactID != artifact || given.Version.Version != 1 ||
					given.Version.GivenBy != architect {
					t.Fatalf("the plan of %s at generation 0 = %+v, want version 1 of %s given by %s", child, given, artifact, architect)
				}
			}
			r.givePlan("implementer", "reviewer")
			r.openGate(phase.Implementing)
			r.walkSteps([]string{"implementer", "reviewer"})
			r.waitPhaseOf(root, phase.Verifying)
			r.doneByPerson()
			r.waitTreeClosed(1)
			ran := r.storedPlan(root, 1)
			if ran == nil || len(ran.Tasks) != 1 || ran.Tasks[0].State != record.TaskDone {
				t.Fatalf("the plan of %s at generation 1 after its merge = %+v, want its task a done", root, ran)
			}

			launched := len(r.launchesOfRole(claim.RoleArchitect))
			r.todoAgain()
			// The root's work merged, so the person's todo starts one next change of it at generation 2
			// (D17). D17's opposite of the re-admission: no clear runs, so the gate stays approved and
			// needs no new opening, and the change is the one next change of the root.
			r.waitStands(root, 2, phase.Planning)
			ticks <- time.Now()
			r.waitChildCopied(root, child)
			if stands := r.d.state().Issues[root]; stands.Generation != 2 || stands.Phase != phase.Planning {
				t.Fatalf("%s stands in %q at generation %d once the daemon reads its open child %s, want planning at generation 2: an open child stops no phase under way",
					root, stands.Phase, stands.Generation, child)
			}
			r.wantOneNextChangeOnItsKeptGate(root, 2)
			if got := r.storedPlan(child, 0); !reflect.DeepEqual(got, given) {
				t.Fatalf("the plan of %s at generation 0 after the next change of %s started = %+v, want %+v as given", child, root, got, given)
			}
			if got := r.storedPlan(root, 1); !reflect.DeepEqual(got, ran) {
				t.Fatalf("the plan of %s at generation 1 after its next change started = %+v, want %+v as it ran", root, got, ran)
			}
			if _, recorded := r.d.state().Issues[child]; recorded {
				t.Fatalf("%s is recorded before its release, want it unrecorded", child)
			}

			// The root's leave suspended the architect and its tree's close retired it; the change's
			// promotion relaunches it in its own session, whose pane comes up in that launch
			// (reattach).
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the resume of "+string(architect), func() bool {
				return len(r.launchesOfRole(claim.RoleArchitect)) > launched
			})
			r.reattach(r.worker(claim.RoleArchitect))

			r.architectSetsChildTodo(child)
			r.waitPhaseOf(child, tc.first)
			r.awaitLaunch(r.tokenOf(child, tc.starts))
			if launches := r.issueLaunches(child); slices.Contains(launches, "Spawn "+string(tc.none)) || slices.Contains(launches, "Resume "+string(tc.none)) {
				t.Fatalf("the release of %s launched %v, want no %s", child, launches, tc.none)
			}
			generation := r.d.state().Issues[child].Generation
			taken := r.storedPlan(child, generation)
			if taken == nil || len(taken.Tasks) != 1 || taken.Tasks[0].State != record.TaskRunning ||
				taken.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("the plan of %s at generation %d = %+v, want one task running at step 1", child, generation, taken)
			}
			if !tc.given {
				if taken.Version.Source != record.PlanSourceDefault {
					t.Fatalf("the plan of %s at generation %d is %+v, want the project's default steps", child, generation, taken.Version)
				}
				return
			}
			if taken.Version.Source != record.PlanSourceOwner || taken.Version.ArtifactID != given.Version.ArtifactID || taken.Version.Version != 1 ||
				taken.Version.GivenBy != architect || taken.Tasks[0].Task != "a" || stepRoles(taken.Steps["a"]) != "implementer reviewer" {
				t.Fatalf("the plan of %s at generation %d = %+v, want version 1 of %s given by %s, task a with the steps implementer reviewer",
					child, generation, taken, given.Version.ArtifactID, architect)
			}
			if got := r.storedPlan(child, 0); !reflect.DeepEqual(got, given) {
				t.Fatalf("the plan of %s at generation 0 after its release = %+v, want %+v as given", child, got, given)
			}
		})
	}
}

// wantOneNextChangeOnItsKeptGate fails the test unless issue stands on one next change, at
// generation, with every row of its design gate still approved: a request on merged work starts
// that change with the gate kept and runs no clear of the tree (D17 of the done-by-checks plan),
// where a re-admission empties the gate and asks for a new opening.
func (r *ownerStepsRig) wantOneNextChangeOnItsKeptGate(issue string, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	var stored *record.Issue
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stored, err = r.records.Issue(ctx, tx, issue); err != nil {
			return err
		}
		gates, err = r.records.GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read %s and its gate: %v", issue, err)
	}
	if stored == nil || stored.NextChange != generation || stored.NextChanges != 1 {
		r.t.Fatalf("%s = %+v, want one next change open at generation %d", issue, stored, generation)
	}
	if len(gates) == 0 {
		r.t.Fatalf("%s holds no gate row after its next change started, want its approved gate kept", issue)
	}
	for step, gate := range gates {
		if gate.ApprovedVersion == nil {
			r.t.Fatalf("%s's %s gate = %+v after its next change started, want it kept approved: no clear runs", issue, step, gate)
		}
	}
}

// childFiledInTriage creates a child of the walk's issue in Dispatch, as a person, which Dispatch
// creates in triage, where its architect's own todo takes it from (architectSetsChildTodo). The
// daemon records nothing of it until that todo. It answers the child's key.
func (r *ownerStepsRig) childFiledInTriage() string {
	r.t.Helper()
	var created struct {
		createdIssue
		Status string `json:"status"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "A child released after its root runs again",
		"parent": r.key}, http.StatusCreated, &created)
	if created.Status != "triage" {
		r.t.Fatalf("Dispatch created the child %s of %s at %s, want triage", created.Key, r.key, created.Status)
	}
	return created.Key
}

// architectSetsChildTodo is the session of the walk's issue's architect setting child todo in
// Dispatch itself, as `dispatch issue-update --status todo` writes it from triage (design row 14,
// R35), and the relay of the issue.updated event Dispatch stores for that write, whose actor is
// that session (relayIssueEvent).
func (r *ownerStepsRig) architectSetsChildTodo(child string) {
	t := r.t
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	code, body := r.agent(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"status": "todo", "actor": map[string]string{"kind": "session", "id": architect.session},
	})
	if code != http.StatusOK {
		t.Fatalf("%s's todo on %s in Dispatch = %d %s, want 200", architect.token, child, code, body)
	}
	var moved createdIssue
	if err := json.Unmarshal(body, &moved); err != nil {
		t.Fatalf("decode %s's todo on %s from %s: %v", architect.token, child, body, err)
	}
	r.relayIssueEvent(child, "todo", "issue.updated", moved)
	t.Logf("%s set %s todo in Dispatch at sequence %d", architect.token, child, moved.LastSeq)
}

// storedPlan is the plan of issue at generation as the daemon's store holds it, nil for none.
func (r *ownerStepsRig) storedPlan(issue string, generation uint64) *record.StoredPlan {
	r.t.Helper()
	ctx := context.Background()
	var stored *record.StoredPlan
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(ctx, tx, issue, generation)
		return err
	}); err != nil {
		r.t.Fatalf("read the plan of %s at generation %d: %v", issue, generation, err)
	}
	return stored
}

// waitChildCopied waits for the daemon's copy of Dispatch to hold child under parent
// (record.Store.DispatchChildren), which for a child the rig relays no event of only a read of
// Dispatch writes.
func (r *ownerStepsRig) waitChildCopied(parent, child string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the daemon's copy of "+child+" under "+parent, func() bool {
		var copied bool
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			children, err := r.records.DispatchChildren(ctx, tx, []string{parent})
			copied = slices.ContainsFunc(children[parent], func(row record.DispatchIssueRow) bool { return row.Key == child })
			return err
		}); err != nil {
			r.t.Fatalf("read the copy's children of %s: %v", parent, err)
		}
		return copied
	})
}

// stepRoles is the roles of steps in their order, one space between two.
func stepRoles(steps []record.PlanStep) string {
	roles := make([]string, len(steps))
	for i, step := range steps {
		roles[i] = step.Role
	}
	return strings.Join(roles, " ")
}

// waitTreeClosed waits for the record to hold the close of the tree of the walk's issue at
// generation as applied (intake.CloseTree, under workflow.CloseTreeEventID): the root's done
// queues it due at once, and the outbox applies it.
func (r *stepRecordsRig) waitTreeClosed(generation uint64) {
	r.t.Helper()
	event := workflow.CloseTreeEventID(r.key, generation)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the close of the tree of "+r.key, func() bool {
		var applied int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'outbox' and event_id = $1`,
			event).Scan(&applied); err != nil {
			r.t.Fatalf("count the close of the tree of %s: %v", r.key, err)
		}
		return applied == 1
	})
}

// todoAgain is a person setting the walk's issue todo in Dispatch, and the event Dispatch relays for
// that write (personMoves). The daemon's consumer reads it as it reads any issue event.
func (r *stepRecordsRig) todoAgain() {
	r.t.Helper()
	r.personMoves("todo", "issue.updated")
}

// waitStands waits for issue to stand in want at generation.
func (r *stepRecordsRig) waitStands(issue string, generation uint64, want phase.Phase) {
	r.t.Helper()
	var last api.Issue
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		last = r.d.state().Issues[issue]
		return last.Generation == generation && last.Phase == want
	}) {
		r.t.Fatalf("%s stands in %q at generation %d, want %s at %d", issue, last.Phase, last.Generation, want, generation)
	}
}

// doneByPerson is a person setting the walk's issue done in Dispatch, and the event Dispatch relays
// for that write (personMoves). The daemon's consumer reads it as it reads any issue event.
func (r *ownerStepsRig) doneByPerson() {
	r.t.Helper()
	r.personMoves("done", "issue.closed")
}
