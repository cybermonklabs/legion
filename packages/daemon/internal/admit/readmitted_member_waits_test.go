package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// assertMembersOwedAndWaiting fails unless rmRoot still owes its members their return, no member
// started since before, and each member's tree runs nothing yet (workflow.Engine.TreeWaits, the
// core's treeWaits): the members are owed and unstarted while the tree waits.
func assertMembersOwedAndWaiting(t *testing.T, pool *pgxpool.Pool, admission *Admission, before map[string]any, when string) {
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
			waits, err := admission.engine.TreeWaits(context.Background(), tx, member)
			if err != nil {
				t.Fatalf("read whether %s's tree waits: %v", key, err)
			}
			if !waits {
				t.Fatalf("%s's tree %s runs, want it waiting: nothing of the tree runs before the promotion", key, when)
			}
		})
	}
}

// INFRA-6532, case 4's merge-read branch: a re-admitted root a person closes before its promotion,
// and then asks new work of, waits for the read of its earlier merge (workflow.RouteRequest,
// RequestWaits). Its members stay owed and unstarted, its tree runs nothing and the root stands in
// no line (record.QueuedRoot's MergeReadWaits). The read's answer starts the root's next change,
// which waits in the line at admitted, and the promotion brings the members back.
func TestReadmittedMembersOfAClosedRootWhoseRequestWaitsForItsMergeReadComeBackAfterTheRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, lines := readmittedAdmission(t, 1)
	readmittedTree(t, pool, admission, false)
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
	assertMembersOwedAndWaiting(t, pool, admission, before, "while the merge read stands")

	applyFact(t, pool, admission, "root-merge-read", intake.MergeRead{Issue: rmRoot, Generation: root.Generation,
		Merge: record.Merge{Number: 31, Head: "head-31", SHA: "merge-31", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-time.Hour)}})
	if _, standing := mnwPending(t, pool, rmRoot); standing {
		t.Fatalf("%s holds its merge read after the read's answer, want none", rmRoot)
	}
	if got := issue(t, pool, rmRoot); got.Phase != phase.Admitted || !slices.Contains(waitingLine(t, pool, testProject, nil), rmRoot) {
		t.Fatalf("%s after the read's answer = %#v in line %v, want its next change at admitted waiting in the line", rmRoot, got,
			waitingLine(t, pool, testProject, nil))
	}
	assertMembersOwedAndWaiting(t, pool, admission, before, "after the read's answer, before the promotion")

	promoteRoot(t, pool, admission)
	assertMembersBack(t, pool, admission, lines)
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
	assertMembersOwedAndWaiting(t, pool, admission, before, "while the operator holds the tree")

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
