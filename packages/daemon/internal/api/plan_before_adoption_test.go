package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const adoptionTree = "LEGION-168"

type adoptionHarness struct {
	*harness
	records   record.Store
	statuses  *statusRecorder
	architect liveClaim
}

func newAdoptionHarness(t *testing.T, cap int) *adoptionHarness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: steps}, log, workflowtest.Core)
	admission := admit.New(records, engine, cap, testDispatchProject, log)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{
		adoptionTree: {Key: adoptionTree, ResolvedRepo: "acme/widgets", Status: "in_progress"},
	}}
	h.serveWith(Options{
		Steps:      steps,
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admission}, Dispatch: statuses,
	})
	h.recordIssue(record.Issue{Key: adoptionTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree,
		Project: testDispatchProject, Title: adoptionTree, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "A"})
	approved := 1
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: adoptionTree, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: adoptionTree, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree: %v", err)
	}
	h.openTree(t, testDispatchProject, adoptionTree)
	return &adoptionHarness{harness: h, records: records, statuses: statuses,
		architect: newLiveClaim(t, h, adoptionTree, claim.RoleArchitect)}
}

func (a *adoptionHarness) shows(key, status, parent string, seq int64, handed bool) {
	a.statuses.issues[key] = dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status, Parent: &parent, Rank: "B", HandedOver: handed, LastSeq: seq}
}

func (a *adoptionHarness) applyTodo(key string) {
	a.t.Helper()
	dispatchStatusMove(a.t, a.harness, a.rankHandlers, a.statuses, key, "todo")
	testrank.Drain(a.t, a.store.Pool(), a.rankHandlers...)
}

