package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The boot listing holds LEGION-705, an unrecorded child of a live tree's root, behind the stream
// in triage. A session's todo on it that Dispatch did not mark authorized arrives before the
// release: it starts nothing and is told once, and the held summary it refreshes keeps who wrote
// that todo, so the release drops it by the same rule (intake.DispatchIssue.UnprovenChildTodo) and
// tells nobody again.
//
// The fault it catches: a refreshed summary that names no author of its status, which the release
// takes as no session's todo and records the child under its parent's live tree.
func TestAHeldSummaryKeepsTheAuthorOfAnUnprovenTodo(t *testing.T) {
	t.Parallel()
	const child = "LEGION-705"
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
	parent := mnwRoot
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: child, ResolvedRepo: "acme/widgets", Title: child, Status: "triage", Parent: &parent, Rank: "B", LastSeq: 2},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatalf("premise: Held() = false after a listing of %s behind the stream, want it held", child)
	}

	apply(t, pool, admission, "unproven-todo", intake.DispatchIssue{Key: child, Seq: 3, Type: "issue.updated", Status: "todo", Title: child,
		Parent: mnwRoot, Rank: "B", ResolvedRepo: "acme/widgets", ActorSession: "ses-architect", StatusChanged: true}, admission.engine)
	if got := maybeIssue(t, pool, child); got != nil {
		t.Fatalf("%s = %#v after its unproven todo, want it unrecorded", child, got)
	}

	if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10},
		admission.engine, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if admission.Held() {
		t.Fatalf("premise: Held() = true after the consumer reached the listing's position, want the hold released")
	}
	if got := maybeIssue(t, pool, child); got != nil {
		t.Fatalf("released %s = %#v, want it unrecorded: the held summary is a session's todo that Dispatch did not authorize", child, got)
	}
	architect, controller := unprovenTold(t, pool)
	if len(architect[mnwRoot]) != 1 || len(architect) != 1 || len(controller) != 0 {
		t.Fatalf("the notices of %s's todo = %q to architects and %q to the controller, want the event's one notice on %s", child, architect, controller, mnwRoot)
	}
}

// A newer event for a held child may create no record yet. The summary used on release must still
// identify a controller as a controller and a person who used a bearer as that person.
func TestAHeldChildSummaryKeepsTheStatusWritersIdentity(t *testing.T) {
	t.Parallel()
	const child, parent = "LEGION-705", "LEGION-706"
	for _, tc := range []struct {
		name   string
		role   claim.Role
		person string
		daemon bool
	}{
		{name: "controller", role: claim.RoleController},
		{name: "person", role: record.RequesterPerson, person: "operator"},
		{name: "daemon", role: record.RequesterPerson, daemon: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: child, Parent: new(string(parent)), Status: "triage", LastSeq: 2},
			}, 10, 1, false)
			fact := intake.DispatchIssue{Key: child, Parent: parent, Seq: 3, Type: "issue.updated", Status: "todo", StatusChanged: true,
				PersonActor: tc.person, PersonScoped: tc.person != "", DaemonActor: tc.daemon, StatusRights: true}
			if !tc.daemon {
				fact.ActorSession = "ses-" + tc.name
			}
			if tc.role == claim.RoleController {
				fact.Requester = tc.role
			}
			applyUnsettled(t, pool, "dispatch", "held-todo", fact, admission.engine, admission)
			if record := maybeIssue(t, pool, child); record != nil {
				t.Fatalf("premise: %s was recorded under an unrecorded parent", child)
			}
			summary := admission.pending[child].summary
			if !summary.StatusSourced || summary.StatusSourceSeq != fact.Seq {
				t.Fatalf("premise: held summary did not take the new todo at sequence %d", fact.Seq)
			}
			request := workflow.RequestOf(summary)
			if request.Requester != tc.role || request.Person != tc.person || summary.DaemonActor != tc.daemon {
				t.Fatalf("held summary's writer: requester=%s person=%q daemon=%t; want requester=%s person=%q daemon=%t",
					request.Requester, request.Person, summary.DaemonActor, tc.role, tc.person, tc.daemon)
			}
		})
	}
}

// An edit that leaves a held child's todo unchanged must not erase the source of that
// todo. The parent is still unrecorded when the edit applies, but release records it
// before deciding what to do with the refreshed child.
func TestAHeldChildTodoRemainsUnprovenAfterAnAuthorlessTitleEdit(t *testing.T) {
	t.Parallel()
	const child, parent = "LEGION-705", "LEGION-706"
	const session = "ses-architect"
	const target = 10
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
	root := mnwRoot
	listed := []intake.DispatchIssue{
		intake.ListedIssue(dispatch.IssueSummary{Key: child, Parent: new(string(parent)), Title: child, Status: "todo", Rank: "C", ResolvedRepo: "acme/widgets", LastSeq: 2}),
		intake.ListedIssue(dispatch.IssueSummary{Key: parent, Parent: &root, Title: parent, Status: "todo", Rank: "B", ResolvedRepo: "acme/widgets", LastSeq: 2}),
	}
	listed[0].TakeStatusSource(intake.StatusChange{Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "session", ID: session}})
	listed[1].TakeStatusSource(intake.StatusChange{Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "user", ID: "operator"}})
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, listed, target, intake.DispatchConsumerPosition{AckFloorStream: 1}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile the prepared boot listing: %v", err)
	}
	if !admission.Held() {
		t.Fatal("premise: the boot did not hold the listing behind the stream")
	}

	// The edit is authorless; its prepared view carries the status author read from the log.
	edit := intake.ObservedIssue(dispatch.Issue{Key: child, Parent: new(string(parent)), Title: "renamed",
		Status: "todo", Rank: "C", ResolvedRepo: "acme/widgets", LastSeq: 3})
	delivered := edit
	delivered.Observed, delivered.Type, delivered.PersonActor = false, "issue.updated", "title-editor"
	edit.Delivered = &delivered
	edit.TakeStatusSource(intake.StatusChange{Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "session", ID: session}})
	mirror := blockers.NewMirror(record.NewStore(), testProject)
	applyWith(t, pool, "held-child-title-edit", edit, mirror, admission)
	for _, key := range []string{parent, child} {
		if got := maybeIssue(t, pool, key); got != nil {
			t.Fatalf("premise: %s was recorded before release: %+v", key, got)
		}
	}

	applyWith(t, pool, "position-reached", intake.DispatchConsumerPosition{AckFloorStream: target}, mirror, admission)
	if admission.Held() {
		t.Fatal("the listing is still held after the consumer reached its target")
	}
	if got := maybeIssue(t, pool, parent); got == nil || got.Tree != mnwRoot {
		t.Fatalf("released parent %s = %+v, want a record in live tree %s", parent, got, mnwRoot)
	}
	if got := maybeIssue(t, pool, child); got != nil {
		t.Fatalf("release recorded %s in %s after an authorless title edit erased its unproven todo source; want it unrecorded", child, got.Tree)
	}
	architect, controller := unprovenTold(t, pool)
	notices := architect[parent]
	if len(architect) != 1 || len(notices) != 1 || len(controller) != 0 ||
		!strings.Contains(notices[0], child) || !strings.Contains(notices[0], session) || !strings.Contains(notices[0], "Dispatch sequence 2") {
		t.Fatalf("release notices: architect %q, controller %q; want one on %s about %s's unproven todo at sequence 2 by %s",
			architect, controller, parent, child, session)
	}
}
