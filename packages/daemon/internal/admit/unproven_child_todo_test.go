package admit

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A session's edit of a child whose Dispatch status is todo changes no status, so it is no unproven
// todo, whatever Dispatch marks: the links it names apply, and the request that waits for the
// child's merge read hears it and asks one more read of the links (D17), as any newer event of the
// issue does. The control is the gate that read every event of a session on a todo child as an
// unproven todo and returned before either.
func TestASessionsLinkEditOfATodoChildIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	mnwClosedChild(t, pool, false)
	todo := intake.DispatchIssue{Key: mnwChild, Seq: mnwSeq + 1, Type: "issue.updated", Status: "todo", Title: mnwChild, Parent: mnwRoot,
		Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets", ActorSession: controllerStatusActor.ID, Requester: claim.RoleController,
		StatusRights: true, StatusChanged: true}
	apply(t, pool, admission, "child-todo", todo, admission.engine)
	asked, standing := mnwPending(t, pool, mnwChild)
	if !standing {
		t.Fatalf("%s holds no merge read after the controller's todo: the premise of this case", mnwChild)
	}

	edit := todo
	edit.Seq, edit.ActorSession, edit.Requester, edit.StatusRights, edit.StatusChanged = mnwSeq+2, "ses-elsewhere", "", false, false
	edit.Links, edit.LinksKnown = []intake.PullRequestLink{{Repo: "acme/widgets", Number: 12}}, true
	apply(t, pool, admission, "child-link-edit", edit, admission.engine)

	var links []record.PullRequestLink
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if links, err = record.NewStore().PullRequestLinksOf(context.Background(), tx, mnwChild); err != nil {
			t.Fatalf("read the links of %s: %v", mnwChild, err)
		}
	})
	if !slices.ContainsFunc(links, func(link record.PullRequestLink) bool { return link.Repo == "acme/widgets" && link.Number == 12 }) {
		t.Fatalf("the links of %s after the session's edit = %+v, want acme/widgets#12, the link it names", mnwChild, links)
	}
	if read, standing := mnwPending(t, pool, mnwChild); !standing || read.Progress.Refreshes != asked.Progress.Refreshes+1 {
		t.Fatalf("%s's merge read after the edit = %+v (standing %t), want it standing and asked once more to read the links than the %d before",
			mnwChild, read.Progress, standing, asked.Progress.Refreshes)
	}
}

// unprovenTold is each notice of a todo that started nothing (child-release-stalled), by the issue
// its row stands on, for the architect and for the controller apart.
func unprovenTold(t *testing.T, pool *pgxpool.Pool) (architect, controller map[string][]string) {
	t.Helper()
	architect, controller = map[string][]string{}, map[string][]string{}
	for _, got := range effects(t, pool) {
		switch notice := got.payload.(type) {
		case record.Notice:
			if notice.Kind == "child-release-stalled" && notice.Role == claim.RoleArchitect {
				architect[got.issue] = append(architect[got.issue], notice.Reason)
			}
		case record.ControllerNotice:
			if notice.Kind == "child-release-stalled" {
				controller[got.issue] = append(controller[got.issue], notice.Reason)
			}
		}
	}
	return architect, controller
}

// reconcileListed applies facts, a listing as the boot's preparation leaves it, through Reconcile at
// target once the consumer has caught up with it, so no summary is held behind the stream.
func reconcileListed(t *testing.T, pool *pgxpool.Pool, admission *Admission, target int64, facts ...intake.DispatchIssue) {
	t.Helper()
	position := intake.DispatchConsumerPosition{AckFloorStream: target, Idle: true}
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "reconcile the boot listing", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, facts, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	drainRank(t, pool, admission)
}

