package admit

import (
	"context"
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

// movedRig is one row of the roll-forward: a database, the admission and the engine of the daemon
// that takes a person's writes, under gate, with cap slots.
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
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: gate.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, log)
	admission := New(record.NewStore(), engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return &movedRig{t: t, pool: pool, admission: admission, engine: engine, seq: map[string]int64{}}
}

// put records issue, its last Dispatch sequence the rig's from then on.
func (r *movedRig) put(issue record.Issue) {
	r.t.Helper()
	putIssue(r.t, r.pool, issue)
	r.seq[issue.Key] = max(r.seq[issue.Key], issue.LastDispatchSeq)
}

// person applies a person's write of key in Dispatch: its status, under parent, the label legion on
// where label is, as the daemon's intake takes the event, with the Dispatch chain above key where
// the preparation read one (ancestry).
func (r *movedRig) person(key, status, parent string, label bool, ancestry ...string) {
	r.t.Helper()
	r.seq[key]++
	apply(r.t, r.pool, r.admission, key+"-"+status+"-"+time.Duration(r.seq[key]).String(), intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets",
		Seq: r.seq[key], Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: "B", HandedOver: label, Ancestry: ancestry}, r.engine)
}

// parked moves key to backlog and takes its label off, the two acts of the guide's rollback.
func (r *movedRig) parked(key, parent string, ancestry ...string) {
	r.t.Helper()
	r.person(key, "backlog", parent, true, ancestry...)
	r.person(key, "backlog", parent, false, ancestry...)
}

// back is the guide's one act of the roll-forward on a moved issue: the label legion set again
// first, then a person's todo.
func (r *movedRig) back(key, parent string, ancestry ...string) {
	r.t.Helper()
	r.person(key, "backlog", parent, true, ancestry...)
	r.person(key, "todo", parent, true, ancestry...)
}

func (r *movedRig) tick(id string) {
	r.t.Helper()
	applyFact(r.t, r.pool, r.admission, id, intake.ControllerTick{})
}

// holdsSlot is whether key holds an admission slot.
func (r *movedRig) holdsSlot(key string) bool {
	r.t.Helper()
	for _, slot := range slots(r.t, r.pool) {
		if slot.Issue == key {
			return true
		}
	}
	return false
}

// pullRequest records key's pull request number, open on its branch legion/<key>.
func (r *movedRig) pullRequest(key string, number int) {
	r.t.Helper()
	seedPullRequest(r.t, r.pool, key, number, record.PullRequestOpen)
}

// merge applies GitHub's merge of key's pull request number, the close the guide's outcomes wait
// for.
func (r *movedRig) merge(key string, number int) {
	r.t.Helper()
	if result, err := intake.ApplyFact(context.Background(), r.pool, "github", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("merge #%d of %s: %+v, %v", number, key, result.Refusal, err)
	}
}

// mergingRoot records key as the root of a live tree standing in merging, its pull request #1
// open.
func (r *movedRig) mergingRoot(key string) {
	r.t.Helper()
	r.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "root",
		Tree: key, Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "A", HandedOver: true, LastDispatchSeq: 2})
	seedLifecycle(r.t, r.pool, key)
	r.pullRequest(key, 1)
}

// closedAtMerge applies the merge of root's pull request #1, whose close lingers root's tree, as
// nothing beneath root is in the workflow: root done, lingering an hour from the rig's clock
// (LingerUntil).
func (r *movedRig) closedAtMerge(root string) {
	r.t.Helper()
	r.merge(root, 1)
	until := fixedNow.Add(time.Hour)
	if got := issue(r.t, r.pool, root); got.Phase != phase.Done || got.Status != "done" || got.LingerUntil == nil || !got.LingerUntil.Equal(until) {
		r.t.Fatalf("%s after its merge = %#v, want it closed and lingering until %s", root, got, until)
	}
}

// child records key beneath parent in tree, standing at at with status, at generation 1.
func child(key, tree, parent string, at phase.Phase, hold *record.Hold, status string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: key,
		Tree: tree, Parent: record.ParentOf(parent), Phase: at, Hold: hold, Generation: 1, Status: status, DispatchStatus: status, Rank: "B",
		LastDispatchSeq: 1}
}

