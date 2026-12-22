package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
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
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: steps, Linger: time.Hour}, log, workflowtest.Core)
	admission := admit.New(records, engine, cap, testDispatchProject, log)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{
		adoptionTree: {Key: adoptionTree, ResolvedRepo: "acme/widgets", Status: "in_progress"},
	}}
	h.serveWith(Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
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

func (a *adoptionHarness) observe(fact intake.DispatchIssue) {
	a.t.Helper()
	a.shows(fact.Key, fact.Status, fact.Parent, fact.Seq, fact.HandedOver)
	fact.Type, fact.Title, fact.ResolvedRepo, fact.Rank = "issue.updated", fact.Key, "acme/widgets", "B"
	if fact.ActorSession == "" {
		fact.PersonActor = "operator"
	}
	applyStatusMove(a.t, a.harness, a.rankHandlers, fmt.Sprintf("%s-%d", fact.Key, fact.Seq), fact)
}

func (a *adoptionHarness) observeTodo(key string, seq int64) {
	a.t.Helper()
	a.observe(intake.DispatchIssue{Key: key, Seq: seq, Status: "todo", Parent: adoptionTree, StatusChanged: true, StatusRights: true})
}

func (a *adoptionHarness) observeArchitectTodo(key string, seq int64) {
	a.t.Helper()
	a.observe(intake.DispatchIssue{Key: key, Seq: seq, Status: "todo", Parent: adoptionTree, StatusChanged: true, StatusRights: true,
		ActorSession: a.architect.session})
}

func (a *adoptionHarness) shows(key, status, parent string, seq int64, handed bool) {
	a.statuses.issues[key] = dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status,
		Parent: record.ParentOf(parent), Rank: "B", HandedOver: handed, LastSeq: seq}
}

func (a *adoptionHarness) record(key string) record.Issue {
	a.t.Helper()
	got := readIssue(a.t, a.harness, key)
	if got == nil {
		a.t.Fatalf("%s is not recorded", key)
	}
	return *got
}

