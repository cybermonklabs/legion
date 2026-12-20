package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// assertMembersOwedAndWaiting fails unless rmRoot still owes its members their return, no member
// started since before, and each member's tree reads as waiting (workflow.Engine.TreeWaits, the
// core's treeWaits) exactly where waits is set.
func assertMembersOwedAndWaiting(t *testing.T, pool *pgxpool.Pool, admission *Admission, before map[string]any, waits bool, when string) {
	t.Helper()
	if !issue(t, pool, rmRoot).MembersOwed {
		t.Fatalf("%s %s owes its members no return, want the mark its re-admission wrote", rmRoot, when)
	}
	if got := membersStarted(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("the members %s = %#v, want them as the re-admission left them, %#v", when, got, before)
	}
	for _, key := range rmMembers {
		member := issue(t, pool, key)
		inTx(t, pool, func(tx pgx.Tx) {
			got, err := admission.engine.TreeWaits(context.Background(), tx, member)
			if err != nil {
				t.Fatalf("read whether %s's tree waits: %v", key, err)
			}
			if got != waits {
				t.Fatalf("%s's tree %s reads waiting %t, want %t", key, when, got, waits)
			}
		})
	}
}

// INFRA-6532, case 4's merge-read branch: a re-admitted root a person closes before its promotion,
// and then asks new work of, waits for the read of its earlier merge (workflow.RouteRequest,
// RequestWaits). Its members stay owed and unstarted and the root stands in no line
// (record.QueuedRoot's MergeReadWaits). The read's answer starts the root's next change, which waits
// in the line at admitted, and the promotion brings the members back.
//
// Whether the core reads the members' tree as waiting while the read stands depends on the tree's
// lifecycle: after the cleanup the lifecycle is not open under the workflow and the tree waits; a
// re-admission inside the linger leaves the lifecycle open, and record.TreeRuns then reads the tree
// as running though nothing of it runs, since the root is no queued root. That second reading is
// today's behaviour, under the owner's decision (INFRA-6532, case 4).
func TestReadmittedMembersOfAClosedRootWhoseRequestWaitsForItsMergeReadComeBackAfterTheRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cleaned bool
	}{{"inside the linger, today's behaviour", false}, {"after the cleanup", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, lines := readmittedAdmission(t, 1)
			readmittedTree(t, pool, admission, row.cleaned)
			before := membersStarted(t, pool)

			apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
				Status: "done", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			apply(t, pool, admission, "root-request", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
				Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			root := issue(t, pool, rmRoot)
			if root.Phase != phase.Done || root.Status != "todo" {
				t.Fatalf("%s after its request = %#v, want it at done with the status todo, its request waiting", rmRoot, root)
			}
			read, standing := mnwPending(t, pool, rmRoot)
			if !standing || read.Generation != root.Generation {
				t.Fatalf("%s's merge read = %+v (standing %t), want one of generation %d", rmRoot, read, standing, root.Generation)
			}
			if line := waitingLine(t, pool, testProject, nil); slices.Contains(line, rmRoot) {
				t.Fatalf("the waiting line while %s's request waits for its merge read = %v, want it in no line", rmRoot, line)
			}
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				lifecycle, found, err := treelifecycle.Read(context.Background(), tx, project, rmRoot)
				if err != nil {
					t.Fatalf("read the lifecycle of %s's tree: %v", rmRoot, err)
				}
				t.Logf("while the read stands: %s lingers %t (until %v), handed over %t, members owed %t; lifecycle found %t: %+v",
					rmRoot, root.Lingers(), root.LingerUntil, root.HandedOver, root.MembersOwed, found, lifecycle)
			})
			assertMembersOwedAndWaiting(t, pool, admission, before, row.cleaned && !root.Lingers(), "while the merge read stands")
			// What holds the members while the read stands, however the tree reads: a controller pass
			// (the admission pass, which brings an owed tree's members back where its rules say,
			// record.MembersReturnOwed) and a boot (the resume of each suspended phase worker of a running
			// tree, workflow's suspendedPhaseOwners) each start none of them.
			applyFact(t, pool, admission, "tick-while-read", intake.ControllerTick{})
			if _, err := applyRankedFact(t, context.Background(), pool, "daemon", "boot:"+testProject+":1", intake.DaemonBooted{Boot: 1},
				admission.engine, admission); err != nil {
				t.Fatalf("apply the boot while %s's merge read stands: %v", rmRoot, err)
			}
			t.Logf("admission.held while the read stands: %v", heldReasons(t, pool, admission))
			if got := membersStarted(t, pool); !reflect.DeepEqual(got, before) {
				t.Fatalf("the members after a pass and a boot while the merge read stands = %#v, want them as the re-admission left them, %#v",
					got, before)
			}

			applyFact(t, pool, admission, "root-merge-read", intake.MergeRead{Issue: rmRoot, Generation: root.Generation,
				Merge: record.Merge{Number: 31, Head: "head-31", SHA: "merge-31", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-time.Hour)}})
			if _, standing := mnwPending(t, pool, rmRoot); standing {
				t.Fatalf("%s holds its merge read after the read's answer, want none", rmRoot)
			}
			if got := issue(t, pool, rmRoot); got.Phase != phase.Admitted || !slices.Contains(waitingLine(t, pool, testProject, nil), rmRoot) {
				t.Fatalf("%s after the read's answer = %#v in line %v, want its next change at admitted waiting in the line", rmRoot, got,
					waitingLine(t, pool, testProject, nil))
			}
			assertMembersOwedAndWaiting(t, pool, admission, before, true, "after the read's answer, before the promotion")

			if row.cleaned {
				inTx(t, pool, func(tx pgx.Tx) {
					lifecycle, found, err := treelifecycle.Read(context.Background(), tx, project, rmRoot)
					if err != nil || !found {
						t.Fatalf("read the lifecycle of %s's tree: found %t, %v", rmRoot, found, err)
					}
					if err := treelifecycle.ConfirmCleanup(context.Background(), tx, project, rmRoot, lifecycle.Epoch); err != nil {
						t.Fatalf("confirm the cleanup of %s's tree: %v", rmRoot, err)
					}
				})
			}
			promoteRoot(t, pool, admission)
			assertMembersBack(t, pool, admission, lines)
		})
	}
}

