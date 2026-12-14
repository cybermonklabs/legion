package projection

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C2 of dispatch://INFRA-3107 names two kinds of issue that read `unclassified`: an issue in
// `accepting` with no live binding (record.SlotRule.KeepsSlotAt) and neither a slot nor an owed
// start, and an issue whose tree root the record does not hold.
// It must not read `root_awaiting_person`, the one word above `unclassified` that speaks of the
// tree root's own record, since a root no record holds waits on nobody: that word would tell a
// reader of admission.held to wait for a person's answer to an issue that does not exist, and it
// would keep the daemon's own log line for an unclassified issue — the one thing that names a
// record nothing accounts for — from ever being written.
//
// The fix is a guard on that word, and not a clause that answers `unclassified` for every issue
// whose tree root the record does not hold: C1's words are an order, and `dispatch_blocker`,
// `children_first` and `accepted_ancestor` all stand above `unclassified` in it, so an issue with
// an unrecorded root that a Dispatch link holds reads `dispatch_blocker`. C2's own opening says
// the same: the reason is `unclassified` "where the record holds an issue in the workflow that no
// word above is true of". Every reachable case keeps the word it reads today, because a root the
// pass's own records leave out is read by record.ReadTreeRoots.
//
// The architect of dispatch://INFRA-2964 ruled on 2026-11-12T07:23Z that C2 binds, after this
// round measured the word: "A requirement is read as written; that the state is unreachable
// today changes what it costs to meet, not whether it is required." It ruled the form of the
// fix, and these rows, at 07:28Z.
func TestTheIssueWhoseTreeRootTheRecordDoesNotHoldIsUnclassified(t *testing.T) {
	// Each issue names no Dispatch parent: the parent chain is read from the store
	// (record.ReadParents), and these rows are about the tree root alone.
	unrecorded := lineIssue("LEGION-301", "LEGION-300", "todo", phase.Admitted, "LEGION-301")
	askingRoot := lineIssue("LEGION-310", "LEGION-310", "in_progress", phase.AwaitingPerson, "LEGION-310")
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	askingMember := lineIssue("LEGION-311", "LEGION-310", "todo", phase.Admitted, "LEGION-311")
	askingMember.Parent = record.ParentOf("LEGION-310")

	for _, tc := range []struct {
		name  string
		store projectionStore
		issue string
		want  api.HeldIssue
	}{
		{
			name:  "an unrecorded tree root and nothing else true of the issue",
			store: projectionStore{issues: []record.Issue{unrecorded}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldUnclassified},
		},
		{
			// When a design was complete is read of its own, so the word must not turn on
			// whether one is read for a tree whose root the record does not hold.
			name: "an unrecorded tree root whose design reads complete",
			store: projectionStore{issues: []record.Issue{unrecorded},
				designed: map[string]time.Time{"LEGION-300": projectedAt.Add(-time.Hour)}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldUnclassified},
		},
		{
			// The ladder's order is not jumped: a word above `unclassified` that is true of
			// the issue itself is still the word, whatever the record holds of its tree root.
			name: "an unrecorded tree root and an unfinished Dispatch link",
			store: projectionStore{issues: []record.Issue{unrecorded},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-301", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		},
		{
			// The reachable case the guard must leave alone: a tree root the record holds,
			// waiting on a person.
			name: "a recorded tree root that waits on a person",
			store: projectionStore{issues: []record.Issue{askingRoot, askingMember},
				slots:      []record.Slot{{Issue: "LEGION-310", Index: 0, AdmittedAt: projectedAt}},
				lifecycles: []string{"LEGION-310"},
				designed:   map[string]time.Time{"LEGION-310": projectedAt.Add(-time.Hour)}},
			issue: "LEGION-311",
			want:  api.HeldIssue{Issue: "LEGION-311", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-310"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := wordFor(t, tc.store, tc.issue)
			if got.Reason != tc.want.Reason || !equalKeys(got.HeldBy, tc.want.HeldBy) {
				t.Fatalf("the held row of %s = %#v, want %#v", tc.issue, got, tc.want)
			}
		})
	}
}

// equalKeys is whether two lists of issue keys are the same list, an empty one and a nil one
// counting as one: the row's own wire form is what says whether `heldBy` is carried, and that is
// read by the test of C1's shapes rather than here.
func equalKeys(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
