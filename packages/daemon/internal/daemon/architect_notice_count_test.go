package daemon

import (
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestTheArchitectsMessagesOfOneTree counts what each architect of a tree is sent while two children
// start and one of them finishes. Each message is a paid turn, so a message that asks nothing of its
// reader has no place in these counts.
func TestTheArchitectsMessagesOfOneTree(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	second := dispatch.Issue{Key: doorGrandchild, Status: "todo", Title: doorGrandchild, Parent: new(doorRoot), Rank: "W", ResolvedRepo: "acme/widgets",
		LastSeq: 2, HandedOver: true, Labels: []string{dispatch.LegionLabel}}

	rig.personMoves("release-first", childAt("todo", 2), doorRootArchitect)
	rig.personMoves("release-second", second, doorRootArchitect)
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorGrandchild, claim.RoleArchitect, "ses-second-architect")
	deliverEveryNotice(rig)

	// Dispatch commits the close, and the daemon applies the event it decodes, as it applies any close of a child.
	closed := intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(doorChild) + 1,
		Type: "issue.closed", Status: record.DoneStatus, Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: "a-person"}
	rig.commitMove(closed)
	rig.apply("first-done", closed)
	deliverEveryNotice(rig)

	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Done {
		t.Fatalf("premise: the first child stands at %s, want done", got.Phase)
	}
	if got := readIssue(t, rig.pool, doorGrandchild); got.Phase != phase.Admitted || got.Status != "in_progress" {
		t.Fatalf("premise: the second child stands at %s in %s, want admitted and in_progress", got.Phase, got.Status)
	}
	for _, architect := range []struct {
		issue string
		want  map[record.NoticeKind]int
	}{
		{issue: doorRoot, want: map[record.NoticeKind]int{"child-closed": 1}},
		{issue: doorChild, want: map[record.NoticeKind]int{"catch-up": 1}},
		{issue: doorGrandchild, want: map[record.NoticeKind]int{"catch-up": 1}},
	} {
		got := map[record.NoticeKind]int{}
		for _, notice := range rig.noticesTo(architect.issue) {
			got[notice.Kind]++
			t.Logf("the architect of %s was sent %s: %s", architect.issue, notice.Kind, notice.Reason)
		}
		if !maps.Equal(got, architect.want) {
			t.Errorf("the architect of %s was sent %v, want %v", architect.issue, got, architect.want)
		}
	}
}

// deliverEveryNotice delivers the notices the rig holds, those that wait for a later attempt too.
func deliverEveryNotice(rig *childArchitectRig) {
	rig.t.Helper()
	rig.drain()
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where kind = 'notice'`); err != nil {
		rig.t.Fatalf("bring the notices due: %v", err)
	}
	rig.drain()
}