// INFRA-6532, case 4's operator-hold branch: a re-admitted root whose tree's key the operator opened
// (store.Store.OpenOperatorTreeLifecycle, api's spawn of a tree architect) after its workflow tree's
// cleanup confirmed. The promotion meets the operator's lifetime (treelifecycle.ErrAuthorityHeld)
// and passes the root, which keeps its place in the line; its members stay owed and unstarted. The
// operator's close (store.Store.ReserveOperatorTreeCleanup, then the cleanup's confirmation) frees
// the tree, and the next pass promotes the root and brings the members back.
func TestReadmittedMembersOfARootOnATreeTheOperatorHoldsComeBackAfterTheOperatorsClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, lines := readmittedAdmission(t, 1)
	readmittedTree(t, pool, admission, true)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		lifecycle, found, err := treelifecycle.Read(context.Background(), tx, project, rmRoot)
		if err != nil || !found {
			t.Fatalf("read the lifecycle of %s's tree: found %t, %v", rmRoot, found, err)
		}
		if err := treelifecycle.ConfirmCleanup(context.Background(), tx, project, rmRoot, lifecycle.Epoch); err != nil {
			t.Fatalf("confirm the cleanup of %s's tree: %v", rmRoot, err)
		}
		if _, err := record.NewStore().OpenTreeLifecycle(context.Background(), tx, project, rmRoot, treelifecycle.AuthorityOperator); err != nil {
			t.Fatalf("open the operator's tree under %s: %v", rmRoot, err)
		}
	})
	before := membersStarted(t, pool)

	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "done", Title: rmActive, Rank: "A"}, admission.engine)
	if holdsSlot(t, pool, rmRoot) {
		t.Fatalf("the slots after %s's done = %#v, want %s on none while the operator holds its tree", rmActive, slots(t, pool), rmRoot)
	}
	if line := waitingLine(t, pool, testProject, nil); !slices.Contains(line, rmRoot) {
		t.Fatalf("the waiting line while the operator holds %s's tree = %v, want the root keeping its place", rmRoot, line)
	}
	assertMembersOwedAndWaiting(t, pool, admission, before, true, "while the operator holds the tree")

	inTx(t, pool, func(tx pgx.Tx) {
		reserved, err := treelifecycle.ReserveCleanup(context.Background(), tx, project, rmRoot, treelifecycle.AuthorityOperator)
		if err != nil {
			t.Fatalf("reserve the cleanup of the operator's tree %s: %v", rmRoot, err)
		}
		if err := treelifecycle.ConfirmCleanup(context.Background(), tx, project, rmRoot, reserved.Epoch); err != nil {
			t.Fatalf("confirm the cleanup of the operator's tree %s: %v", rmRoot, err)
		}
	})
	applyFact(t, pool, admission, "tick-after-operator-close", intake.ControllerTick{})
	if !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("the slots after the operator's close = %#v, want %s promoted onto the free slot", slots(t, pool), rmRoot)
	}
	assertMembersBack(t, pool, admission, lines)
}

