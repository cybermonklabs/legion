package admit

import (
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fact built from what Dispatch sent replaces the stored priority, null included; a fact the
// daemon builds from its own record keeps it. These are the two daemon-built paths of admission:
// the re-entry of a child stranded in the tree a promotion makes live, and the held summary a
// newer event refreshes.

// Admission's promotion of a waiting root re-enters the child stranded in its tree from the
// child's own record (reenterStrandedChildren, workflow.RecordedFact), which no Dispatch
// observation of this run brought, so the child keeps the priority that record holds.
func TestAStrandedChildsReentryKeepsTheChildsOwnPriority(t *testing.T) {
	t.Parallel()
	got := strandedChildReentered(t, func(child *record.Issue) { child.Priority = record.P1 })
	if got.Generation != 2 || got.Priority != record.P1 {
		t.Fatalf("the re-entered child at generation %d carries %v, want generation 2 at P1, the priority its record held",
			got.Generation, got.Priority)
	}
}

// strandedChildReentered runs the setting of
// TestPromotingAWaitingRootReentersAChildStrandedWhileItsLabelWasOff with set applied to the
// stranded child's record, which the last Dispatch observation of the child left with no
// priority, and answers the child's record once its root's promotion has re-entered it.
func strandedChildReentered(t *testing.T, set func(*record.Issue)) record.Issue {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := priorityEngine()
	seedSlotted(t, pool, "LEGION-750", "A")
	const root, child = "LEGION-WAIT", "LEGION-CHILD"
	parent := root
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "child", Tree: root, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done", Rank: "C", LastDispatchSeq: 1})
	// The child closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so its stranded todo re-enters it as today.
	confirmNeverMerged(t, pool, child)
	apply(t, pool, admission, "root-unlabeled", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "B"}, engine)
	apply(t, pool, admission, "child-reopened-unlabeled", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: root, Rank: "C"}, engine)
	apply(t, pool, admission, "root-relabeled", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "B", HandedOver: handed}, engine)
	stranded := issue(t, pool, child)
	if stranded.Phase != phase.Done || stranded.Status != "todo" {
		t.Fatalf("child before its root is promoted = %#v, want it stranded: todo, phase done", stranded)
	}
	set(&stranded)
	putIssue(t, pool, stranded)

	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "done", Title: "LEGION-750", Rank: "A"}, engine)
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	got := issue(t, pool, child)
	if got.Tree != root || got.Phase != phase.Admitted {
		t.Fatalf("child after its root is promoted = %#v, want it re-entered at admitted in %s's tree", got, root)
	}
	return got
}

// A held, unrecorded key's summary is what release applies, and a newer event that creates no
// record refreshes it (refreshHeldSummary): the summary takes that event's priority, a newer event
// with none takes none, and an event at or behind the held summary's own sequence changes nothing.
func TestAHeldSummaryTakesANewerEventsPriorityAndKeepsItsOwnAgainstAnOlderOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
		want  record.Priority
	}{
		{name: "a newer event's P0", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7, Priority: record.P0}, want: record.P0},
		{name: "a newer event with no priority", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7}, want: record.NoPriority},
		{name: "an older event's P0", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 4, Priority: record.P0}, want: record.P2},
		{name: "an event at the held sequence", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 5, Priority: record.P0}, want: record.P2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admission := New(record.NewStore(), nil, 1, testProject, nil)
			admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5, Priority: record.P2}}, 10)
			admission.refreshHeldSummary(tc.event)
			held, ok := stillHeld(admission)["LEGION-1"]
			if !ok {
				t.Fatal("LEGION-1 is no longer held, want it held: a refresh never releases a hold")
			}
			if held.Priority != tc.want {
				t.Errorf("the held summary after the event at sequence %d carrying %v holds %v, want %v", tc.event.Seq, tc.event.Priority, held.Priority, tc.want)
			}
		})
	}
}

// The two daemon-built paths of admission keep the resolved priority, with its source, for an issue
// whose own priority is null, and a newer event's resolved priority replaces the held summary's,
// a present null included (C1 of dispatch://INFRA-5636).
func TestTheDaemonBuiltPathsOfAdmissionKeepAnInheritedPriority(t *testing.T) {
	t.Parallel()
	inherited := record.Resolved{Priority: record.P0, From: "OTHER-7", Known: true}
	t.Run("a stranded child's re-entry", func(t *testing.T) {
		got := strandedChildReentered(t, func(child *record.Issue) { child.Priority, child.Resolved = record.NoPriority, inherited })
		if got.Generation != 2 || got.Priority != record.NoPriority || got.Resolved != inherited {
			t.Fatalf("the re-entered child at generation %d carries %v and %+v, want generation 2, no own priority and the inherited %+v",
				got.Generation, got.Priority, got.Resolved, inherited)
		}
	})
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
		want  record.Resolved
	}{
		{name: "a newer event's resolved P1", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7,
			Resolved: record.Resolved{Priority: record.P1, From: "OTHER-8", Known: true}}, want: record.Resolved{Priority: record.P1, From: "OTHER-8", Known: true}},
		{name: "a newer event's present null", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7,
			Resolved: record.Resolved{Known: true}}, want: record.Resolved{Known: true}},
		{name: "an older event's resolved P1", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 4,
			Resolved: record.Resolved{Priority: record.P1, Known: true}}, want: inherited},
	} {
		t.Run("a held summary: "+tc.name, func(t *testing.T) {
			admission := New(record.NewStore(), nil, 1, testProject, nil)
			admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5, Resolved: inherited}}, 10)
			admission.refreshHeldSummary(tc.event)
			held, ok := stillHeld(admission)["LEGION-1"]
			if !ok {
				t.Fatal("LEGION-1 is no longer held, want it held: a refresh never releases a hold")
			}
			if held.Resolved != tc.want {
				t.Errorf("the held summary after the event at sequence %d holds %+v, want %+v", tc.event.Seq, held.Resolved, tc.want)
			}
		})
	}
}
