package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestLabelRemovalAndCrossProjectStopsEndTheIssuesTask(t *testing.T) {
	t.Parallel()
	const root, child, ancestor = "LEGION-208", "LEGION-209", "OTHER-7"
	for _, tc := range []struct {
		name      string
		fact      intake.Fact
		stoppedBy string
		reason    string
	}{
		{
			name: "a person removes the Legion label",
			fact: intake.DispatchIssue{Key: child, Type: "issue.updated", Seq: 2, Status: "in_progress",
				Title: child, Parent: root, Rank: "V", ResolvedRepo: "sjawhar/legion",
				HandedOver: false, PersonActor: "a person"},
			reason: "legion label",
		},
		{
			name:      "an ancestor in another project stops",
			fact:      intake.StopReached{Issue: child, By: ancestor, Cause: record.StopAncestor, BySeq: 1},
			stoppedBy: ancestor,
			reason:    "backlog",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			rootIssue := liveRootOf(t, pool, root, 0)
			rootIssue.Parent = record.ParentOf(ancestor)
			seedAt(t, pool, rootIssue, phase.Implementing)
			seedAt(t, pool, record.Issue{
				Key: child, Repo: rootIssue.Repo, DefaultBranch: rootIssue.DefaultBranch, GitHubRepo: rootIssue.GitHubRepo,
				Tree: root, Parent: record.ParentOf(root), Project: rootIssue.Project, Title: child, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true,
			}, phase.Implementing)
			seedWorkingClaim(t, pool, child, root)

			if task := taskOf(t, pool, engine, child); task.State != record.TaskRunning {
				t.Fatalf("%s starts with task %s in %s, want a running task for the stop to end", child, task.Task, task.State)
			}
			applyFacts(t, pool, engine)("stop-child", tc.fact)

			got := issueOf(t, pool, engine, child)
			if got.Phase != phase.Done || got.Status != "in_progress" {
				t.Errorf("%s stands at %s with status %q after the stop, want done with its in_progress status kept", child, got.Phase, got.Status)
			}
			if tc.stoppedBy != "" && got.StoppedBy != tc.stoppedBy {
				t.Errorf("%s is stopped by %q, want %q", child, got.StoppedBy, tc.stoppedBy)
			}
			if task := taskOf(t, pool, engine, child); task.State != record.TaskLeft {
				t.Errorf("%s has task %s in %s after the stop, want left", child, task.Task, task.State)
			}
			rows := superviseRowsOf(t, pool, child, "end_session")
			if !slices.ContainsFunc(rows, func(row record.SuperviseRequest) bool {
				return row.Role == claim.RoleImplementer && row.CutsTurn && row.Release && strings.Contains(row.Reason, tc.reason)
			}) {
				t.Errorf("%s queued %+v, want an implementer end_session that cuts the turn, releases the process and names %q", child, rows, tc.reason)
			}
			if task := taskOf(t, pool, engine, root); task.State != record.TaskRunning {
				t.Errorf("%s has task %s in %s after the stop of %s, want running", root, task.Task, task.State, child)
			}
		})
	}
}

// ApplyStop is the entry every stop takes, and the controller's park is the caller that does not
// leave: the parked issue keeps its own phase and status, while what runs beneath it is reached
// and marked. Carried from the dropped TestTheControllersBacklogOfAVerifyingIssueStopsItAndThe
// IssuesBeneathIt, which the rebuild did not bring across.
func TestTheParksStopReachesBeneathWithoutLeavingTheIssuesOwnRun(t *testing.T) {
	t.Parallel()
	const root, child, ownTree = "LEGION-208", "LEGION-209", "LEGION-300"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	liveRootOf(t, pool, root, 0)
	for _, seeded := range []struct{ key, tree, parent, rank string }{
		{child, root, root, "V"},
		{ownTree, ownTree, child, "W"},
	} {
		parent := seeded.parent
		seedAt(t, pool, record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.tree, Parent: &parent, Project: "LEGION", Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}, phase.Implementing)
		seedWorkingClaim(t, pool, seeded.key, seeded.tree)
	}

	before := issueRecord(t, pool, root)
	onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.ApplyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: "a person", Cause: record.StopBacklog})
	})

	if got := issueRecord(t, pool, root); got.Phase != before.Phase || got.Status != before.Status {
		t.Errorf("the stopped %s stands at %s with status %q, want %s and %q kept: the stop entry does not leave the run",
			root, got.Phase, got.Status, before.Phase, before.Status)
	}
	if got := issueRecord(t, pool, root); got.StoppedBy != "a person" {
		t.Errorf("%s is stopped by %q, want \"a person\": the entry marks the issue its caller names", root, got.StoppedBy)
	}
	if got := issueRecord(t, pool, ownTree); got.StoppedBy != root {
		t.Errorf("%s, a tree of its own beneath %s, is stopped by %q, want %s", ownTree, root, got.StoppedBy, root)
	}
	if got := superviseRowsOf(t, pool, root, "end_session"); len(got) == 0 {
		t.Errorf("the stop of %s released no agent of its own, want its claims ended", root)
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
	for _, row := range superviseRowsOf(t, pool, child, "end_session") {
		if row.Release {
			t.Errorf("the close of %s queued an %s of %s's %s with release true, want no release: only a stop releases the process",
				root, row.Op, child, row.Role)
		}
	}
}

func TestALegacyResumeClearsOnlyTheIssuesOwnAuthorizedStop(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	liveRootOf(t, pool, root, 0)
	parent := root
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &parent, Project: "LEGION", Title: child, Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1, HandedOver: true}, phase.Admitted)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(t.Context(), tx, []string{root, child}, root)
		return err
	})
	apply := func(key string, patch func(*intake.DispatchIssue)) {
		t.Helper()
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			seq := issue.LastDispatchSeq + 1
			fact := intake.DispatchIssue{Key: key, Type: "issue.updated", Seq: seq,
				Status: "todo", StatusMoveSeq: seq, StatusChanged: true,
				Title: issue.Title, Parent: intake.ParentKey(issue.Parent), Rank: issue.Rank, HandedOver: true, ResolvedRepo: issue.Repo}
			patch(&fact)
			_, err := engine.dispatchIssue(ctx, tx, fact)
			return err
		})
	}
	assert := func(key, by string) {
		t.Helper()
		if got := issueRecord(t, pool, key).StoppedBy; got != by {
			t.Fatalf("%s was held by %q, want %q", key, got, by)
		}
	}
	apply(child, func(f *intake.DispatchIssue) { f.Observed = true })
	assert(child, root)
	apply(root, func(f *intake.DispatchIssue) { f.DaemonActor, f.Requester = true, claim.RoleController })
	assert(root, root)
	apply(root, func(f *intake.DispatchIssue) { f.PersonActor = "a person" })
	assert(root, "")
	assert(child, root)
	apply(child, func(f *intake.DispatchIssue) { f.DaemonActor, f.Requester = true, claim.RoleController })
	assert(child, "")
}
