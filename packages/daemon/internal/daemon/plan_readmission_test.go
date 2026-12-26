package daemon

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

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
			r := seededOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), board, 0, config.Project{}, newStepRecordsGitHub(t))
			root := seedVerifyingRepairParent(t, r)
			r.boot()
			child := r.childInBacklog()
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
				return e.Seq > closed.LastSeq && e.Type == "issue.updated" && e.Actor == (scratchActor{Kind: "system", ID: "parent-status-rule"})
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
				stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
				if err != nil {
					t.Fatal(err)
				}
				subject := "notifications.dispatch.issue." + root + "." + repair.Type
				stored, err := stream.GetLastMsgForSubject(ctx, subject)
				if err != nil {
					t.Fatalf("repair envelope did not reach the stream: %v", err)
				}
				var envelope struct {
					EventID string `json:"event_id"`
				}
				if err := json.Unmarshal(stored.Data, &envelope); err != nil || envelope.EventID != repair.factID() {
					t.Fatalf("want repair envelope %s at stream sequence %d, got %s (%v)", repair.factID(), stored.Sequence, envelope.EventID, err)
				}
				dispatchHandled(t, r.js, r.cfg.Project, stored.Sequence)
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
			var versions int
			if err := r.st.Pool().QueryRow(ctx, `select count(*) from issue_plans where issue = $1`, root).Scan(&versions); err != nil {
				t.Fatalf("count the plan versions of %s after repair: %v", root, err)
			}
			if versions != 1 {
				t.Errorf("repair left %d plan versions of %s, want the one seeded version", versions, root)
			}
			for _, line := range loggedLines(t, r.logs.String()[logStart:], "admission:") {
				if line["issue"] == root {
					switch line["msg"] {
					case "admission: slot taken", "admission: queued a person's handover", "admission: a request on a merged issue starts its next change":
						t.Errorf("repair produced an admission for %s: %v", root, line)
					}
				}
			}
			if repair.status() != "in_progress" {
				t.Errorf("Dispatch reopened %s to %s, want in_progress", root, repair.status())
			}
		})
	}
}

func seedVerifyingRepairParent(t *testing.T, r *ownerStepsRig) string {
	t.Helper()
	const title = "A parent whose prior change has merged"
	const generation = 1
	ctx := t.Context()
	root, _ := r.approvedIssue(title)
	r.walkIssue = walkIssue{key: root.Key, title: title}
	artifact := r.document("plan.md", planOf("implementer", "reviewer"))
	r.person(http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &root)

	version := record.PlanVersion{
		Issue: root.Key, Generation: generation, Version: 1, ArtifactID: artifact,
		Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC(),
	}
	tasks := []record.PlanTask{
		{Issue: root.Key, Generation: generation, PlanVersion: 1, Task: "a", BlockText: "Make the change the issue asks for.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: root.Key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: root.Key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		_, err := recordtest.SeedAt(ctx, tx, r.records, record.Issue{
			Key: root.Key, Tree: root.Key, Project: r.cfg.Project, Title: title, Generation: generation,
			Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, HandedOver: true,
			Status: "testing", DispatchStatus: "in_progress", Rank: root.Rank, LastDispatchSeq: root.LastSeq,
		}, phase.Verifying)
		return err
	}); err != nil {
		t.Fatalf("seed %s with its completed legacy plan: %v", root.Key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root.Key, err)
	}
	return root.Key
}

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
			var stands api.Issue
			if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
				stands = r.d.state().Issues[root]
				return stands.Generation == 2 && (stands.Phase == phase.AwaitingChildren || stands.Phase == phase.Admitted)
			}) {
				t.Fatalf("%s stands in %q at generation %d, want its next change at generation 2 waiting on its open child", root, stands.Phase, stands.Generation)
			}
			r.wantOneNextChange(root, 2)
			if got := r.storedPlan(child, 0); !reflect.DeepEqual(got, given) {
				t.Fatalf("the plan of %s at generation 0 after the next change of %s started = %+v, want %+v as given", child, root, got, given)
			}
			if got := r.storedPlan(root, 1); !reflect.DeepEqual(got, ran) {
				t.Fatalf("the plan of %s at generation 1 after its next change started = %+v, want %+v as it ran", root, got, ran)
			}
			if _, recorded := r.d.state().Issues[child]; recorded {
				t.Fatalf("%s is recorded before its release, want it unrecorded", child)
			}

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

func (r *ownerStepsRig) wantOneNextChange(issue string, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	var stored *record.Issue
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Issue(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read %s: %v", issue, err)
	}
	if stored == nil || stored.NextChange != generation || stored.NextChanges != 1 {
		r.t.Fatalf("%s = %+v, want one next change open at generation %d", issue, stored, generation)
	}
}

func (r *ownerStepsRig) childInBacklog() string {
	r.t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "A child released after its root runs again",
		"parent": r.key}, http.StatusCreated, &created)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	return created.Key
}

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

func stepRoles(steps []record.PlanStep) string {
	roles := make([]string, len(steps))
	for i, step := range steps {
		roles[i] = step.Role
	}
	return strings.Join(roles, " ")
}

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
		if !r.letGo(c.token) {
			r.t.Fatalf("the cleanup of the tree of %s was confirmed while the daemon still holds the process of %s: since its last launch "+
				"the runtime was asked for no stop and no release of it, or the store still records a process of it", r.key, c.token)
		}
		c.closeConn()
		c.exited.Store(true)
	}
}

func (r *stepRecordsRig) todoAgain() {
	r.t.Helper()
	r.personMoves("todo", "issue.updated")
}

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

func (r *ownerStepsRig) doneByPerson() {
	r.t.Helper()
	r.personMoves("done", "issue.closed")
}
