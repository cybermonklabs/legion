package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A queued root's unchanged Dispatch chain can become adoptable when its unrecorded parent
// enters the live tree above it. That first recording must run admission in the parent's own
// transaction: removing the queued root's parent before any timed pass must leave the adoption
// in place.
func TestAFirstChildRecordingAdoptsAQueuedRootWhoseAncestryHasNotChanged(t *testing.T) {
	t.Parallel()
	const tree, child, root = "LEGION-168", "LEGION-169", "LEGION-214"
	ctx := context.Background()
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 1
	queued.Parent, queued.Ancestry = record.ParentOf(child), []string{child, tree}
	line := newAncestryLine(t, tree, queued)
	w := line.w
	w.engine, w.admission = line.engine, line.admit
	w.handlers = []intake.Handler{w.engine, w.admission}
	line.client.issues[child] = shownUnder(child, "backlog", tree, true)

	// An earlier observation already read the same chain, but recorded no child. Preparing the
	// todo must read that chain again without inventing a Reread entry for an unchanged chain.
	event := intake.DispatchIssue{Key: child, Seq: 1, Type: "issue.updated", Status: "backlog", Title: child,
		Parent: tree, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
	before, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepare the backlog event: %v", err)
	}
	if len(before.Reread) != 0 {
		t.Fatalf("backlog preparation = %#v, want no Reread for the unchanged queued-root chain", before)
	}
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-backlog", before, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the backlog event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got != nil {
		t.Fatalf("backlog event recorded %s = %#v, want it still unrecorded", child, got)
	}
	if got := readIssue(t, w.pool, root); got == nil || got.Tree != root || !slices.Equal(got.Ancestry, []string{child, tree}) {
		t.Fatalf("after the backlog event %s = %#v, want it still queued with ancestry [%s %s]", root, got, child, tree)
	}

	event.Seq, event.Status = 2, "todo"
	shown := shownUnder(child, "todo", tree, true)
	shown.LastSeq = event.Seq
	line.client.issues[child] = shown
	prepared, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepare the first todo event: %v", err)
	}
	if prepared.Parent != tree || !slices.Equal(prepared.Ancestry, []string{tree}) || len(prepared.Reread) != 0 {
		t.Fatalf("todo preparation = %#v, want the same parent and ancestry with no Reread", prepared)
	}
	// No owed-pass timer or rank reader runs: only this fact can adopt the queued root.
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-todo", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the first todo event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got == nil || got.Tree != tree || intake.ParentKey(got.Parent) != tree || got.LastDispatchSeq != event.Seq {
		t.Fatalf("after its first todo event %s = %#v, want it recorded under %s at sequence %d", child, got, tree, event.Seq)
	}
	adopted := readIssue(t, w.pool, root)
	if adopted == nil || adopted.Tree != tree {
		t.Fatalf("after %s's todo event %s = %#v, want it adopted into %s by that event's own transaction", child, root, adopted, tree)
	}
	if _, _, last := w.admission.OwedPasses(); last.Began.IsZero() || last.Owed || last.Fact != "intake.DispatchIssue" {
		t.Fatalf("last admission pass = %+v, want the first child's own Dispatch issue pass", last)
	}

	removed := workflow.RecordedFact(*adopted)
	removed.Seq, removed.Type, removed.Parent = 3, "issue.updated", ""
	prepared, err = w.prepareRepository(ctx, removed)
	if err != nil {
		t.Fatalf("prepare the queued root's parent removal: %v", err)
	}
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-parent-removed", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the queued root's parent removal = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, root); got == nil || got.Tree != tree || got.Parent != nil || got.LastDispatchSeq != removed.Seq {
		t.Fatalf("after its parent was removed %s = %#v, want it still in %s with no parent at sequence %d", root, got, tree, removed.Seq)
	}
}

