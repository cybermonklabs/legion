package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func launchesOfIssue(r *personHandoverRig, key string) int {
	n := 0
	for _, call := range r.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		if issue, ok := call.Spec.Claim.Issue(); ok && issue == key {
			n++
		}
	}
	return n
}

func (r *personHandoverRig) shownAs(key string) string {
	got, shown := r.record(key), r.issue(key)
	return fmt.Sprintf("%s: Dispatch %s, tree %s, generation %d, stopped by %q, in the workflow %t, launches %d",
		key, shown.Status, got.Tree, got.Generation, got.StoppedBy, record.InWorkflow(got), launchesOfIssue(r, key))
}

//nolint:paralleltest // the rig sets the broker's database in the environment.
func TestT8526LiveATodoStartsTheChildOfAParkedParent(t *testing.T) {
	_, nats := testnats.StartInProcess(t)
	f := newComposedOutsideWithServices(t, "parked-parent", nil, true, liveCheckout(t), nats)
	r := f.home
	parent := f.issue(r, "Parent with an explicit child input", "backlog", "")
	child := f.issue(r, "Existing delegated child", "backlog", parent.Key)
	delegated := map[string]any{"id": "delegated", "role": "implementer", "child_issue": child.Key, "merges": false}
	f.selectAs("parent-plan", composedTeam{rig: r}, parent.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, composedOutsideTask("preceding"), delegated), http.StatusOK)
	f.ownerPlan("child-plan", child.Key, f.document(child.Key, "original"), 1, composedOutsideTask("original"))
	r.boot()
	f.admitWithApprovedSpec(r, parent)
	f.admitPlannedChild(r, child)
	testwait.WithinPolling(t, 60*time.Second, testwait.Poll, "a first start of the child", func() bool { return launchesOfIssue(r, child.Key) > 0 })
	bound := false
	for _, task := range f.workflow("parent-binds-the-child", parent.Key).Plan.Tasks {
		bound = bound || task.ChildIssue == child.Key
	}
	t.Logf("T8526|LIVE|child|plan binds %t|%s|%s", bound, r.shownAs(parent.Key), r.shownAs(child.Key))
	if !bound {
		t.Fatal("the parent's plan does not bind the child")
	}
	for n := range 2 {
		r.setStatus(parent.Key, "backlog")
		stopped := testwait.Holds(60*time.Second, testwait.Poll, func() bool {
			return !record.InWorkflow(r.record(parent.Key)) && !record.InWorkflow(r.record(child.Key))
		})
		t.Logf("T8526|LIVE|child|%d parent parked, both stopped %t|%s|%s", n, stopped, r.shownAs(parent.Key), r.shownAs(child.Key))
		if !stopped {
			t.Fatal("T8526|LIVEBAD|the parent's park did not stop both issues")
		}
		before := launchesOfIssue(r, child.Key)
		r.setStatus(child.Key, "todo")
		from := time.Now()
		started := testwait.Holds(90*time.Second, testwait.Poll, func() bool { return launchesOfIssue(r, child.Key) > before })
		took := time.Since(from).Round(100 * time.Millisecond)
		above := launchesOfIssue(r, parent.Key)
		t.Logf("T8526|LIVE|child|%d child set to todo alone, started %t after %s|%s|%s", n, started, took, r.shownAs(parent.Key), r.shownAs(child.Key))
		if !started {
			t.Errorf("T8526|LIVEBAD|%d the child of a parked parent did not start within 90 s of a person's todo: %s", n, r.shownAs(child.Key))
		}
		if record.InWorkflow(r.record(parent.Key)) {
			t.Errorf("T8526|LIVEBAD|%d the child's todo brought its parked parent back: %s", n, r.shownAs(parent.Key))
		}
		if n == 1 {
			return
		}
		r.setStatus(parent.Key, "todo")
		back := testwait.Holds(60*time.Second, testwait.Poll, func() bool {
			return record.InWorkflow(r.record(parent.Key)) && launchesOfIssue(r, parent.Key) > above
		})
		t.Logf("T8526|LIVE|child|%d parent set to todo, back %t|%s|%s", n, back, r.shownAs(parent.Key), r.shownAs(child.Key))
		if !back {
			t.Fatalf("T8526|LIVEBAD|%d the parent did not start again: %s", n, r.shownAs(parent.Key))
		}
	}
}

func TestT8526LiveALabelAndATodoStartAWaitingRoot(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	r.boot()
	titles := 0
	fresh := func() scratchIssue {
		titles++
		issue := r.create(asPerson, fmt.Sprintf("Q%s J%s number %d", randomSuffix(t)[:8], randomSuffix(t)[:8], titles), map[string]any{"force": true})
		r.setStatus(issue.Key, "backlog")
		r.addLabel(issue.Key, asPerson, "legion")
		r.setStatus(issue.Key, "todo")
		return issue
	}
	holder := fresh()
	testwait.WithinPolling(t, 60*time.Second, testwait.Poll, "the first root to start", func() bool { return launchesOfIssue(r, holder.Key) > 0 })
	off, on := map[string]any{"labels": []string{}}, map[string]any{"labels": []string{"legion"}}
	park, todo := map[string]any{"status": "backlog"}, map[string]any{"status": "todo"}
	for _, pause := range []time.Duration{0, 3 * time.Second} {
		for _, tc := range []struct {
			name  string
			edits []map[string]any
		}{
			{"U.P.LT", []map[string]any{off, park, {"labels": []string{"legion"}, "status": "todo"}}},
			{"U.L.P.T", []map[string]any{off, on, park, todo}},
			{"U.P.L.T", []map[string]any{off, park, on, todo}},
		} {
			root := fresh()
			r.waiting(root.Key)
			for _, edit := range tc.edits {
				r.patch(root.Key, asPerson, edit)
				time.Sleep(pause)
			}
			early := launchesOfIssue(r, root.Key)
			r.setStatus(holder.Key, "backlog")
			from := time.Now()
			started := testwait.Holds(90*time.Second, testwait.Poll, func() bool { return launchesOfIssue(r, root.Key) > early })
			t.Logf("T8526|LIVE|label|%s with %s between|launched before the slot was free %d|started %t after %s|%s", tc.name, pause, early, started,
				time.Since(from).Round(100*time.Millisecond), r.shownAs(root.Key))
			if early != 0 || !started {
				t.Fatalf("T8526|LIVEBAD|%s with %s between: the waiting root did not start once the slot was free: %s", tc.name, pause, r.shownAs(root.Key))
			}
			holder = root
		}
	}
}
