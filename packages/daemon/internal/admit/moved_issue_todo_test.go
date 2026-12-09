package admit

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type movedRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	engine    *workflow.Engine
	seq       map[string]int64
}

func newMovedRig(t *testing.T, gate config.DesignGate, cap int) *movedRig {
	t.Helper()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: gate.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, log)
	admission := New(record.NewStore(), engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return &movedRig{t: t, pool: pool, admission: admission, engine: engine, seq: map[string]int64{}}
}

func (r *movedRig) put(issue record.Issue) {
	r.t.Helper()
	putIssue(r.t, r.pool, issue)
	r.seq[issue.Key] = max(r.seq[issue.Key], issue.LastDispatchSeq)
}

func (r *movedRig) person(key, status, parent string, label bool, ancestry ...string) {
	r.t.Helper()
	r.seq[key]++
	apply(r.t, r.pool, r.admission, fmt.Sprintf("%s-%s-%d", key, status, r.seq[key]), intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets",
		Seq: r.seq[key], Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: "B", HandedOver: label, Ancestry: ancestry, PersonActor: "operator"}, r.engine)
}
func (r *movedRig) parked(key, parent string, ancestry ...string) {
	r.t.Helper()
	r.person(key, "backlog", parent, true, ancestry...)
	r.person(key, "backlog", parent, false, ancestry...)
}
func (r *movedRig) back(key, parent string, ancestry ...string) {
	r.t.Helper()
	r.person(key, "backlog", parent, true, ancestry...)
	r.person(key, "todo", parent, true, ancestry...)
}
func (r *movedRig) tick(id string) {
	r.t.Helper()
	applyFact(r.t, r.pool, r.admission, id, intake.ControllerTick{})
}
func (r *movedRig) holdsSlot(key string) bool {
	r.t.Helper()
	for _, slot := range slots(r.t, r.pool) {
		if slot.Issue == key {
			return true
		}
	}
	return false
}
func (r *movedRig) pullRequest(key string, number int) {
	r.t.Helper()
	seedPullRequest(r.t, r.pool, key, number, record.PullRequestOpen)
}
func (r *movedRig) merge(key string, number int) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.pool, "github", fmt.Sprintf("merged-%d", number), intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key}, r.engine, r.admission)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("merge = %+v,%v", result.Refusal, err)
	}
}
func (r *movedRig) mergingRoot(key string) {
	r.t.Helper()
	r.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "root", Tree: key,
		Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "A", HandedOver: true, LastDispatchSeq: 2})
	seedLifecycle(r.t, r.pool, key)
	r.pullRequest(key, 1)
}

// closedAtMerge applies the merge of root's pull request #1, which takes root to verifying (B7),
// and the read of its checks once its production check recorded its pass, whose close lingers
// root's tree, as nothing beneath root is in the workflow: root done, lingering an hour from the
// rig's clock (LingerUntil).
func (r *movedRig) closedAtMerge(root string) {
	r.t.Helper()
	r.merge(root, 1)
	if got := issue(r.t, r.pool, root); got.Phase != phase.Verifying {
		r.t.Fatalf("%s after its merge = %+v, want it verifying", root, got)
	}
	readChecksPass(r.t, r.pool, r.engine, r.admission, root, 1)
	until := fixedNow.Add(time.Hour)
	if got := issue(r.t, r.pool, root); got.Phase != phase.Done || got.Status != "done" || got.LingerUntil == nil || !got.LingerUntil.Equal(until) {
		r.t.Fatalf("closed root = %+v, want lingering until %s", got, until)
	}
}
func child(key, tree, parent string, at phase.Phase, hold *record.Hold, status string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: key, Tree: tree,
		Parent: record.ParentOf(parent), Phase: at, Hold: hold, Generation: 1, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1}
}