func (a *adoptionHarness) count(query string, args ...any) int {
	a.t.Helper()
	var n int
	if err := a.store.Pool().QueryRow(a.t.Context(), query, args...).Scan(&n); err != nil {
		a.t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func (a *adoptionHarness) assertJoinedAndPlanning(key string, generation uint64) {
	a.t.Helper()
	got := a.record(key)
	if got.Tree != adoptionTree || got.Phase != phase.Planning || got.Generation != generation {
		a.t.Fatalf("%s = %+v, want planning in %s at generation %d", key, got, adoptionTree, generation)
	}
	if n := a.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'planner' and payload->>'tree' = $2 and (payload->>'generation')::bigint = $3
		and coalesce(payload->>'task', '') <> ''`, key, adoptionTree, int64(generation)); n != 1 {
		a.t.Fatalf("%s has %d planner starts queued, want one", key, n)
	}
	if n := a.count(`select count(*) from slots where issue = $1`, key); n != 1 {
		a.t.Fatalf("%s has %d slots, want one", key, n)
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

func (a *adoptionHarness) seedParkedMember(tree, key, status string, at phase.Phase) {
	a.t.Helper()
	linger := time.Now().Add(-time.Hour)
	a.recordIssue(record.Issue{Key: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
		Project: testDispatchProject, Title: tree, Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog",
		HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &linger})
	a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
		Project: testDispatchProject, Title: key, Parent: record.ParentOf(tree), Phase: at, Generation: 1,
		Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1})
	a.shows(key, status, tree, 1, false)
}

func TestACommittedMoveKeepsTheRecordedMembersPlan(t *testing.T) {
	a := newAdoptionHarness(t, 2)
	const parked, member = "LEGION-700", "LEGION-701"
	const doc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d03"
	// The plan is written before the member is seeded at planning, so that planning stands on its
	// one task a and the seed writes no plan of the default steps beside it.
	a.seedParkedMember(parked, member, "in_progress", phase.Admitted)
	former, err := claim.NewToken(testProject, parked, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: member, Generation: 1, Version: 1, ArtifactID: doc, Source: record.PlanSourceOwner, GivenBy: former, GivenAt: time.Now()}
		task := record.PlanTask{Issue: member, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Original plan.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: member, Generation: 1, Task: "a", Position: 1, Role: "planner", Type: "planning", Agent: "planner"},
			{Issue: member, Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: member, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"},
		}
		return a.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("seed the original plan: %v", err)
	}
	planning := a.record(member)
	planning.Phase = phase.Planning
	a.recordIssue(planning)
	before := a.planAt(member, 1)
	if before == nil || len(before.Tasks) != 1 || before.Tasks[0].Task != "a" || before.Tasks[0].State != record.TaskRunning {
		t.Fatalf("the plan of %s at planning = %+v, want its one task a running", member, before)
	}
	original := taskBlock("a", "planner implementer reviewer")
	original.Text = "Original plan."
	a.statuses.documents = map[string]string{doc: member}
	a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 2}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(doc, 1, original)
	a.statuses.givePlan(doc, 2, taskBlock("a", "planner implementer reviewer"))
	a.shows(member, "in_progress", adoptionTree, 2, false)
	refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 2), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	if got := a.planAt(member, 0); got != nil {
		t.Fatalf("the prospective architect left a replacement plan: %+v", got)
	}

	a.observe(intake.DispatchIssue{Key: member, Seq: 2, Status: "in_progress", Parent: adoptionTree, ParentChanged: true})
	if got := a.record(member); got.Tree != adoptionTree || got.Generation != 1 || got.Status != "backlog" || got.DispatchStatus != "in_progress" {
		t.Fatalf("member after its parent link = %+v; want it parked in %s at its original generation", got, adoptionTree)
	}
	if got := a.planAt(member, 1); !reflect.DeepEqual(got, before) {
		t.Fatalf("parent link changed the selected plan: before %+v, after %+v", before, got)
	}
	if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, 2); recorder.Code != http.StatusOK {
		t.Fatalf("register_plan of %s after its parent link = %d %s, want it taken", member, recorder.Code, recorder.Body)
	}
	if got := a.planAt(member, 1); got == nil || got.Version.Version != 2 || got.Version.GivenBy != a.architect.token {
		t.Fatalf("the plan of %s after the register = %+v, want version 2 given by %s", member, got, a.architect.token)
	}
}

func TestAMergedParkedMembersParentLinkKeepsItsMergeUntilASeparateTodo(t *testing.T) {
	a := newAdoptionHarness(t, 2)
	const parked, member = "LEGION-700", "LEGION-701"
	a.seedParkedMember(parked, member, "testing", phase.Verifying)
	merge := record.Merge{Repo: "acme/widgets", Number: 42, Base: "main", Head: strings.Repeat("8", 40), SHA: strings.Repeat("6", 40), MergedAt: time.Now().UTC()}
	if err := store.Transact(t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := a.records.PutMergeSnapshot(ctx, tx, member, merge); err != nil {
			return err
		}
		return a.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: member, Repo: merge.Repo, Number: merge.Number,
			Branch: claim.IssueBranch(member), Base: merge.Base, HeadSHA: merge.Head, MergeSHA: merge.SHA, MergedAt: merge.MergedAt, Failing: []string{}, Generation: 1})
	}); err != nil {
		t.Fatalf("seed the merge: %v", err)
	}
	a.observe(intake.DispatchIssue{Key: member, Seq: 2, Status: "testing", Parent: adoptionTree, ParentChanged: true})
	got := a.record(member)
	if got.Tree != adoptionTree || got.Generation != 1 || got.NextChange != 0 || got.Merge.SHA != merge.SHA {
		t.Fatalf("parent link altered the merged member's work: %+v", got)
	}
	if got.Status != "backlog" || got.DispatchStatus != "testing" {
		t.Fatalf("the moved member = %s in Legion, %s in Dispatch; want a carried pause without a Dispatch park", got.Status, got.DispatchStatus)
	}
	if n := a.count(`select count(*) from pull_requests where issue = $1 and number = $2`, member, merge.Number); n != 1 {
		t.Fatalf("%s has %d rows for its merge after the link, want 1", member, n)
	}
	a.observeTodo(member, 3)
	if got := a.record(member); got.Generation != 2 || got.NextChange != 2 || got.NextChangeFollows != merge.Number || got.NextChangeFollowsRepo != merge.Repo {
		t.Fatalf("person's todo on the moved member = %+v; want its next change based on the original merge", got)
	}
}

// seedOwnersPlanOfTaskA writes the plan the architect of tree gave key at generation: version 1 of
// doc, its one task a, a planner then an implementer, waiting. Dispatch serves that version as a
// document of key, so a register_plan of version 1 gives the plan in force again.
func (a *adoptionHarness) seedOwnersPlanOfTaskA(key, tree string, generation uint64, doc string) {
	a.t.Helper()
	giver, err := claim.NewToken(testProject, tree, claim.RoleArchitect)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := store.Transact(a.t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: doc, Source: record.PlanSourceOwner, GivenBy: giver, GivenAt: time.Now()}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Original plan.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "planner", Type: "planning", Agent: "planner"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "implementer"},
		}
		return a.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		a.t.Fatalf("seed the plan of %s at generation %d: %v", key, generation, err)
	}
	original := taskBlock("a", "planner implementer")
	original.Text = "Original plan."
	a.statuses.documents = map[string]string{doc: key}
	a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 1}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(doc, 1, original)
}

// forgetOwedMoves deletes every member move the workflow holds owed (its memberMoveOwed marks).
func (a *adoptionHarness) forgetOwedMoves() {
	a.t.Helper()
	if _, err := a.store.Pool().Exec(a.t.Context(), `delete from processed_events where source = 'member-move-owed'`); err != nil {
		a.t.Fatalf("delete the owed member moves: %v", err)
	}
}

// openRuns is the number of runs of key the store holds open.
func (a *adoptionHarness) openRuns(key string) int {
	a.t.Helper()
	var runs []record.Run
	if err := store.Transact(a.t.Context(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = a.records.OpenRuns(ctx, tx, []string{key})
		return err
	}); err != nil {
		a.t.Fatalf("read the open runs of %s: %v", key, err)
	}
	return len(runs)
}

// A person moves a member of a live tree under another live tree while a run of it is open in its
// old tree. The move is owed, and made once that run closes, here at its old owner's stop_task.
// Until then the new tree's architect's register_plan of the plan in force is refused 403
// ISSUE_OUTSIDE_TREE; after it, the same registration is taken. The control is the same flow with
// the owed mark removed: nothing decides the move again, and the registration stays refused.
func TestALiveTreesMemberAPersonMovesJoinsTheNewTreeOnceItsOpenRunCloses(t *testing.T) {
	const live, member = "LEGION-600", "LEGION-601"
	const doc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d04"
	for _, tc := range []struct {
		name   string
		forget bool
	}{
		{name: "the move is made when the run closes"},
		{name: "control: the owed mark removed", forget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoptionHarness(t, 2)
			a.recordIssue(record.Issue{Key: live, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: live,
				Project: testDispatchProject, Title: live, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				HandedOver: true, Rank: "C", LastDispatchSeq: 1})
			a.openTree(t, testDispatchProject, live)
			a.shows(live, "in_progress", "", 1, true)
			working := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: live,
				Project: testDispatchProject, Title: member, Parent: record.ParentOf(live), Phase: phase.Admitted, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1}
			a.recordIssue(working)
			a.shows(member, "in_progress", live, 1, false)
			// The plan is written before the member stands at planning, so that planning stands on
			// its one task a, whose planner's step the seed opens a run of.
			a.seedOwnersPlanOfTaskA(member, live, 1, doc)
			working.Phase = phase.Planning
			a.recordIssue(working)
			if open := a.openRuns(member); open != 1 {
				t.Fatalf("%s at planning has %d runs open, want its planner's one: the premise of this case", member, open)
			}
			owner := newLiveClaim(t, a.harness, live, claim.RoleArchitect)

			a.observe(intake.DispatchIssue{Key: member, Seq: 2, Status: "in_progress", Parent: adoptionTree, ParentChanged: true})
			if got := a.record(member); got.Tree != live {
				t.Fatalf("%s stands in the tree of %s while its planner's run is open in %s, want it there", member, got.Tree, live)
			}
			refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
			if tc.forget {
				a.forgetOwedMoves()
			}
			if stopped := stopTask(a.harness, owner.grant(t), member, "a"); stopped.Code != http.StatusOK {
				t.Fatalf("the stop_task of %s's task a by the architect of %s = %d %s, want 200", member, live, stopped.Code, stopped.Body)
			}
			if open := a.openRuns(member); open != 0 {
				t.Fatalf("%s has %d runs open after its task stopped, want none: the premise of this case", member, open)
			}
			if tc.forget {
				refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
				if got := a.record(member); got.Tree != live {
					t.Fatalf("%s with no owed move stands in the tree of %s after its run closed, want %s", member, got.Tree, live)
				}
				return
			}
			if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, 1); recorder.Code != http.StatusOK {
				t.Fatalf("register_plan of %s by the architect of %s once its run closed = %d %s, want it taken", member, adoptionTree, recorder.Code, recorder.Body)
			}
			if got := a.record(member); got.Tree != adoptionTree || got.Generation != 1 {
				t.Fatalf("%s once its run closed = %+v, want it in %s at its generation 1", member, got, adoptionTree)
			}
		})
	}
}

// A person moves a member of a closed tree whose next change is open under a live tree. The move
// is owed, and made once that change ends, here at a person's done, which ends the change. Until
// then the new tree's architect's register_plan of the plan in force is refused 403
// ISSUE_OUTSIDE_TREE; after it, the same registration is taken. The control is the same flow with
// the owed mark removed, which stays refused.
func TestAClosedTreesMemberOnItsNextChangeJoinsTheNewTreeWhenTheChangeEnds(t *testing.T) {
	const closed, member = "LEGION-700", "LEGION-701"
	const doc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d05"
	for _, tc := range []struct {
		name   string
		forget bool
	}{
		{name: "the move is made when the change ends"},
		{name: "control: the owed mark removed", forget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoptionHarness(t, 2)
			linger := time.Now().Add(-time.Hour)
			a.recordIssue(record.Issue{Key: closed, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: closed,
				Project: testDispatchProject, Title: closed, Phase: phase.Done, Generation: 3, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &linger})
			a.shows(closed, record.DoneStatus, "", 1, true)
			a.recordIssue(record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: closed,
				Project: testDispatchProject, Title: member, Parent: record.ParentOf(closed), Phase: phase.Admitted, Generation: 2,
				NextChange: 2, NextChanges: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 1})
			a.shows(member, "todo", closed, 1, false)
			a.seedOwnersPlanOfTaskA(member, closed, 2, doc)

			a.observe(intake.DispatchIssue{Key: member, Seq: 2, Status: "todo", Parent: adoptionTree, ParentChanged: true})
			if got := a.record(member); got.Tree != closed || !record.OnNextChange(got) {
				t.Fatalf("%s after its parent link = %+v, want it in %s on its next change", member, got, closed)
			}
			refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
			if tc.forget {
				a.forgetOwedMoves()
			}
			a.observe(intake.DispatchIssue{Key: member, Seq: 3, Status: record.DoneStatus, Parent: adoptionTree, StatusChanged: true})
			if got := a.record(member); record.OnNextChange(got) {
				t.Fatalf("%s after a person's done stands on change %d at generation %d, want its change ended: the premise of this case", member, got.NextChange, got.Generation)
			}
			if tc.forget {
				refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
				if got := a.record(member); got.Tree != closed {
					t.Fatalf("%s with no owed move stands in the tree of %s after its change ended, want %s", member, got.Tree, closed)
				}
				return
			}
			if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, 1); recorder.Code != http.StatusOK {
				t.Fatalf("register_plan of %s by the architect of %s once its change ended = %d %s, want it taken", member, adoptionTree, recorder.Code, recorder.Body)
			}
			if got := a.record(member); got.Tree != adoptionTree || got.Generation != 2 {
				t.Fatalf("%s once its change ended = %+v, want it in %s at its generation 2", member, got, adoptionTree)
			}
		})
	}
}