// A session's todo that Dispatch did not mark authorized starts no child. The child's
// managing architect hears it once. When no live architect manages the child, neither
// an architect nor the controller is notified. A listing of the same write does not
// repeat the notice.
func TestAnUnprovenChildTodoIsToldOnce(t *testing.T) {
	t.Parallel()
	const session = "ses-architect"
	unproven := func(key, parent string, seq int64, handed bool) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: "todo", Title: key, Parent: parent, Rank: "B",
			HandedOver: handed, ResolvedRepo: "acme/widgets", ActorSession: session, StatusChanged: true}
	}
	listed := func(key, parent string, seq, source int64, handed bool) intake.DispatchIssue {
		fact := unproven(key, parent, seq, handed)
		fact.Type, fact.StatusChanged = "", false
		return sourcedAt(fact, source)
	}
	toldOnce := func(t *testing.T, told map[string][]string, on, child string) {
		t.Helper()
		if len(told[on]) != 1 || !strings.Contains(told[on][0], child) || !strings.Contains(told[on][0], session) {
			t.Fatalf("the notices on %s of a todo that started nothing = %q, want one naming %s and the session %s", on, told[on], child, session)
		}
	}

	t.Run("a recorded child, told to its parent's architect, and again by no listing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		apply(t, pool, admission, "unproven-todo", unproven(mnwChild, mnwRoot, mnwSeq+1, true), admission.engine)
		if got := issue(t, pool, mnwChild); got.Status != record.DoneStatus || got.Generation != 1 {
			t.Fatalf("%s after the unproven todo = %#v, want it closed at generation 1: the todo starts nothing", mnwChild, got)
		}
		if _, standing := mnwPending(t, pool, mnwChild); standing {
			t.Fatalf("%s holds a merge read after the unproven todo, want none: the todo asks nothing", mnwChild)
		}
		architect, _ := unprovenTold(t, pool)
		toldOnce(t, architect, mnwRoot, mnwChild)

		reconcileListed(t, pool, admission, mnwSeq+2, listed(mnwChild, mnwRoot, mnwSeq+2, mnwSeq+1, true))
		if again, controller := unprovenTold(t, pool); len(again[mnwRoot]) != 1 || len(controller) != 0 {
			t.Fatalf("the notices after the listing = %q to the architect and %q to the controller, want the one notice of the event alone", again, controller)
		}
	})

	t.Run("an unrecorded child under a live tree, told to its parent's architect, at its event or at a boot alone", func(t *testing.T) {
		const parent, unrecorded = "LEGION-704", "LEGION-705"
		for _, byEvent := range []bool{true, false} {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
			putIssue(t, pool, mnwIssue(parent, mnwRoot, new(mnwRoot), phase.Implementing, "in_progress", 1))
			if byEvent {
				apply(t, pool, admission, "unproven-todo", unproven(unrecorded, parent, 3, false), admission.engine)
			}
			reconcileListed(t, pool, admission, 4, listed(unrecorded, parent, 4, 3, false))
			reconcileListed(t, pool, admission, 4, listed(unrecorded, parent, 4, 3, false))
			if got := maybeIssue(t, pool, unrecorded); got != nil {
				t.Fatalf("%s = %#v after its unproven todo, want it unrecorded", unrecorded, got)
			}
			architect, controller := unprovenTold(t, pool)
			toldOnce(t, architect, parent, unrecorded)
			if len(architect) != 1 || len(controller) != 0 {
				t.Fatalf("notices apart from the one for %s's architect: architects %q, controller %q", parent, architect, controller)
			}
		}
	})

	t.Run("a child handed over under no live tree, no relay to the controller", func(t *testing.T) {
		const orphan, parent = "LEGION-706", "LEGION-999"
		pool := migratedPool(t)
		admission := quiet(t, 4)
		apply(t, pool, admission, "unproven-todo", unproven(orphan, parent, 3, true), admission.engine)
		if got := maybeIssue(t, pool, orphan); got != nil {
			t.Fatalf("%s = %#v after its unproven todo, want it admitted as no root", orphan, got)
		}
		if architect, controller := unprovenTold(t, pool); len(architect) != 0 || len(controller) != 0 {
			t.Fatalf("an unowned child's stalled release sent notices to architects %q or to the controller %q, want neither", architect, controller)
		}
	})

	t.Run("a person's subtask outside Legion, told to nobody", func(t *testing.T) {
		const subtask, parent = "LEGION-707", "LEGION-998"
		pool := migratedPool(t)
		admission := quiet(t, 4)
		apply(t, pool, admission, "unproven-todo", unproven(subtask, parent, 3, false), admission.engine)
		if architect, controller := unprovenTold(t, pool); len(architect) != 0 || len(controller) != 0 {
			t.Fatalf("the notices of %s's todo = %q to architects and %q to the controller, want none: it is not Legion's", subtask, architect, controller)
		}
	})
}
