package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheParksStopReachesBeneathWithoutLeavingTheIssuesOwnRun(t *testing.T) {
	t.Parallel()
	const root, child, ownTree = waitRoot, waitChild, "LEGION-300"
	const nested, ownMember, lingering, lingeringMember = "LEGION-301", "LEGION-302", "LEGION-400", "LEGION-401"
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "in_progress")
	pool := rig.pool
	for _, seeded := range []struct{ key, tree, parent, rank string }{
		{child, root, root, "V"},
		{ownTree, ownTree, child, "W"},
		{nested, nested, ownTree, "X"},
		{ownMember, ownTree, ownTree, "Y"},
		{lingering, lingering, nested, "Z"},
		{lingeringMember, lingering, lingering, "a"},
	} {
		parent := seeded.parent
		seedAt(t, pool, record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.tree, Parent: &parent, Project: "LEGION", Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}, phase.Implementing)
	}

	rig.fact(intake.DispatchIssue{Key: lingering, Seq: 2, Type: "issue.closed", Status: "done",
		Title: lingering, Parent: nested, Rank: "Z", PersonActor: "smoke", StatusChanged: true})
	if got := issueRecord(t, pool, lingering); !got.Lingers() {
		t.Fatalf("%s does not linger after its done close", lingering)
	}
	if got := issueRecord(t, pool, lingeringMember); got.Phase != phase.Implementing {
		t.Fatalf("done close left %s at %s, want it still implementing", lingeringMember, got.Phase)
	}

	rig.mergeRoot()
	rig.read(root, answerOf(root, nil, noResult("c-root", waitRootMerge)))
	if before := issueRecord(t, pool, root); before.Phase != phase.Verifying {
		t.Fatalf("merge left %s in %s, want verifying", root, before.Phase)
	}
	rig.fact(intake.DispatchIssue{Key: root, Seq: 2, Type: "issue.updated", Status: "backlog",
		Title: root, Rank: "U", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})

	if got := issueRecord(t, pool, root); got.Phase != phase.Verifying || got.Status != "backlog" {
		t.Errorf("controller's park left %s at %s/%s, want verifying/backlog", root, got.Phase, got.Status)
	}
	for _, key := range []string{root, child, ownTree, nested, ownMember, lingeringMember} {
		got := issueRecord(t, pool, key)
		if got.StoppedBy != root || key != root && got.Phase != phase.Done {
			t.Errorf("after parking %s, %s is at %s, stopped by %q; want stop by %s and only its own verifying phase kept",
				root, key, got.Phase, got.StoppedBy, root)
		}
	}
}

func TestAVerifyingRootResumesOnlyOnItsOwnPersonTodo(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "in_progress")
	rig.mergeRoot()
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-root", waitRootMerge)))
	move := func(status string, seq int64, person string, changed bool) {
		fact := intake.DispatchIssue{Key: waitRoot, Status: status, Seq: seq, Type: "issue.updated",
			Title: waitRoot, Rank: "U", PersonActor: person, StatusChanged: changed}
		if person == "" {
			fact.DaemonActor, fact.Requester, fact.StatusMoveSeq = true, claim.RoleController, seq
		}
		rig.fact(fact)
	}
	move("backlog", 2, "", true)
	for _, tc := range []struct {
		status, person string
		changed        bool
	}{
		{status: "todo", changed: true},
		{status: "todo", person: "smoke"},
		{status: "in_progress", person: "smoke", changed: true},
	} {
		move(tc.status, rig.issue(waitRoot).LastDispatchSeq+1, tc.person, tc.changed)
		if got := rig.issue(waitRoot); got.StoppedBy != waitRoot || got.Status != "backlog" {
			t.Errorf("%s from %q (status changed: %t) left %s at %s, stopped by %q; want backlog, stopped by itself",
				tc.status, tc.person, tc.changed, got.Key, got.Status, got.StoppedBy)
		}
	}
	move("todo", rig.issue(waitRoot).LastDispatchSeq+1, "smoke", true)
	if got := rig.issue(waitRoot); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != "testing" {
		t.Fatalf("person todo left %s at %s/%s, stopped by %q; want verifying/testing with no stop", got.Key, got.Phase, got.Status, got.StoppedBy)
	}
}

// A `done` close is not a stop: it ends the members' sessions without releasing their processes,
// and it leaves the mark of an earlier stop where it stands. Carried from the dropped
// TestAParentsClosePreservesDescendantsStoppedBy and TestAStopOfARootClosedDoneStopsTheMembers
// StillRunning.
func TestADoneCloseKeepsAnEarlierStopsMarkAndReleasesNoProcess(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	liveRootOf(t, pool, root, 0)
	parent := root
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &parent, Project: "LEGION", Title: child, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	seedWorkingClaim(t, pool, child, root)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(t.Context(), tx, []string{child}, "an earlier stop")
		return err
	})

	onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.leave(ctx, tx, issue, record.DoneStatus, "a person")
	})

	if got := issueRecord(t, pool, child); got.StoppedBy != "an earlier stop" {
		t.Errorf("%s after its root's close is stopped by %q, want \"an earlier stop\" kept: a close is no stop and clears none",
			child, got.StoppedBy)
	}
	rows := superviseRowsOf(t, pool, child, "end_session")
	if !slices.ContainsFunc(rows, func(row record.SuperviseRequest) bool { return row.Role == claim.RoleImplementer }) {
		t.Fatalf("the close of %s queued no end_session of %s's working implementer among %+v, want one with release false", root, child, rows)
	}
	for _, row := range rows {
		if row.Release {
			t.Errorf("the close of %s queued an %s of %s's %s with release true, want no release: only a stop releases the process",
				root, row.Op, child, row.Role)
		}
	}
}