// INFRA-6532, case 4: can a re-admitted root stand at held, carrying a run of its own (Issue.CarriesRun),
// while members of its tree are owed their return? Only a carried orphan's re-admission keeps a phase
// other than admitted (readmit, admit.go's !orphan branch releases every hold), and it moves the orphan
// alone into the tree it roots (leaveTree moves no tree; readmit writes the orphan's Tree as its own
// key): its descendants stay in the tree it left. So its mark (Issue.MembersOwed, which readmit writes
// on every re-admission) owes no member anything. Here a child stopped by its owner (a task-stopped
// hold) is handed over as a carried orphan, beside a grandchild mid-phase under it, while another tree
// holds the one slot.
func TestACarriedOrphanHeldAtItsHandOverRootsATreeWithNoMemberToOwe(t *testing.T) {
	t.Parallel()
	const grandchild = "LEGION-210"
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	until := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: apartRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "root", Tree: apartRoot, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1,
		LingerUntil: &until})
	root, child := apartRoot, apartChild
	putIssue(t, pool, record.Issue{Key: apartChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "stopped child", Tree: apartRoot, Parent: &root, Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped},
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1})
	putIssue(t, pool, record.Issue{Key: grandchild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "grandchild", Tree: apartRoot, Parent: &child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: apartChild, Tree: apartRoot, Generation: 1}); err != nil {
			t.Fatalf("record the hand-over of %s: %v", apartChild, err)
		}
	})
	seedSlotted(t, pool, apartFiller, "0")

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: apartChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "stopped child", Parent: apartRoot, Rank: "B", HandedOver: true, DaemonActor: true}, engine)

	orphan := issue(t, pool, apartChild)
	t.Logf("the handed-over %s: tree %s, generation %d, phase %s, hold %+v, members owed %t, carries a run %t",
		apartChild, orphan.Tree, orphan.Generation, orphan.Phase, orphan.Hold, orphan.MembersOwed, orphan.CarriesRun())
	if orphan.Tree != apartChild || orphan.Generation != 2 {
		t.Fatalf("handed-over %s = tree %s at generation %d, want a root of its own at generation 2: the fixture's premise",
			apartChild, orphan.Tree, orphan.Generation)
	}
	var members []string
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().TreeIssues(context.Background(), tx, apartChild)
		if err != nil {
			t.Fatalf("read the tree of %s: %v", apartChild, err)
		}
		for _, member := range issues {
			if member.Key != apartChild {
				members = append(members, member.Key)
			}
		}
	})
	if len(members) != 0 {
		t.Fatalf("the tree the orphan %s roots holds the members %v, want none: the re-admission moves the orphan alone", apartChild, members)
	}
	if got := issue(t, pool, grandchild); got.Tree != apartRoot {
		t.Fatalf("the grandchild %s after its parent's hand-over = tree %s, want it still in %s", grandchild, got.Tree, apartRoot)
	}
	if !orphan.MembersOwed || !orphan.CarriesRun() {
		t.Fatalf("the orphan %s = members owed %t, carrying a run %t (phase %s), want both: the state whose members are asked after",
			apartChild, orphan.MembersOwed, orphan.CarriesRun(), orphan.Phase)
	}
}