func TestAPersonsTodoBringsAMovedIssueBackInEachPlace(t *testing.T) {
	t.Parallel()
	t.Run("root: label alone, then todo", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		seedSlotted(t, r.pool, "LEGION-1", "A")
		r.seq["LEGION-1"] = 1
		r.parked("LEGION-1", "")
		r.person("LEGION-1", "backlog", "", true)
		if got := issue(t, r.pool, "LEGION-1"); got.Generation != 1 || r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 0 {
			t.Fatalf("label alone admitted root: %+v", got)
		}
		r.person("LEGION-1", "todo", "", true)
		if got := issue(t, r.pool, "LEGION-1"); got.Generation != 2 || !r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 1 {
			t.Fatalf("todo did not readmit root once: %+v", got)
		}
	})
	t.Run("label removed while root runs", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		seedSlotted(t, r.pool, "LEGION-1", "A")
		r.seq["LEGION-1"] = 1
		r.person("LEGION-1", "in_progress", "", false)
		if !r.holdsSlot("LEGION-1") {
			t.Fatal("label removal released a running root")
		}
		r.person("LEGION-1", "backlog", "", false)
		r.person("LEGION-1", "todo", "", true)
		if got := issue(t, r.pool, "LEGION-1"); got.Generation != 2 || !r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 1 {
			t.Fatalf("root = %+v", got)
		}
	})
	t.Run("child under parent at work", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Implementing, nil, "in_progress"))
		r.parked("LEGION-2", "LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		r.tick("tick")
		if got := issue(t, r.pool, "LEGION-2"); got.Tree != "LEGION-1" || got.Generation != 2 || got.Phase != phase.Planning {
			t.Fatalf("child = %+v", got)
		}
	})
	for _, tc := range []struct {
		name string
		at   phase.Phase
		hold *record.Hold
	}{
		{"parent in retro", phase.Retro, nil},
		{"parent held from merging", phase.Held, &record.Hold{From: phase.Merging}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMovedRig(t, config.DesignGateRootIssues, 3)
			seedOpenTree(t, r.pool, "LEGION-1")
			r.put(child("LEGION-2", "LEGION-1", "LEGION-1", tc.at, tc.hold, "retro"))
			r.pullRequest("LEGION-2", 2)
			r.put(child("LEGION-3", "LEGION-1", "LEGION-2", phase.Done, nil, "backlog"))
			r.back("LEGION-3", "LEGION-2")
			r.tick("tick-held")
			if got := issue(t, r.pool, "LEGION-3"); got.Tree != "LEGION-1" || got.Phase != phase.Admitted {
				t.Fatalf("child under accepted parent = %+v", got)
			}
			if tc.at == phase.Retro {
				run := entryRun(t, r.pool, "LEGION-2", claim.RoleImplementer)
				applyFact(t, r.pool, r.admission, "retro-ended", intake.HandoffComplete{Issue: "LEGION-2", Task: run.Ref.Task().String(), Role: claim.RoleImplementer,
					Claim: run.Claim, Generation: 1, Entry: run.Entry.Entry, Commit: "head-2"})
				r.tick("tick-merging")
				parent, got := issue(t, r.pool, "LEGION-2"), issue(t, r.pool, "LEGION-3")
				if parent.Phase != phase.Merging || got.Phase != phase.Admitted {
					t.Fatalf("parent %s, child %s; want merging/admitted", parent.Phase, got.Phase)
				}
			}
			// The merge takes the parent to verifying (B7), which is past its retro and its merge, so
			// it is no longer accepted (record.Accepted): the child is not held at admitted beneath
			// it, and the parent's close waits for it (record.OpenBeneath).
			r.merge("LEGION-2", 2)
			if got := issue(t, r.pool, "LEGION-2"); got.Phase != phase.Verifying {
				t.Fatalf("merged parent = %+v, want it verifying", got)
			}
			r.tick("tick-after-merge")
			if got := issue(t, r.pool, "LEGION-3"); got.Phase == phase.Admitted || got.Phase == phase.Done {
				t.Fatalf("child did not start after parent merge: %+v", got)
			}
			if got := issue(t, r.pool, "LEGION-2"); got.Phase != phase.Verifying {
				t.Fatalf("parent with its child running = %+v, want it still verifying", got)
			}
		})
	}
	t.Run("parent held before retro for children", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 3)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}, "retro"))
		// A parent held before its retro with no issue beneath it in the workflow has its retro
		// started by the next admission pass (workflow's StartHeldRetro, admit's childrenWaits), so
		// LEGION-4, a child still to run beneath it, keeps the hold standing while LEGION-3 comes back.
		r.put(child("LEGION-4", "LEGION-1", "LEGION-2", phase.Admitted, nil, "todo"))
		r.put(child("LEGION-3", "LEGION-1", "LEGION-2", phase.Done, nil, "backlog"))
		r.back("LEGION-3", "LEGION-2")
		r.tick("tick")
		if got := issue(t, r.pool, "LEGION-2"); !record.HeldForChildren(got) {
			t.Fatalf("parent = %+v, want it still held before its retro for its children: this case proves nothing", got)
		}
		if got := issue(t, r.pool, "LEGION-3"); got.Tree != "LEGION-1" || got.Phase != phase.Planning {
			t.Fatalf("child under parent waiting for it = %+v", got)
		}
	})
	t.Run("child of lingering tree becomes its own root", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.mergingRoot("LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Done, nil, "backlog"))
		r.closedAtMerge("LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		if got := issue(t, r.pool, "LEGION-2"); got.Tree != "LEGION-2" || got.Generation != 2 || !r.holdsSlot("LEGION-2") {
			t.Fatalf("orphan = %+v", got)
		}
	})
	t.Run("orphan passes over only its earlier owner's plan", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.mergingRoot("LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Done, nil, "backlog"))
		inTx(t, r.pool, func(tx pgx.Tx) {
			records := record.NewStore()
			if err := records.DeletePlan(t.Context(), tx, "LEGION-2", 1); err != nil {
				t.Fatal(err)
			}
			v := record.PlanVersion{Issue: "LEGION-2", Generation: 1, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner, GivenBy: architectClaim(t, "LEGION-1"), GivenAt: fixedNow.Add(-time.Hour)}
			task := record.PlanTask{Issue: "LEGION-2", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Test it.", State: record.TaskLeft}
			steps := []record.PlanStep{{Issue: "LEGION-2", Generation: 1, Task: "a", Position: 1, Role: "tester", Type: plan.TypeTesting, Agent: "tester"}}
			if err := records.PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps); err != nil {
				t.Fatal(err)
			}
		})
		r.closedAtMerge("LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		applyFact(t, r.pool, r.admission, "orphan-gate", intake.GateRegistered{Issue: "LEGION-2", ArtifactID: "artifact-2", Version: 1, ApprovedVersion: 1, ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})
		assertTakesDefaultSteps(t, r.pool, "LEGION-2", 2)
		if notices := gateNotices(t, r.pool, "LEGION-2", "plan-not-taken"); len(notices) != 1 {
			t.Fatalf("plan-not-taken = %+v", notices)
		}
	})
	t.Run("unrecorded child joins its live tree", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.parked("LEGION-2", "LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		r.tick("tick")
		if got := maybeIssue(t, r.pool, "LEGION-2"); got == nil || got.Tree != "LEGION-1" || got.Phase != phase.Planning {
			t.Fatalf("unrecorded child = %+v", got)
		}
	})
	t.Run("unrecorded parent leaves a labelled root waiting for its live ancestor", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		const tree, parent, key = "LEGION-168", "LEGION-169", "LEGION-214"
		seedOpenTree(t, r.pool, tree)
		r.parked(key, parent, parent, tree)
		r.back(key, parent, parent, tree)
		r.tick("tick")
		if got := maybeIssue(t, r.pool, key); got == nil || got.Tree != key || r.holdsSlot(key) || architectStarts(t, r.pool, key) != 0 {
			t.Fatalf("waiting orphan = %+v", got)
		}
		apply(t, r.pool, r.admission, "tree-done", intake.DispatchIssue{Key: tree, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: tree, Rank: "A", HandedOver: handed}, r.engine)
		if got := issue(t, r.pool, key); got.Tree != key || !r.holdsSlot(key) || architectStarts(t, r.pool, key) != 1 {
			t.Fatalf("released orphan = %+v", got)
		}
		if maybeIssue(t, r.pool, parent) != nil {
			t.Fatal("the unrecorded parent was recorded")
		}
	})
	for _, status := range []string{"icebox", "triage"} {
		t.Run("label alone leaves child at "+status, func(t *testing.T) {
			t.Parallel()
			r := newMovedRig(t, config.DesignGateRootIssues, 2)
			r.put(record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "parent", Tree: "LEGION-1", Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "A", LastDispatchSeq: 1})
			r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Admitted, nil, status))
			r.person("LEGION-2", status, "LEGION-1", false)
			r.person("LEGION-2", status, "LEGION-1", true)
			r.tick("tick")
			if got := issue(t, r.pool, "LEGION-2"); got.Status != status || got.Generation != 1 || r.holdsSlot("LEGION-2") || architectStarts(t, r.pool, "LEGION-2") != 0 {
				t.Fatalf("label changed child at %s: %+v", status, got)
			}
		})
	}
	t.Run("person labels an unrecorded triage root", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.seq["LEGION-306"] = 1
		apply(t, r.pool, r.admission, "labelled", intake.DispatchIssue{Key: "LEGION-306", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "LEGION-306", Rank: "A", HandedOver: handed, LabelSetter: "user"}, r.engine)
		queued := false
		for _, effect := range effects(t, r.pool) {
			if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == "LEGION-306" && write == record.PersonHandoverStatusWrite("todo", "triage") {
				queued = true
			}
		}
		if !queued {
			t.Fatal("the person's label queued no handover todo")
		}
		apply(t, r.pool, r.admission, "todo-written", intake.DispatchIssue{Key: "LEGION-306", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-306", Rank: "A", HandedOver: handed}, r.engine)
		if got := maybeIssue(t, r.pool, "LEGION-306"); got == nil || !r.holdsSlot("LEGION-306") {
			t.Fatalf("labelled root was not admitted: %+v", got)
		}
	})
}
