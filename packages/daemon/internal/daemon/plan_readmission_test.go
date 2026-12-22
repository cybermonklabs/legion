// The plan an owner gives for a child of its tree before the daemon records the child, through the
// re-admission of the tree's root. The test boots the whole daemon over the real Dispatch of this
// package's tests and walks the root from its owner's plan (ownerStepsRig, owner_steps_rig_test.go);
// each fact reaches the daemon through its own routes, its own reads and the stream it consumes.
package daemon

import (
	"context"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// parentStatusRepairActor is the actor Dispatch's start-up repair of the parent-status rule writes
// as.
var parentStatusRepairActor = scratchActor{Kind: "system", ID: "parent-status-rule"}

// issueAdmissionMessages are the daemon's log messages that admit an issue.
var issueAdmissionMessages = []string{
	slotTakenLine,
	"admission: a request on a merged issue starts its next change",
	"admission: queued a person's handover",
}

// issueAdmissionLines is each line of the daemon's JSON log logs that admits key: its message one of
// issueAdmissionMessages.
func issueAdmissionLines(t *testing.T, logs, key string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range loggedLines(t, logs, "admission:") {
		if msg, _ := line["msg"].(string); line["issue"] == key && slices.Contains(issueAdmissionMessages, msg) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestARepairedParentStartsNoGeneration(t *testing.T) {
	t.Parallel()
	for _, boot := range []bool{false, true} {
		name := "live event"
		if boot {
			name = "repair while the daemon is stopped"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			board := startScratchDispatchOn(t, scratchDispatchOptions{})
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 1, config.Project{})
			root, child := r.key, r.childInBacklog()
			r.givePlan("implementer", "reviewer")
			r.openGate(phase.Implementing)
			r.walkSteps([]string{"implementer", "reviewer"})
			r.waitPhaseOf(root, phase.Verifying)
			r.doneByPerson()
			r.waitLingerEnded(1)
			r.waitTreeCleaned()

			before := recordOf(t, r.st.Pool(), r.records, root)
			finished := r.storedPlan(root, before.Generation)
			if before.Phase != phase.Done || finished == nil || len(finished.Tasks) != 1 || finished.Tasks[0].State != record.TaskDone {
				t.Fatalf("fixture did not complete: root %+v, plan %+v", before, finished)
			}
			closed := scratchIssueOf(t, board.base, root)
			open := scratchIssueOf(t, board.base, child)
			if closed.Status != "done" || open.Status != "backlog" || open.Parent == nil || *open.Parent != root {
				t.Fatalf("fixture must have an open child under a closed root: root %+v, child %+v", closed, open)
			}
			logStart := len(r.logs.String())
			launches := r.issueLaunches(root)
			if boot {
				r.d.stop()
			}
			board.stop()
			board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
			board.start()
			events := scratchEventsOf(t, board.base, root)
			index := slices.IndexFunc(events, func(e scratchEvent) bool {
				return e.Seq > closed.LastSeq && e.Type == "issue.updated" && e.Actor == parentStatusRepairActor
			})
			if index < 0 {
				t.Fatalf("Dispatch recorded no boot repair event for %s after sequence %d", root, closed.LastSeq)
			}
			repair := events[index]
			if boot {
				r.reboot()
				launches = nil
			} else {
				r.relayIssueEvent(root, repair.status(), repair.Type, createdIssue{Key: root, LastSeq: repair.Seq})
				testwait.Eventually(t, "the daemon to apply the Dispatch repair event "+repair.factID(), func() bool {
					var applied bool
					if err := r.st.Pool().QueryRow(ctx, `select exists (
						select 1 from processed_events where source = 'dispatch' and event_id = $1
					)`, repair.factID()).Scan(&applied); err != nil {
						t.Fatal(err)
					}
					return applied
				})
			}

			after := recordOf(t, r.st.Pool(), r.records, root)
			if after.LastDispatchSeq < repair.Seq || after.DispatchStatus != repair.status() {
				t.Fatalf("daemon read %s at %d, want repair to %s at or after %d", after.DispatchStatus, after.LastDispatchSeq, repair.status(), repair.Seq)
			}
			if after.Generation != before.Generation || after.Phase != phase.Done {
				t.Fatalf("repair to %s readmitted %s: generation %d in %s, want generation %d done",
					repair.status(), root, after.Generation, after.Phase, before.Generation)
			}
			admission := r.d.state().Admission
			if slices.Contains(admission.Active, root) || slices.Contains(admission.Waiting, root) {
				t.Errorf("repair put %s in admission: active %v, waiting %v", root, admission.Active, admission.Waiting)
			}
			if got := r.issueLaunches(root); !slices.Equal(got, launches) {
				t.Errorf("root launches after repair = %v, want %v", got, launches)
			}
			if got := r.storedPlan(root, before.Generation); !reflect.DeepEqual(got, finished) {
				t.Errorf("completed plan after repair = %+v, want %+v", got, finished)
			}
			for _, line := range issueAdmissionLines(t, r.logs.String()[logStart:], root) {
				t.Errorf("repair produced an admission for %s: %v", root, line)
			}
			if repair.status() != "in_progress" {
				t.Errorf("Dispatch reopened %s to %s, want in_progress", root, repair.status())
			}
		})
	}
}

// The architect of a tree gives the plan `implementer reviewer` for a child the daemon has not
// recorded, which stores it at generation 0. The root walks its own plan to its merge, where it
// waits in verifying, since the child in backlog holds its close (Dispatch lists it open). A person
// closes the root, the linger closes its tree, and a person sets the root todo again. The root's
// work merged, so that request starts the root's next change at generation 2 (D17 of the
// done-by-checks plan, admission's continuation mode): no clear runs, and the gate stands. The
// child's rows at generation 0 stand as given, and the root's plan stays at generation 1 as it ran.
// The architect of a tree is the claim of its root's key at every generation
// (record.ArchitectOfTree), so the root's architect, which the change's promotion resumes, still
// owns both plans. The change's first phase waits on the open child (awaiting_children, D10), and
// the architect's release of the child starts the child at implementing, the first step of the
// plan given for it, carried to the child's generation from its start; no planner of the child
// runs. The control: the same release of a child its owner gave no plan starts planning, the first
// of the project's default steps, and runs no implementer.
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
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
			root, architect := r.key, r.token(claim.RoleArchitect)
			child := r.childInBacklog()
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
			r.waitLingerEnded(1)
			ran := r.storedPlan(root, 1)
			if ran == nil || len(ran.Tasks) != 1 || ran.Tasks[0].State != record.TaskDone {
				t.Fatalf("the plan of %s at generation 1 after its merge = %+v, want its task a done", root, ran)
			}

			launched := len(r.launchesOfRole(claim.RoleArchitect))
			r.todoAgain()
			// The root's work merged, so the person's todo starts one next change of it at generation 2
			// (D17), whose first phase waits on the child open in backlog (D10): held at admitted, or in
			// awaiting_children holding that start. D17's opposite of the re-admission: no clear runs,
			// so the gate stays approved and needs no new opening, and the change is the one next
			// change of the root.
			var stands api.Issue
			if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
				stands = r.d.state().Issues[root]
				return stands.Generation == 2 && (stands.Phase == phase.AwaitingChildren || stands.Phase == phase.Admitted)
			}) {
				t.Fatalf("%s stands in %q at generation %d, want its next change at generation 2 waiting on its open child", root, stands.Phase, stands.Generation)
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

			// The linger's close of the tree suspended the architect, and the change's promotion resumes
			// it in its own session, whose pane comes up in that launch (reattach).
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the resume of "+string(architect), func() bool {
				return len(r.launchesOfRole(claim.RoleArchitect)) > launched
			})
			r.reattach(r.worker(claim.RoleArchitect))

			status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
				api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false)
			if status != http.StatusOK {
				t.Fatalf("release_children of %s = %d %s, want 200", child, status, body)
			}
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

