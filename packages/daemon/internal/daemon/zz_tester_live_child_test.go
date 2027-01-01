//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func architectLaunches(r *personHandoverRig, key string) int {
	n := 0
	for _, call := range r.rt.Calls() {
		if issue, ok := call.Spec.Claim.Issue(); ok && issue == key && call.Spec.Role == claim.RoleArchitect && (call.Method == "Spawn" || call.Method == "Resume") {
			n++
		}
	}
	return n
}

func gateRefusals(r *personHandoverRig, key string) []string {
	var lines []string
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.Contains(line, "readmission no longer holds for root "+key) || strings.Contains(line, "ended the readmission of root "+key) {
			lines = append(lines, line)
		}
	}
	return lines
}

// standingStart waits for a start of the architect that the daemon's gate lets through, and that it still has not refused 5 s later.
func standingStart(r *personHandoverRig, key string, launches, refusals int) bool {
	return testwait.Holds(90*time.Second, testwait.Poll, func() bool { return architectLaunches(r, key) > launches }) &&
		!testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(gateRefusals(r, key)) > refusals })
}

func startsOf(r *personHandoverRig, key string) string {
	var out []string
	for _, call := range r.rt.Calls() {
		if issue, ok := call.Spec.Claim.Issue(); ok && issue == key {
			out = append(out, fmt.Sprintf("%s %s %d", call.Method, call.Spec.Role, call.Spec.Generation))
		}
	}
	refused := gateRefusals(r, key)
	for i := range refused {
		refused[i] = refused[i][:min(len(refused[i]), 420)]
	}
	return strings.Join(out, ", ") + " | refused: " + strings.Join(refused, " ## ")
}

func gateReads(f *composedOutside, r *personHandoverRig, key string) string {
	r.t.Helper()
	var answer struct {
		Revision int64           `json:"revision"`
		Parent   json.RawMessage `json:"parent"`
	}
	if err := json.Unmarshal(f.call(fmt.Sprintf("gate-%s-%d", key, time.Now().UnixNano()), http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, http.StatusOK), &answer); err != nil {
		r.t.Fatal(err)
	}
	var tree, state string
	var generation, serving int64
	if err := r.pool.QueryRow(r.t.Context(), `select tree, state, generation, serving_generation from claims where issue = $1 and role = 'architect'`, key).
		Scan(&tree, &state, &generation, &serving); err != nil {
		r.t.Fatal(err)
	}
	got := r.record(key)
	return fmt.Sprintf("%s: Dispatch's parent %s at revision %d; claim tree %s, %s, generation %d, serving %d; record readmitted generation %d at %d, closed on checks %t; the gate refused it %d times for the readmission",
		key, answer.Parent, answer.Revision, tree, state, generation, serving, got.ReadmittedGeneration, got.ReadmittedSeq, got.ClosedOnChecksAt != nil,
		len(gateRefusals(r, key)))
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
		before, refused := architectLaunches(r, child.Key), len(gateRefusals(r, child.Key))
		r.setStatus(child.Key, "todo")
		from := time.Now()
		started := standingStart(r, child.Key, before, refused)
		took := time.Since(from).Round(100 * time.Millisecond)
		above := launchesOfIssue(r, parent.Key)
		t.Logf("T8526|LIVE|child|%d child set to todo alone, started %t after %s|%s|%s", n, started, took, r.shownAs(parent.Key), r.shownAs(child.Key))
		t.Logf("T8526|LIVE|gate|%d after the child's todo|%s", n, gateReads(f, r, child.Key))
		t.Logf("T8526|LIVE|starts|%d after the child's todo|%s", n, startsOf(r, child.Key))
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
		r.patch(child.Key, asPerson, map[string]any{"labels": []string{}})
		off := testwait.Holds(60*time.Second, testwait.Poll, func() bool { return !record.InWorkflow(r.record(child.Key)) })
		before, refused = architectLaunches(r, child.Key), len(gateRefusals(r, child.Key))
		r.setStatus(child.Key, "backlog")
		r.patch(child.Key, asPerson, map[string]any{"labels": []string{"legion"}, "status": "todo"})
		from = time.Now()
		started = standingStart(r, child.Key, before, refused)
		t.Logf("T8526|LIVE|child|%d bound root without its label, stopped %t; label and todo back, started %t after %s|%s|%s", n, off, started,
			time.Since(from).Round(100*time.Millisecond), r.shownAs(parent.Key), r.shownAs(child.Key))
		t.Logf("T8526|LIVE|gate|%d after the label and the todo|%s", n, gateReads(f, r, child.Key))
		t.Logf("T8526|LIVE|starts|%d after the label and the todo|%s", n, startsOf(r, child.Key))
		if !off || !started {
			t.Errorf("T8526|LIVEBAD|%d the root that a plan binds did not start within 90 s of its label and a todo: %s", n, r.shownAs(child.Key))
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
			early := architectLaunches(r, root.Key)
			r.setStatus(holder.Key, "backlog")
			from := time.Now()
			started := standingStart(r, root.Key, early, len(gateRefusals(r, root.Key)))
			t.Logf("T8526|LIVE|label|%s with %s between|launched before the slot was free %d|started %t after %s|%s", tc.name, pause, early, started,
				time.Since(from).Round(100*time.Millisecond), r.shownAs(root.Key))
			if early != 0 || !started {
				t.Fatalf("T8526|LIVEBAD|%s with %s between: the waiting root did not start once the slot was free: %s", tc.name, pause, r.shownAs(root.Key))
			}
			holder = root
		}
	}
}