func TestAuthorizedDetachOfATodoChildAdmitsItAsRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, person, session string }{
		{"person", "alice", ""},
		{"controller", "", "session-controller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tree, child = "LEGION-168", "LEGION-169"
			member := recordedOn(child, tree, "todo")
			member.Phase, member.DispatchStatus, member.LastDispatchSeq = phase.Admitted, "todo", 1
			member.Parent = record.ParentOf(tree)
			line := newAncestryLine(t, tree, member)
			if tc.session != "" {
				if _, err := line.w.pool.Exec(t.Context(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at) values ('legion', 'x', 1, $1, 'x', now())`, tc.session); err != nil {
					t.Fatal(err)
				}
			}
			fact := workflow.RecordedFact(member)
			fact.Seq, fact.Type, fact.Parent = 2, "issue.updated", ""
			fact.PersonActor, fact.ActorSession = tc.person, tc.session
			if _, err := intake.ApplyFact(t.Context(), line.w.pool, "dispatch", "authorized-detach", fact, line.engine, line.admit); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, line.w.pool, child); got == nil || got.Tree != child || got.Parent != nil {
				t.Fatalf("detached child = %+v, want its own tree and no parent", got)
			}
		})
	}
}

// childRecordingPassReads counts admission's whole-project reads through the real store, as
// admit's passReads does. The daemon's preparation and workflow keep their ordinary key reads.
type childRecordingPassReads struct {
	record.Store
	live int
}

func (s *childRecordingPassReads) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	s.live++
	return s.Store.LiveIssues(ctx, tx, project)
}

// A todo event that only changes an already-recorded child's status changes no parent or tree.
// Its observation is recorded but still owes its admission pass without reading the project.
func TestARecordedChildsStatusOnlyTodoStillOwesItsPass(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-168", "LEGION-169"
	ctx := context.Background()
	existing := recordedOn(child, tree, "in_progress")
	existing.Parent, existing.DispatchStatus, existing.LastDispatchSeq = record.ParentOf(tree), "in_progress", 1
	line := newAncestryLine(t, tree, existing)
	reads := &childRecordingPassReads{Store: line.records}
	w := line.w
	w.engine = line.engine
	w.admission = admit.New(reads, w.engine, 2, "LEGION", w.log)
	w.handlers = []intake.Handler{w.engine, w.admission}
	event := workflow.RecordedFact(existing)
	event.Seq, event.Type, event.Status = 2, "issue.updated", "todo"
	prepared, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepare the status-only todo event: %v", err)
	}
	if prepared.Parent != tree || len(prepared.Reread) != 0 {
		t.Fatalf("status-only preparation = %#v, want the parent unchanged with no Reread", prepared)
	}

	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "recorded-child-status-only", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the status-only todo event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got == nil || got.Tree != tree || intake.ParentKey(got.Parent) != tree || got.Status != "todo" || got.LastDispatchSeq != event.Seq || got.Generation != existing.Generation+1 {
		t.Fatalf("after the status-only event %s = %#v, want it re-entered at todo in %s with the same parent at sequence %d", child, got, tree, event.Seq)
	}
	if owed, paid, last := w.admission.OwedPasses(); reads.live != 0 || owed != 1 || paid != 0 || !last.Began.IsZero() {
		t.Fatalf("status-only event read the project %d times, owed %d passes and paid %d, last pass = %+v; want no read, one owed and no pass run", reads.live, owed, paid, last)
	}
}

func TestPartialIssueEventDoesNotUnlinkRecordedChild(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-168", "LEGION-169"
	member := recordedOn(child, tree, "todo")
	member.Phase, member.DispatchStatus, member.LastDispatchSeq = phase.Admitted, "todo", 1
	member.Parent = record.ParentOf(tree)
	line := newAncestryLine(t, tree, member)
	raw := []byte(`{"id":10,"seq":2,"issue_key":"LEGION-169","type":"issue.updated","notify":true,"actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"todo","title":"renamed","rank":"B","labels":["legion"],"resolved_repo":"acme/widgets"}}`)
	fact, _, err := intake.DecodeDispatchEvent("LEGION", child, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "partial-parent", fact,
		blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, child); got == nil || got.Tree != tree || got.Parent == nil || *got.Parent != tree {
		t.Fatalf("partial event left child = %+v, want the original tree and parent", got)
	}
}