// childInBacklog creates a child of the walk's issue in Dispatch, as a person, and moves it to
// backlog, where an architect's release_children takes it from. The daemon records nothing of it
// until that release. It answers the child's key.
func (r *ownerStepsRig) childInBacklog() string {
	r.t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "A child released after its root runs again",
		"parent": r.key}, http.StatusCreated, &created)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	return created.Key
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

// stepRoles is the roles of steps in their order, one space between two.
func stepRoles(steps []record.PlanStep) string {
	roles := make([]string, len(steps))
	for i, step := range steps {
		roles[i] = step.Role
	}
	return strings.Join(roles, " ")
}

// waitLingerEnded waits for the record to hold the end of the linger of the walk's issue at
// generation as applied (intake.LingerExpired): the outbox applies it once the linger's time has
// passed, and it closes the tree.
func (r *stepRecordsRig) waitLingerEnded(generation uint64) {
	r.t.Helper()
	event := fmt.Sprintf("linger:%s:%d", r.key, generation)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the end of the linger of "+r.key, func() bool {
		var applied int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'outbox' and event_id = $1`,
			event).Scan(&applied); err != nil {
			r.t.Fatalf("count the end of the linger of %s: %v", r.key, err)
		}
		return applied == 1
	})
}

// waitTreeCleaned waits for the cleanup of the walk's tree, which the end of its linger began
// (waitLingerEnded), to be confirmed (tree_lifecycles.cleanup_confirmed_at). The outbox closes the
// tree after that end is applied: it suspends and retires every claim of the tree, each retirement
// through the runtime's release of the claim, and the confirmation follows the last of them and
// the runtime's release of the tree (store.CleanupReservedTree). So a test that acts at the
// linger's end, a stop of the daemon among its acts, acts at any point of that close. Once the
// cleanup is confirmed, each pane of the tree is gone, as the runtime's release stopped its
// process, so a restart reconnects none of them (reboot): the daemon knows no boot token of a
// retired claim, and would refuse the hello of its pane.
func (r *stepRecordsRig) waitTreeCleaned() {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the cleanup of the tree of "+r.key, func() bool {
		var cleaned bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from tree_lifecycles
			where project = $1 and tree = $2 and cleanup_confirmed_at is not null)`, r.project, r.key).Scan(&cleaned); err != nil {
			r.t.Fatalf("read the lifecycle of the tree of %s: %v", r.key, err)
		}
		return cleaned
	})
	for _, c := range r.claims {
		if c.tree != r.key {
			continue
		}
		if !slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool { return call.Method == "Release" && call.Released.Claim == c.token }) {
			r.t.Fatalf("the cleanup of the tree of %s was confirmed with no release of %s by the runtime", r.key, c.token)
		}
		c.closeConn()
		c.exited.Store(true)
	}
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