func (a *adoptionHarness) assertJoinedAndPlanning(key string, generation uint64) {
	a.t.Helper()
	got := recordedChild(a.t, a.harness, key)
	if got == nil || got.Tree != adoptionTree || got.Phase != phase.Planning || got.Generation != generation {
		a.t.Fatalf("%s = %#v, want planning in the tree of %s at generation %d", key, got, adoptionTree, generation)
	}
	var starts int
	if err := a.store.Pool().QueryRow(a.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = $2 and payload->>'tree' = $3 and (payload->>'generation')::bigint = $4
		and coalesce(payload->>'task', '') <> ''`, key, string(claim.RolePlanner), adoptionTree, int64(generation)).Scan(&starts); err != nil {
		a.t.Fatalf("count planner starts for %s: %v", key, err)
	}
	if starts != 1 {
		a.t.Fatalf("%s has %d planner starts in %s at generation %d, want one", key, starts, adoptionTree, generation)
	}
	var slotted bool
	if err := a.store.Pool().QueryRow(a.t.Context(), `select exists(select 1 from slots where issue = $1)`, key).Scan(&slotted); err != nil {
		a.t.Fatalf("read the slot of %s: %v", key, err)
	}
	if !slotted {
		a.t.Fatalf("%s runs without its own slot", key)
	}
}

func (a *adoptionHarness) planAt(key string, generation uint64) *record.StoredPlan {
	a.t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(a.t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = a.records.Plan(ctx, tx, key, generation)
		return err
	}); err != nil {
		a.t.Fatalf("read the plan of %s at generation %d: %v", key, generation, err)
	}
	return stored
}

func TestAQueuedRootsPlanWaitsForItsDispatchParentChange(t *testing.T) {
	const key, filler = "LEGION-214", "LEGION-160"
	a := newAdoptionHarness(t, 1)
	a.recordIssue(record.Issue{Key: filler, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: filler,
		Project: testDispatchProject, Title: filler, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "0", HandedOver: true, LastDispatchSeq: 1})
	if err := store.Transact(t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return a.records.PutSlot(ctx, tx, record.Slot{Issue: filler, Index: 9, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("seed the slot of %s: %v", filler, err)
	}
	a.openTree(t, testDispatchProject, filler)
	a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: testDispatchProject, Title: key, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	a.shows(key, "todo", adoptionTree, 2, true)
	a.statuses.documents = map[string]string{childDoc: key}
	a.statuses.approvals = map[string]dispatch.Approval{childDoc: {State: "none", LatestVersion: 2}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"))
	a.statuses.givePlan(childDoc, 2, taskBlock("a", "planner implementer reviewer"))
	if answer := registerPlan(a.harness, a.architect.grant(t), key, childDoc, 2); answer.Code != http.StatusOK {
		t.Fatalf("give the plan before the parent event = %d %s, want 200", answer.Code, answer.Body)
	}
	refused(t, registerPlan(a.harness, a.architect.grant(t), key, childDoc, 1), http.StatusConflict, "PLAN_VERSION_OLD")
	if waiting := a.planAt(key, 0); waiting == nil || waiting.Version.Version != 2 || waiting.Version.GivenBy != a.architect.token {
		t.Fatalf("plan waiting at generation 0 = %+v, want the new owner's version 2", waiting)
	}
	if before := recordedChild(t, a.harness, key); before == nil || before.Tree != key || before.Phase != phase.Admitted {
		t.Fatalf("before the parent event %s = %#v, want a queued root of its own", key, before)
	}

	event := intake.ObservedIssue(a.statuses.issues[key])
	event.Observed, event.Type, event.PersonActor = false, "issue.updated", "fixture-owner"
	if applied, err := intake.ApplyFact(t.Context(), a.store.Pool(), "dispatch", "reparent-queued-root", event, a.rankHandlers...); err != nil || applied.Refusal != nil {
		t.Fatalf("apply the parent change: %+v, %v", applied, err)
	}
	if adopted := recordedChild(t, a.harness, key); adopted == nil || adopted.Tree != adoptionTree || adopted.Phase != phase.Admitted {
		t.Fatalf("after the parent event %s = %#v, want admitted in %s", key, adopted, adoptionTree)
	}
	a.statuses.issues[filler] = dispatch.Issue{Key: filler, ResolvedRepo: "acme/widgets", Title: filler, Status: "in_progress", Rank: "0", HandedOver: true, LastSeq: 1}
	dispatchStatusMove(t, a.harness, a.rankHandlers, a.statuses, filler, "backlog")
	testrank.Drain(t, a.store.Pool(), a.rankHandlers...)

	a.assertJoinedAndPlanning(key, 2)
	if running := a.planAt(key, 2); running == nil || running.Version.Version != 2 || running.Version.GivenBy != a.architect.token {
		t.Fatalf("the plan of the adopted child's first step = %+v, want the new owner's version 2", running)
	}
}

func TestAQueuedRootCanRegisterItsPlanBeforeTodo(t *testing.T) {
	const key, version = "LEGION-214", 1
	for _, status := range []string{"backlog", "triage", "icebox"} {
		t.Run(status, func(t *testing.T) {
			a := newAdoptionHarness(t, 2)
			a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: testDispatchProject, Title: key, Phase: phase.Done, Generation: 1, Status: status, DispatchStatus: status,
				Rank: "B", HandedOver: true, LastDispatchSeq: 1})
			a.shows(key, status, adoptionTree, 2, true)
			a.statuses.documents = map[string]string{childDoc: key}
			a.statuses.approvals = map[string]dispatch.Approval{childDoc: {State: "none", LatestVersion: version}}
			a.statuses.plans = map[string]dispatch.DocumentVersion{}
			a.statuses.givePlan(childDoc, version, taskBlock("a", "planner implementer reviewer"))

			if answer := registerPlan(a.harness, a.architect.grant(t), key, childDoc, version); answer.Code != http.StatusOK {
				t.Fatalf("register_plan while %s is in %s = %d %s, want 200", key, status, answer.Code, answer.Body)
			}
			if waiting := a.planAt(key, 0); waiting == nil || waiting.Version.ArtifactID != childDoc || waiting.Version.Version != version || waiting.Version.GivenBy != a.architect.token {
				t.Fatalf("plan waiting at generation 0 = %+v, want version %d of %s given by %s", waiting, version, childDoc, a.architect.token)
			}
			if before := recordedChild(t, a.harness, key); before == nil || before.Tree != key || before.Status != status || before.Phase != phase.Done || before.Generation != 1 {
				t.Fatalf("before todo %s = %#v, want a parked root of its own in %s at generation 1", key, before, status)
			}

			const adoptedGeneration = 3
			a.applyTodo(key)
			a.assertJoinedAndPlanning(key, adoptedGeneration)
			running := a.planAt(key, adoptedGeneration)
			if running == nil || running.Version.ArtifactID != childDoc || running.Version.Version != version || running.Version.GivenBy != a.architect.token {
				t.Fatalf("the adopted child's plan = %+v, want version %d of %s given by %s", running, version, childDoc, a.architect.token)
			}
			if task, ok := running.TaskOf("a"); !ok || task.State != record.TaskRunning {
				t.Fatalf("the adopted child's task a = %+v (found %t), want running", task, ok)
			}
		})
	}
}

func TestPlanRegistrationDoesNotTakeAQueuedRootDispatchShowsDone(t *testing.T) {
	a := newAdoptionHarness(t, 2)
	const key = "LEGION-214"
	a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: testDispatchProject, Title: key, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog",
		Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	a.shows(key, "done", adoptionTree, 2, true)
	refused(t, registerPlan(a.harness, a.architect.grant(t), key, childDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	if waiting := a.planAt(key, 0); waiting != nil {
		t.Fatalf("the closed root received a waiting plan: %+v", waiting.Version)
	}
}

const previousAdoptionTree, reparentedMember = "LEGION-700", "LEGION-701"

func (a *adoptionHarness) recordReparentedMember(rootStatus string) {
	a.t.Helper()
	a.recordIssue(record.Issue{Key: previousAdoptionTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: previousAdoptionTree,
		Project: testDispatchProject, Title: previousAdoptionTree, Phase: phase.Done, Generation: 3, Status: rootStatus, DispatchStatus: rootStatus})
	a.recordIssue(record.Issue{Key: reparentedMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: previousAdoptionTree, Parent: record.ParentOf(previousAdoptionTree),
		Project: testDispatchProject, Title: reparentedMember, Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1})
	a.shows(reparentedMember, "in_progress", adoptionTree, 2, false)
	a.statuses.documents = map[string]string{childDoc: reparentedMember}
	a.statuses.approvals = map[string]dispatch.Approval{childDoc: {State: "none", LatestVersion: 2}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"))
	task := taskBlock("a", "planner implementer reviewer")
	task.Text = "Plan the change as a child of the new parent."
	a.statuses.givePlan(childDoc, 2, task)
}

func TestAReparentedMembersFirstStepRunsTheCurrentDispatchParentsPlan(t *testing.T) {
	const descendant = "LEGION-702"
	for _, status := range []string{"backlog", "done"} {
		t.Run(status, func(t *testing.T) {
			a := newAdoptionHarness(t, 2)
			a.recordReparentedMember(status)
			a.recordIssue(record.Issue{Key: descendant, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: previousAdoptionTree,
				Project: testDispatchProject, Title: descendant, Parent: record.ParentOf(reparentedMember), Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})

			if answer := registerPlan(a.harness, a.architect.grant(t), reparentedMember, childDoc, 2); answer.Code != http.StatusOK {
				t.Fatalf("register_plan from the current Dispatch parent before todo = %d %s, want 200", answer.Code, answer.Body)
			}
			if waiting := a.planAt(reparentedMember, 0); waiting == nil || waiting.Version.ArtifactID != childDoc || waiting.Version.Version != 2 || waiting.Version.GivenBy != a.architect.token {
				t.Fatalf("pending plan = %+v, want version 2 of %s from the current Dispatch parent", waiting, childDoc)
			}
			if before := recordedChild(t, a.harness, reparentedMember); before == nil || before.Tree != previousAdoptionTree || before.Phase != phase.Admitted || before.Generation != 2 {
				t.Fatalf("record before todo = %#v, want the old tree and generation unchanged", before)
			}

			a.applyTodo(reparentedMember)
			current := recordedChild(t, a.harness, reparentedMember)
			if current == nil || current.Parent == nil || *current.Parent != adoptionTree || current.Generation <= 2 {
				t.Fatalf("record after Dispatch todo = %#v, want a fresh run under %s", current, adoptionTree)
			}
			a.assertJoinedAndPlanning(reparentedMember, current.Generation)
			running := a.planAt(reparentedMember, current.Generation)
			if running == nil || running.Version.ArtifactID != childDoc || running.Version.Version != 2 || running.Version.GivenBy != a.architect.token {
				t.Fatalf("the first step's plan = %+v, want version 2 of %s from the current Dispatch parent", running, childDoc)
			}
			if task, ok := running.TaskOf("a"); !ok || task.BlockText != "Plan the change as a child of the new parent." ||
				task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("task a after todo = %+v, want version 2's task running at its first step", task)
			}
			if child := recordedChild(t, a.harness, descendant); child == nil || child.Tree != previousAdoptionTree || child.Generation != 1 {
				t.Fatalf("descendant after todo = %#v, want it left in the old tree and generation", child)
			}
		})
	}
}

func TestAnUnrelatedArchitectCannotRegisterAPlanForAReparentedMember(t *testing.T) {
	const unrelated = "LEGION-720"
	a := newAdoptionHarness(t, 2)
	a.recordReparentedMember("backlog")
	a.recordIssue(record.Issue{Key: unrelated, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: unrelated,
		Project: testDispatchProject, Title: unrelated, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true})
	a.openTree(t, testDispatchProject, unrelated)
	architect := newLiveClaim(t, a.harness, unrelated, claim.RoleArchitect)

	refused(t, registerPlan(a.harness, architect.grant(t), reparentedMember, childDoc, 2), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	var plans int
	if err := a.store.Pool().QueryRow(t.Context(), `select count(*) from issue_plans where issue = $1`, reparentedMember).Scan(&plans); err != nil {
		t.Fatalf("count the member's plans: %v", err)
	}
	if plans != 0 {
		t.Fatalf("the unrelated architect's refusal left %d plans for the member, want none", plans)
	}
}