// TestAPersonsTodoBringsAMovedIssueBackInEachPlace holds the outcome the guide names for the one act
// of the roll-forward of the release whose owner does a step of any role (docs/kubernetes.md, "Park
// each issue whose plan the release before refuses"): each moved issue, moved to backlog and its
// label taken off as the rollback's acts do, gets the label legion again first and then a person's
// todo, and the daemon's own admission decides when it runs, in each place an issue can stand. An
// issue the rollback left at icebox or at triage gets its label again with no todo and stays as it
// stood, and an unrecorded root at triage whose label is set again is taken into Legion by that
// write.
func TestAPersonsTodoBringsAMovedIssueBackInEachPlace(t *testing.T) {
	t.Parallel()

	t.Run("a root moved to backlog stands unadmitted after its label alone and runs at its next generation at the todo", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		seedSlotted(t, r.pool, "LEGION-1", "A")
		r.seq["LEGION-1"] = 1
		r.parked("LEGION-1", "")
		// The roll-forward's writes in the guide's order, each asserted as it lands: the label's write
		// sets the label on the status the root stands at, and the todo's write keeps the label as it
		// stands, so each write changes one thing.
		status, label := "backlog", false
		for _, write := range []string{"label", "todo"} {
			switch write {
			case "label":
				label = true
				r.person("LEGION-1", status, "", label)
				if got := issue(t, r.pool, "LEGION-1"); got.Generation != 1 || r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 0 {
					t.Fatalf("the root after its label alone = generation %d, %s, slot %t, %d architect starts, want it unadmitted at generation 1",
						got.Generation, got.Phase, r.holdsSlot("LEGION-1"), architectStarts(t, r.pool, "LEGION-1"))
				}
			case "todo":
				status = "todo"
				r.person("LEGION-1", status, "", label)
				if got := issue(t, r.pool, "LEGION-1"); got.Generation != 2 || !r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 1 {
					t.Fatalf("the root after its todo = generation %d, %s, slot %t, %d architect starts, want it admitted at generation 2 and running",
						got.Generation, got.Phase, r.holdsSlot("LEGION-1"), architectStarts(t, r.pool, "LEGION-1"))
				}
			}
		}
	})

	t.Run("a root whose label was taken off while it ran is admitted at its next generation at the todo with its label", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		seedSlotted(t, r.pool, "LEGION-1", "A")
		r.seq["LEGION-1"] = 1
		r.person("LEGION-1", "in_progress", "", false)
		if !r.holdsSlot("LEGION-1") {
			t.Fatal("taking the label off the running root gave its slot back, want it running on")
		}
		r.person("LEGION-1", "backlog", "", false)
		r.person("LEGION-1", "todo", "", true)
		if got := issue(t, r.pool, "LEGION-1"); got.Generation != 2 || !r.holdsSlot("LEGION-1") || architectStarts(t, r.pool, "LEGION-1") != 1 {
			t.Fatalf("the root after its todo with the label = generation %d, %s, slot %t, %d architect starts, want it admitted at generation 2 and started",
				got.Generation, got.Phase, r.holdsSlot("LEGION-1"), architectStarts(t, r.pool, "LEGION-1"))
		}
	})

	t.Run("a child under a parent at work runs again in its tree", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Implementing, nil, "in_progress"))
		r.parked("LEGION-2", "LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		r.tick("tick")
		if got := issue(t, r.pool, "LEGION-2"); got.Tree != "LEGION-1" || got.Generation != 2 || got.Phase != phase.Planning {
			t.Fatalf("the child = %#v, want it planning again in LEGION-1's tree at generation 2", got)
		}
	})

	for _, tc := range []struct {
		name string
		at   phase.Phase
		hold *record.Hold
	}{
		{"a child under a parent in retro is held at admitted and runs once that parent closes", phase.Retro, nil},
		{"a child under a parent held from merging is held at admitted and runs once that parent closes", phase.Held, &record.Hold{From: phase.Merging}},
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
				t.Fatalf("the child under an accepted parent = %#v, want it held at admitted in LEGION-1's tree", got)
			}
			// A parent in retro reaches its merge by its retro's end, its implementer's report, and
			// stands in merging, accepted still, so the child stays held until the merge.
			if tc.at == phase.Retro {
				applyFact(t, r.pool, r.admission, "retro-ended", intake.HandoffComplete{Issue: "LEGION-2", Role: claim.RoleImplementer, Generation: 1,
					Commit: "head-2"})
				r.tick("tick-merging")
				if parent, got := issue(t, r.pool, "LEGION-2"), issue(t, r.pool, "LEGION-3"); parent.Phase != phase.Merging || got.Phase != phase.Admitted {
					t.Fatalf("once the parent's retro ended = the parent in %s and the child in %s, want the parent merging and the child held at admitted",
						parent.Phase, got.Phase)
				}
			}
			r.merge("LEGION-2", 2)
			if got := issue(t, r.pool, "LEGION-2"); got.Phase != phase.Done || got.Status != "done" {
				t.Fatalf("the parent after its merge = %#v, want it closed by the merge", got)
			}
			r.tick("tick-after-close")
			if got := issue(t, r.pool, "LEGION-3"); got.Phase == phase.Admitted || got.Phase == phase.Done {
				t.Fatalf("the child once its parent closed = %#v, want it running in its tree", got)
			}
		})
	}

	t.Run("a child under a parent held before its retro for its children runs at once", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 3)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}, "retro"))
		r.put(child("LEGION-3", "LEGION-1", "LEGION-2", phase.Done, nil, "backlog"))
		r.back("LEGION-3", "LEGION-2")
		r.tick("tick")
		if got := issue(t, r.pool, "LEGION-3"); got.Tree != "LEGION-1" || got.Phase != phase.Planning {
			t.Fatalf("the child under a parent held for its children = %#v, want it planning at once in LEGION-1's tree", got)
		}
	})

	t.Run("a child of a tree whose root closed is admitted as a root of its own", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.mergingRoot("LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Done, nil, "backlog"))
		r.closedAtMerge("LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		if got := issue(t, r.pool, "LEGION-2"); got.Tree != "LEGION-2" || got.Generation != 2 || !r.holdsSlot("LEGION-2") {
			t.Fatalf("the child of the lingering tree = %#v, slot %t, want a root of its own at generation 2 holding a slot", got, r.holdsSlot("LEGION-2"))
		}
	})

	t.Run("an orphan whose plan only its old root's architect gave runs the project's default steps", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.mergingRoot("LEGION-1")
		r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Done, nil, "backlog"))
		inTx(t, r.pool, func(tx pgx.Tx) {
			version := record.PlanVersion{Issue: "LEGION-2", Generation: 1, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner,
				GivenBy: architectClaim(t, "LEGION-1"), GivenAt: fixedNow.Add(-time.Hour)}
			task := record.PlanTask{Issue: "LEGION-2", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Test it.", State: record.TaskLeft}
			steps := []record.PlanStep{{Issue: "LEGION-2", Generation: 1, Task: "a", Position: 1, Role: "tester", Type: plan.TypeTesting, Agent: "tester"}}
			if err := record.NewStore().PutPlan(context.Background(), tx, version, []record.PlanTask{task}, steps); err != nil {
				t.Fatalf("seed the plan of LEGION-2: %v", err)
			}
		})
		r.closedAtMerge("LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		// Its own architect's design is approved, which opens its gate and starts its first step.
		applyFact(t, r.pool, r.admission, "orphan-gate", intake.GateRegistered{Issue: "LEGION-2", ArtifactID: "artifact-2", Version: 1, ApprovedVersion: 1,
			ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})
		assertTakesDefaultSteps(t, r.pool, "LEGION-2", 2)
		notTaken := 0
		for _, got := range effects(t, r.pool) {
			if notice, ok := got.payload.(record.Notice); ok && got.issue == "LEGION-2" && notice.Kind == "plan-not-taken" {
				notTaken++
			}
		}
		if notTaken != 1 {
			t.Fatalf("plan-not-taken notices of LEGION-2 = %d, want one", notTaken)
		}
	})

	t.Run("a child the daemon never recorded is recorded under its tree by the todo and runs", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		seedOpenTree(t, r.pool, "LEGION-1")
		r.parked("LEGION-2", "LEGION-1")
		r.back("LEGION-2", "LEGION-1")
		r.tick("tick")
		if got := maybeIssue(t, r.pool, "LEGION-2"); got == nil || got.Tree != "LEGION-1" || got.Phase != phase.Planning {
			t.Fatalf("the unrecorded child after its todo = %#v, want it recorded in LEGION-1's tree and planning", got)
		}
	})

	t.Run("a labelled child under a parent the daemon never recorded is a root of its own that takes no slot while a live ancestor holds it", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 2)
		const tree, parent, key = "LEGION-168", "LEGION-169", "LEGION-214"
		seedOpenTree(t, r.pool, tree)
		r.parked(key, parent, parent, tree)
		r.back(key, parent, parent, tree)
		r.tick("tick")
		if got := maybeIssue(t, r.pool, key); got == nil || got.Tree != key || r.holdsSlot(key) || architectStarts(t, r.pool, key) != 0 {
			t.Fatalf("the child under an unrecorded parent = %#v, slot %t, want it recorded as a root of its own with no slot and no start while %s runs",
				got, r.holdsSlot(key), tree)
		}
		apply(t, r.pool, r.admission, "tree-done", intake.DispatchIssue{Key: tree, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done",
			Title: tree, Rank: "A", HandedOver: handed}, r.engine)
		if got := issue(t, r.pool, key); got.Tree != key || !r.holdsSlot(key) || architectStarts(t, r.pool, key) != 1 {
			t.Fatalf("the child once %s closed = %#v, slot %t, want it started as its own root", tree, got, r.holdsSlot(key))
		}
		if maybeIssue(t, r.pool, parent) != nil {
			t.Fatalf("%s was recorded, want it left unrecorded", parent)
		}
	})

	for _, status := range []string{"icebox", "triage"} {
		t.Run("a child left at "+status+" under a parent at backlog stays as it stood when its label is set again", func(t *testing.T) {
			t.Parallel()
			r := newMovedRig(t, config.DesignGateRootIssues, 2)
			r.put(record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "parent",
				Tree: "LEGION-1", Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "A", LastDispatchSeq: 1})
			r.put(child("LEGION-2", "LEGION-1", "LEGION-1", phase.Admitted, nil, status))
			r.person("LEGION-2", status, "LEGION-1", false)
			r.person("LEGION-2", status, "LEGION-1", true)
			r.tick("tick")
			if got := issue(t, r.pool, "LEGION-2"); got.Status != status || got.Generation != 1 || r.holdsSlot("LEGION-2") || architectStarts(t, r.pool, "LEGION-2") != 0 {
				t.Fatalf("the child at %s after its label = %#v, slot %t, want it as it stood", status, got, r.holdsSlot("LEGION-2"))
			}
		})
	}

	t.Run("a root the daemon never recorded at triage is taken into Legion when its label is set again", func(t *testing.T) {
		t.Parallel()
		r := newMovedRig(t, config.DesignGateRootIssues, 1)
		r.seq["LEGION-306"] = 1
		apply(t, r.pool, r.admission, "labelled", intake.DispatchIssue{Key: "LEGION-306", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "triage", Title: "LEGION-306", Rank: "A", HandedOver: handed, LabelSetter: "user"}, r.engine)
		queued := false
		for _, got := range effects(t, r.pool) {
			if write, ok := got.payload.(record.StatusWrite); ok && got.issue == "LEGION-306" && write == record.PersonHandoverStatusWrite("todo", "triage") {
				queued = true
			}
		}
		if !queued {
			t.Fatal("the label on the unrecorded root at triage queued no todo, want the person's handover queued")
		}
		apply(t, r.pool, r.admission, "todo-written", intake.DispatchIssue{Key: "LEGION-306", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
			Status: "todo", Title: "LEGION-306", Rank: "A", HandedOver: handed}, r.engine)
		if got := maybeIssue(t, r.pool, "LEGION-306"); got == nil || !r.holdsSlot("LEGION-306") {
			t.Fatalf("the root once its queued todo landed = %#v, slot %t, want it admitted", got, r.holdsSlot("LEGION-306"))
		}
	})
}
