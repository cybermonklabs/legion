//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// treeStopMember is one issue of the cross-project shape, with the daemon that records it. A
// descendant in another project is recorded by that project's own daemon, so every reading below
// names the daemon it was read from.
type treeStopMember struct {
	rig    *personHandoverRig
	key    string
	before record.Issue
}

// TestComposedBacklogStopCrossesProjectsAndTheRootsResumeHoldsItsDescendants measures the **stop**
// of v-tree-stop across two projects, and nothing else. It applies no close and no fold, so no
// assertion here is a cancellation reading; every move it makes is a person's, so no assertion here
// is an authority reading either. Three claims are kept apart, and the depth-two claim is its own
// case: a stopped child says nothing about that child's own child.
//
//nolint:paralleltest // The composed rig owns its services and evidence directory.
func TestComposedBacklogStopCrossesProjectsAndTheRootsResumeHoldsItsDescendants(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "tree-stop-cross-project")
	f.home.boot()
	f.other.boot()
	db, err := pgx.ParseConfig(f.board.database)
	if err != nil {
		t.Fatal("stop precondition: cannot identify the scratch Dispatch database")
	}
	t.Logf("stop fixture: one Dispatch database=%s on %s port %d, one broker=%s, projects %s and %s",
		db.Database, db.Host, db.Port, f.board.natsURL, f.home.cfg.Project, f.other.cfg.Project)

	root := f.team(f.home, "Root with local work")
	// The acceptance counterpart of every refusal below: another team's root, in the other
	// project, beneath nothing of the stopped tree. A rig that stopped everything it could reach
	// fails here rather than scoring the stop claims.
	outsider := f.team(f.other, "Another team's root, beneath nothing of the stopped tree")
	child := f.issue(f.home, "Open child of the root", "backlog", root.issue)
	grandchild := f.issue(f.other, "Open grandchild in the other project", "backlog", child.Key)

	// The chain is shown before any refusal is read. Dispatch's parent edges carry it; the
	// workflow snapshot's `children` is a different relation (only the children a task of the
	// parent's plan binds), so it is empty here and cannot answer this question.
	parentOf := func(key string) string {
		if got := f.home.issue(key).Parent; got != nil {
			return *got
		}
		return ""
	}
	for _, at := range []struct{ key, parent, project string }{
		{root.issue, "", f.home.cfg.Project},
		{child.Key, root.issue, f.home.cfg.Project},
		{grandchild.Key, child.Key, f.other.cfg.Project},
		{outsider.issue, "", f.other.cfg.Project},
	} {
		// The roots' empty parents are read by the same call as the two edges, so a reader that
		// answered "" for everything fails rather than reading as a clean chain.
		if got := parentOf(at.key); got != at.parent {
			t.Fatalf("stop precondition: Dispatch records the parent of %s as %q, want %q", at.key, got, at.parent)
		}
		view := treeStopSnapshot(f, f.home, "before-"+at.key, at.key)
		if !view.Open || view.Project != at.project || view.Issue != at.key {
			t.Fatalf("stop precondition: %s stands as %+v, want it open in project %s", at.key, view, at.project)
		}
	}
	if f.home.cfg.Project == f.other.cfg.Project || parentOf(grandchild.Key) == root.issue {
		t.Fatalf("stop precondition: the grandchild must be two edges below the root and in another project: "+
			"projects %s and %s, the parent of %s is %s", f.home.cfg.Project, f.other.cfg.Project, grandchild.Key, parentOf(grandchild.Key))
	}
	t.Logf("stop precondition: Dispatch enumerated %s/%s -> %s/%s -> %s/%s, two parent edges, all open; "+
		"%s/%s is another team's root beneath nothing of this tree",
		f.home.cfg.Project, root.issue, f.home.cfg.Project, child.Key, f.other.cfg.Project, grandchild.Key,
		f.other.cfg.Project, outsider.issue)

	for _, at := range []struct {
		rig *personHandoverRig
		key string
	}{{f.home, child.Key}, {f.other, grandchild.Key}} {
		at.rig.addLabel(at.key, asPerson, "legion")
		at.rig.setStatus(at.key, "todo")
		settled(t, at.rig.d, "admit "+at.key+" into a slot", func(state api.State) bool {
			return slices.Contains(state.Admission.Active, at.key)
		})
		awaitDispatchStatus(t, f.board.base, at.key, "in_progress")
	}

	members := []treeStopMember{
		{rig: f.home, key: root.issue},
		{rig: f.home, key: child.Key},
		{rig: f.other, key: grandchild.Key},
		{rig: f.other, key: outsider.issue},
	}
	for i := range members {
		m := &members[i]
		m.before = m.rig.record(m.key)
		if !record.InWorkflow(m.before) || m.before.StoppedBy != "" || m.before.Generation == 0 {
			t.Fatalf("stop precondition: %s, recorded by the daemon of %s, stands at %s/%s, generation %d, stopped by %q; "+
				"want it running with no stop", m.key, m.rig.cfg.Project, m.before.Phase, m.before.Status, m.before.Generation, m.before.StoppedBy)
		}
		t.Logf("before the stop: %s in %s stands at %s/%s, generation %d", m.key, m.rig.cfg.Project, m.before.Phase, m.before.Status, m.before.Generation)
	}

	parked := f.home.setStatus(root.issue, "backlog")
	stop := f.home.newestEvent(root.issue, "issue.updated", func(event scratchEvent) bool {
		return event.Seq == parked.LastSeq && event.status() == "backlog" && event.Actor == (scratchActor{Kind: "user", ID: "smoke"})
	})
	f.home.applied(stop)
	t.Logf("stop: the person's backlog move of %s, Dispatch event %d at sequence %d, was applied by the daemon of %s",
		root.issue, stop.ID, stop.Seq, f.home.cfg.Project)

	stopped := func(m treeStopMember) bool {
		got := m.rig.record(m.key)
		return got.StoppedBy == root.issue && !record.InWorkflow(got)
	}
	// stop, depth 1: the child of the stopped root, in the root's own project.
	depthOne := t.Run("stop-reaches-the-child", func(t *testing.T) {
		testwait.WithinPolling(t, 60*time.Second, testwait.Poll,
			fmt.Sprintf("the backlog of %s to stop its child %s", root.issue, child.Key), func() bool { return stopped(members[1]) })
		got := members[1].rig.record(child.Key)
		if got.Generation != members[1].before.Generation {
			t.Errorf("stop at depth 1: %s stands at generation %d, want its original generation %d", child.Key, got.Generation, members[1].before.Generation)
		}
	})

	// stop, depth 2, across projects. Its own case: the child's stop above does not imply it, and
	// a daemon of another project records this issue.
	depthTwo := t.Run("stop-reaches-the-cross-project-grandchild", func(t *testing.T) {
		testwait.WithinPolling(t, 60*time.Second, testwait.Poll,
			fmt.Sprintf("the backlog of %s in %s to stop its grandchild %s in %s", root.issue, f.home.cfg.Project, grandchild.Key, f.other.cfg.Project),
			func() bool { return stopped(members[2]) })
		got := members[2].rig.record(grandchild.Key)
		if got.Generation != members[2].before.Generation {
			t.Errorf("stop at depth 2 across projects: %s stands at generation %d, want its original generation %d",
				grandchild.Key, got.Generation, members[2].before.Generation)
		}
		if view := treeStopSnapshot(f, f.other, "stopped-grandchild", grandchild.Key); !view.Open {
			t.Errorf("stop at depth 2 across projects: %s was closed, not left open and stopped: %+v", grandchild.Key, view)
		}
	})

	// stop, the reach boundary: another team's work continues while the stop stands.
	t.Run("another-teams-work-continues", func(t *testing.T) {
		got := members[3].rig.record(outsider.issue)
		if got.StoppedBy != "" || !record.InWorkflow(got) || got.Phase != members[3].before.Phase ||
			got.Generation != members[3].before.Generation {
			t.Fatalf("stop reached past its tree: %s in %s, beneath nothing of the stopped tree, stands at %s/%s, generation %d, stopped by %q; "+
				"want it untouched at %s/%s, generation %d", outsider.issue, f.other.cfg.Project, got.Phase, got.Status, got.Generation,
				got.StoppedBy, members[3].before.Phase, members[3].before.Status, members[3].before.Generation)
		}
		settled(t, f.other.d, outsider.issue+" to keep its slot while the other project's root is stopped", func(state api.State) bool {
			return slices.Contains(state.Admission.Active, outsider.issue)
		})
	})

	// A resume that found nothing stopped would score the next claim for free.
	if !depthOne || !depthTwo {
		t.Fatal("stop: the root-only resume is UNMEASURED: the stop it must hold was not observed at depth 1 or depth 2")
	}

	t.Run("the-roots-resume-holds-its-descendants", func(t *testing.T) {
		resume := func(m treeStopMember) {
			t.Helper()
			moved := m.rig.setStatus(m.key, "todo")
			m.rig.applied(m.rig.newestEvent(m.key, "issue.updated", func(e scratchEvent) bool {
				return e.Seq == moved.LastSeq && e.status() == "todo"
			}))
			testwait.WithinPolling(t, 60*time.Second, testwait.Poll, m.key+" to resume on its own move to todo", func() bool {
				got := m.rig.record(m.key)
				return got.StoppedBy == "" && got.Generation == m.before.Generation+1
			})
		}
		resume(members[0])
		for _, m := range members[1:3] {
			got := m.rig.record(m.key)
			if got.StoppedBy != root.issue || got.Generation != m.before.Generation || record.InWorkflow(got) {
				t.Errorf("stop: the resume of %s alone changed %s in %s: it stands at %s/%s, generation %d, stopped by %q; "+
					"want it still stopped by %s at generation %d", root.issue, m.key, m.rig.cfg.Project, got.Phase, got.Status,
					got.Generation, got.StoppedBy, root.issue, m.before.Generation)
			}
		}
		// The acceptance counterpart: a descendant's own authorized move does resume it, so a rig
		// in which nothing can ever resume fails here rather than scoring the claim above.
		resume(members[1])
		if got := members[2].rig.record(grandchild.Key); got.StoppedBy != root.issue || got.Generation != members[2].before.Generation {
			t.Errorf("stop: the resume of %s left its own child %s in %s at generation %d stopped by %q; "+
				"want %s still stopped by %s until its own move", child.Key, grandchild.Key, f.other.cfg.Project,
				got.Generation, got.StoppedBy, grandchild.Key, root.issue)
		}
		resume(members[2])
	})
}
