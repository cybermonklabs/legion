package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestASecondLabelRemovalInBacklogEndsWorkThatJoinedAfterTheFirst(t *testing.T) {
	t.Parallel()
	const firstRoot, secondRoot = "LEGION-575", "LEGION-576"
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	r.queue.lifecycleHandlers = r.admitted
	r.board.mu.Lock()
	r.board.issues[gcStopped].labeled = true
	r.board.mu.Unlock()
	if _, err := r.pool.Exec(t.Context(), `update issues set handed_over = true where key = $1`, gcStopped); err != nil {
		t.Fatalf("seed the label on %s: %v", gcStopped, err)
	}

	labelInBacklog := func(change string, changed ...string) intake.IssueHint {
		t.Helper()
		labeled := change == "added"
		labels := []string{}
		if labeled {
			labels = []string{dispatch.LegionLabel}
		}
		r.board.mu.Lock()
		r.board.issues[gcStopped].status = "backlog"
		r.board.issues[gcStopped].labeled = labeled
		r.board.mu.Unlock()
		return r.board.store(gcStopped, "issue.updated", gcPerson, map[string]any{
			"key": gcStopped, "title": gcStopped, "parent": gcParent, "rank": "V", "resolved_repo": gcRepo,
			"status": "backlog", "labels": labels, "changed": changed, "legion_label_change": change,
		})
	}
	startRoot := func(key, parent, rank string) {
		t.Helper()
		r.runningRoot(key, parent, rank)
		if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
			values ('LEGION', $1, now(), 'admission')`, key); err != nil {
			t.Fatalf("seed an open flow run for %s: %v", key, err)
		}
	}
	requireRunningBeneath := func(key string) {
		t.Helper()
		got := readIssue(t, r.pool, key)
		if got == nil || got.Parent == nil || *got.Parent != gcStopped || got.Phase != phase.Implementing ||
			got.Status != "in_progress" || got.StoppedBy != "" {
			t.Fatalf("before removal, %s = %+v, want an unmarked issue running beneath %s", key, got, gcStopped)
		}
		if open, state := r.openFlowRuns(key), r.implementerState(key); open != 1 || state != "working" {
			t.Fatalf("before removal, %s has %d open flow runs and implementer state %q, want 1 and working", key, open, state)
		}
		if releases := releasesOf(t, r.pool, key, claim.RoleImplementer); len(releases) != 0 {
			t.Fatalf("before removal, %s has %d implementer releases, want 0", key, len(releases))
		}
	}

	startRoot(firstRoot, gcStopped, "Y4")
	requireRunningBeneath(firstRoot)
	first := labelInBacklog("removed", "status", "labels")
	r.read(first)
	if got := readIssue(t, r.pool, firstRoot); got == nil || got.StoppedBy != gcStopped {
		t.Fatalf("first removal left %s as %+v, want a stop by %s", firstRoot, got, gcStopped)
	}
	if open, releases := r.openFlowRuns(firstRoot), releasesOf(t, r.pool, firstRoot, claim.RoleImplementer); open != 0 || len(releases) != 1 {
		t.Fatalf("first removal left %s with %d open flow runs and %d implementer releases, want 0 and 1", firstRoot, open, len(releases))
	}

	restored := labelInBacklog("added", "labels")
	r.read(restored)
	shown, err := r.board.WorkflowSnapshot(t.Context(), gcStopped)
	if err != nil {
		t.Fatal(err)
	}
	if !shown.Labeled || shown.Status != "backlog" || shown.Revision != restored.Revision {
		t.Fatalf("after restoring the label, Dispatch shows %+v, want labeled backlog at revision %d", shown, restored.Revision)
	}
	if source := readIssue(t, r.pool, gcStopped); source == nil || source.Phase != phase.Done || source.DispatchStatus != "backlog" {
		t.Fatalf("after restoring the label, %s = %+v, want its work ended and Dispatch status backlog", gcStopped, source)
	} else {
		t.Logf("after restoring the label, %s has recorded HandedOver=%t", gcStopped, source.HandedOver)
	}

	startRoot(secondRoot, "", "Y7")
	r.joinAfterStop(secondRoot, gcStopped, true)
	requireRunningBeneath(secondRoot)
	second := labelInBacklog("removed", "labels")
	if second.Event <= first.Event || second.Revision <= restored.Revision {
		t.Fatalf("second removal = %+v, want a new event after the first removal and restoration", second)
	}
	r.read(second)
	if got := readIssue(t, r.pool, secondRoot); got == nil || got.StoppedBy != gcStopped {
		t.Fatalf("second removal left %s as %+v, want a stop by %s", secondRoot, got, gcStopped)
	}
	if open := r.openFlowRuns(secondRoot); open != 0 {
		t.Fatalf("second removal left %s with %d open flow runs, want 0", secondRoot, open)
	}
	if releases := releasesOf(t, r.pool, secondRoot, claim.RoleImplementer); len(releases) != 1 {
		t.Fatalf("second removal left %s with %d implementer releases, want 1", secondRoot, len(releases))
	}
}
