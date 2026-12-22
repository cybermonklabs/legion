package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
