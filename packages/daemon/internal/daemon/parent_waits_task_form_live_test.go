//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestParentWaitsTemplate runs parent-waits.sh's cases from the driver: the script runs this test, and this test
// runs the script again with LEGION_E2E_PARENT_WAITS_SCRIPT set, holding a migrated daemon database template for as
// long as the cases run.
func TestParentWaitsTemplate(t *testing.T) {
	t.Parallel()
	script := os.Getenv("LEGION_E2E_PARENT_WAITS_SCRIPT")
	if script == "" {
		t.Skip("parent-waits.sh owns this fixture")
	}
	args := []string{script}
	if part := os.Getenv("LEGION_E2E_PARENT_WAITS_PART"); part != "" {
		args = append(args, part)
	}
	cmd := exec.CommandContext(t.Context(), "bash", args...)
	cmd.Env = append(os.Environ(), "LEGION_E2E_PARENT_WAITS_TEMPLATE="+testpg.PreparedName(t))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run parent waits cases: %v", err)
	}
}

// taskFormHold is how long a case watches the parent after a change of its child: several admission passes and task
// reconciles of the daemon.
const taskFormHold = 15 * time.Second

// TestParentWaitsTaskFormLive is the parent-waits proof on task-form plans (rulings Main 09:15:11Z, 09:19:12Z and
// 13:01:11Z). Dispatch's plan registration selects each parent's plan, whose task delegated names the child by
// child_issue.
//
//nolint:paralleltest // parent-waits.sh gives the test its evidence directory and live services.
func TestParentWaitsTaskFormLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("parent-waits.sh supplies the live services")
	}
	t.Run("verified-close-then-person-reopen", taskFormVerifiedCloseThenReopen)
	t.Run("session-reopen-before-merge", taskFormSessionReopenBeforeMerge)
	t.Run("manual-close", taskFormManualClose)
	t.Run("reopen-closed-child", taskFormReopenClosedChild)
}

type taskForm struct {
	*composedOutside
	parent, child scratchIssue
	listener      *statesListener
	childPull     composedPull
	parentPull    composedPull
	waitingRole   claim.Role
}

// newTaskForm makes a parent and its child in Dispatch and selects their task-form plans through Dispatch's plan
// registration. The parent's task delegated names the child by child_issue and its task waiting needs delegated.
// With parentDelivers the parent's own work is own, a merging task on a pull request of its own, and own-check, a
// check that needs it, and waiting is an implementer; otherwise the parent's own work is unrelated and waiting is a
// tester. With childDelivers the child's plan merges its work on a pull request and checks it, so Dispatch can verify
// its close; otherwise the child's plan is one task that merges nothing.
func newTaskForm(t *testing.T, name string, parentDelivers, childDelivers bool) *taskForm {
	t.Helper()
	f := newComposedOutside(t, name)
	c := &taskForm{composedOutside: f, waitingRole: claim.RoleTester}
	c.parent = f.issue(f.home, "Parent whose task delegates to its child", "backlog", "")
	c.child = f.issue(f.home, "Child that a task of its parent delegates to", "backlog", c.parent.Key)
	f.readClose("verified-close-route", c.child.Key)
	c.listener = f.deliveryListener()
	delegated := map[string]any{"id": "delegated", "role": "implementer", "child_issue": c.child.Key, "merges": false}
	var tasks []map[string]any
	if parentDelivers {
		c.parentPull = f.openDeliveryPull(c.listener, c.parent.Key, "parent-own", "main")
		c.waitingRole = claim.RoleImplementer
		tasks = append(composedDeliveryTasks(c.parentPull, "own", "own-check"), delegated, composedOutsideTask("waiting", "delegated"))
	} else {
		tasks = []map[string]any{composedOutsideTask("unrelated"), delegated, composedTaskAs("waiting", "tester", "delegated")}
	}
	var markdown strings.Builder
	for _, task := range tasks {
		id := task["id"].(string)
		if id == "delegated" {
			markdown.WriteString(`:::plan_task{#delegated issue="dispatch://` + c.child.Key + `"}` + "\nThe child's work.\n:::\n\n")
			continue
		}
		markdown.WriteString(":::plan_task{#" + id + "}\nPerform " + id + ".\n:::\n\n")
	}
	doc := f.home.uploadDocument(c.parent.Key, "plan.md", markdown.String())
	f.selectAs("parent-plan", composedTeam{rig: f.home}, c.parent.Key, uuid.NewString(), composedPlanBody("owner", doc, 1, tasks...), http.StatusOK)
	if childDelivers {
		c.childPull = f.openDeliveryPull(c.listener, c.child.Key, "delegated-child", "main")
		f.ownerPlan("child-plan", c.child.Key, f.document(c.child.Key, "work", "check"), 1, composedDeliveryTasks(c.childPull, "work", "check")...)
	} else {
		f.ownerPlan("child-plan", c.child.Key, f.document(c.child.Key, "work"), 1, composedOutsideTask("work"))
	}
	t.Logf("parent %s, child %s", c.parent.Key, c.child.Key)
	return c
}

func (c *taskForm) admit() {
	c.t.Helper()
	c.home.boot()
	c.admitWithApprovedSpec(c.home, c.parent)
	c.admitPlannedChild(c.home, c.child)
}

// The child's merge applies, the daemon closes the finished child and Dispatch verifies that close (S's order: the
// driver reads the daemon's close and drives none), and then a person reopens it: the next change starts after the
// merge. The parent's waiting starts only on the verified close; then the reopen, and a replay of its event, stop
// neither waiting, which was running when the child reopened (R22), nor unrelated, and the parent's close stays
// refused for the open child.
func taskFormVerifiedCloseThenReopen(t *testing.T) {
	c := newTaskForm(t, "task-form-verified-close-then-reopen", false, true)
	c.admit()
	unrelated := c.started("unrelated-start", c.parent.Key, "unrelated", claim.RoleImplementer)
	work := c.started("child-work-start", c.child.Key, "work", claim.RoleImplementer)
	c.waits("child-open")
	c.childBlocksClose("child-open")
	c.reportChild(work)
	c.passDeliveryCheck(c.childPull, "check")
	c.landDeliveryPull(c.listener, "child-protected", c.childPull, true)
	c.noteChild("child-merged")
	evidence := c.daemonClosed("child-verified-close", c.child.Key)
	c.works("child-closed", unrelated, "unrelated", claim.RoleImplementer)
	waiting := c.worker(c.home, c.parent.Key, claim.RoleTester)
	resumed := c.workflow("waiting-after-verified-close", c.parent.Key)
	c.assertStart(waiting, c.parent.Key, resumed.slot(t, "waiting"))
	assertComposedChildInput(t, resumed, waiting, c.child.Key, evidence)
	reopened := c.moves("child-reopened", c.child.Key, "todo", asPerson)
	c.noteChild("child-reopened")
	c.works("child-reopened", waiting, "waiting", claim.RoleTester)
	c.works("child-reopened", unrelated, "unrelated", claim.RoleImplementer)
	c.childBlocksClose("child-reopened")
	c.replay("child-reopen-replayed", reopened)
	c.works("child-reopen-replayed", waiting, "waiting", claim.RoleTester)
	c.works("child-reopen-replayed", unrelated, "unrelated", claim.RoleImplementer)
	c.childBlocksClose("child-reopen-replayed")
	c.noteChild("child-reopen-replayed")
}

// A session that is not the daemon's moves the child to todo after its work report and before its merge, so the
// todo's event names no person and no daemon, and the merge arrives after it. Neither starts waiting or stops
// unrelated, and the parent's close stays refused; waiting starts only on the child's verified close.
func taskFormSessionReopenBeforeMerge(t *testing.T) {
	c := newTaskForm(t, "task-form-session-reopen-before-merge", false, true)
	c.admit()
	unrelated := c.started("unrelated-start", c.parent.Key, "unrelated", claim.RoleImplementer)
	work := c.started("child-work-start", c.child.Key, "work", claim.RoleImplementer)
	c.reportChild(work)
	c.passDeliveryCheck(c.childPull, "check")
	moved := c.moves("child-todo-by-session", c.child.Key, "todo", asSession)
	c.noteChild("child-todo-by-session")
	c.waits("child-todo-by-session")
	c.works("child-todo-by-session", unrelated, "unrelated", claim.RoleImplementer)
	c.childBlocksClose("child-todo-by-session")
	c.replay("child-todo-replayed", moved)
	c.landDeliveryPull(c.listener, "child-protected", c.childPull, true)
	c.noteChild("child-merged-after-todo")
	c.waits("child-merged-after-todo")
	c.works("child-merged-after-todo", unrelated, "unrelated", claim.RoleImplementer)
	c.childBlocksClose("child-merged-after-todo")
	evidence := c.verifyClose(composedTeam{rig: c.home, issue: c.child.Key})
	waiting := c.worker(c.home, c.parent.Key, claim.RoleTester)
	resumed := c.workflow("waiting-after-verified-close", c.parent.Key)
	c.assertStart(waiting, c.parent.Key, resumed.slot(t, "waiting"))
	assertComposedChildInput(t, resumed, waiting, c.child.Key, evidence)
}

// A person closes the child by hand (Main 13:01:11Z, R10, R22). The parent's close passes the child-status rule, the
// delegated task stays incomplete, so waiting does not start, and the parent's close still needs its own delivery
// (R51) and its own check's pass (R22).
func taskFormManualClose(t *testing.T) {
	c := newTaskForm(t, "task-form-manual-close", true, false)
	c.admit()
	own := c.started("own-start", c.parent.Key, "own", claim.RoleImplementer)
	work := c.started("child-work-start", c.child.Key, "work", claim.RoleImplementer)
	before := c.childBlocksClose("child-open")
	ownBefore := taskFormOwnBlockers(before)
	if len(ownBefore) == 0 {
		t.Fatalf("UNKNOWN: the parent's close basis names no undelivered or unchecked work of its own: %+v", before)
	}
	head := c.gitHome.Commit(t, "manual-close-child", map[string]string{"child.txt": "child\n"}, "Delegated child work")
	c.completed("child-work-report", c.child.Key, work, c.report(work, report.Facts{Summary: "Delegated child work", Commit: head, Body: `{}`}))
	c.moves("child-manually-closed", c.child.Key, "done", asPerson)
	if closed := c.readClose("child-manual-close", c.child.Key); closed.State != "closed" ||
		closed.Disposition != nil && *closed.Disposition == "verified" {
		t.Fatalf("the person's move of %s to done = close state %+v; want closed and not verified", c.child.Key, closed)
	}
	after := c.readClose("child-manually-closed-parent-basis", c.parent.Key)
	if after.State != "open" || slices.ContainsFunc(after.Blockers, func(b composedCloseBlocker) bool { return b.Rule == "CLOSE_CHILD_OPEN" }) {
		t.Fatalf("after the manual close of %s the parent's close basis = %+v; want it open with no CLOSE_CHILD_OPEN", c.child.Key, after)
	}
	if ownAfter := taskFormOwnBlockers(after); !slices.Equal(ownAfter, ownBefore) {
		t.Fatalf("the manual close of %s changed the parent's own close evidence: blockers %q before, %q after; want them unchanged",
			c.child.Key, ownBefore, ownAfter)
	}
	c.waits("child-manually-closed")
	c.works("child-manually-closed", own, "own", claim.RoleImplementer)
	c.refusedClose("child-manually-closed", after.Blockers[0].Rule)
	c.completed("own-report", c.parent.Key, own, c.report(own, report.Facts{Summary: "The parent's own work",
		Commit: c.parentPull.head, PullRequest: c.parentPull.result(), Body: `{}`}))
	c.landDeliveryPull(c.listener, "parent-protected", c.parentPull, true)
	merged := c.readClose("parent-merged-basis", c.parent.Key)
	if merged.State != "open" || !slices.ContainsFunc(merged.Blockers, func(b composedCloseBlocker) bool { return b.Rule == "CLOSE_CHECK_PENDING" }) {
		t.Fatalf("with its own check unpassed and its child closed by hand, the parent's close basis = %+v; want CLOSE_CHECK_PENDING", merged)
	}
	c.refusedClose("parent-merged", merged.Blockers[0].Rule)
	c.waits("parent-merged")
}

// Dispatch verifies the child's close and then the parent's; a person reopens the child. In a project of
// DISPATCH_PARENT_STATUS_RULE_PROJECTS the reopen moves the closed parent to in_progress in the same write (R41), the
// parent's close is refused for the open child again, and the daemon runs none of the parent's completed work again.
// The one launch it may add is the retro that the delivery of own owes (Dispatch's generated/retro/<generation>/<own's
// key> slot, one per delivering task: workflowstore/task_generated_roles.go:55-59), which no reopen cancels.
func taskFormReopenClosedChild(t *testing.T) {
	c := newTaskForm(t, "task-form-reopen-closed-child", true, true)
	c.board.env = append(c.board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+c.home.cfg.Project)
	c.board.stop()
	c.board.start()
	c.admit()
	own := c.started("own-start", c.parent.Key, "own", claim.RoleImplementer)
	work := c.started("child-work-start", c.child.Key, "work", claim.RoleImplementer)
	c.reportChild(work)
	c.passDeliveryCheck(c.childPull, "check")
	c.landDeliveryPull(c.listener, "child-protected", c.childPull, true)
	evidence := c.verifyClose(composedTeam{rig: c.home, issue: c.child.Key})
	waiting := c.worker(c.home, c.parent.Key, claim.RoleImplementer, own.start.Claim)
	resumed := c.workflow("waiting-after-verified-close", c.parent.Key)
	c.assertStart(waiting, c.parent.Key, resumed.slot(t, "waiting"))
	assertComposedChildInput(t, resumed, waiting, c.child.Key, evidence)
	head := c.gitHome.Commit(t, "parent-waiting", map[string]string{"waiting.txt": "waiting\n"}, "The parent's use of the child's result")
	c.completed("waiting-report", c.parent.Key, waiting, c.report(waiting, report.Facts{Summary: "Used the child's result", Commit: head, Body: `{}`}))
	c.completed("own-report", c.parent.Key, own, c.report(own, report.Facts{Summary: "The parent's own work",
		Commit: c.parentPull.head, PullRequest: c.parentPull.result(), Body: `{}`}))
	c.passDeliveryCheck(c.parentPull, "own-check")
	c.landDeliveryPull(c.listener, "parent-protected", c.parentPull, true)
	c.verifyClose(composedTeam{rig: c.home, issue: c.parent.Key})
	if status := c.home.issue(c.parent.Key).Status; status != "done" {
		t.Fatalf("the parent's verified close left it %s; want done", status)
	}
	launched := c.taskLaunches(c.parent.Key)
	newest := c.newestOf(c.child.Key)
	c.home.setStatus(c.child.Key, "todo")
	if status := c.home.issue(c.parent.Key).Status; status != "in_progress" {
		t.Fatalf("right after the person's reopen of %s returned, its closed parent stands %s; want in_progress in the same write (R41)", c.child.Key, status)
	}
	c.appliedMove("child-reopened", c.child.Key, "todo", asPerson, newest)
	c.noteChild("child-reopened")
	composedCapture(t, c.name+"-child-reopened-parent-workflow.json", c.workflow("child-reopened-parent", c.parent.Key))
	c.childBlocksClose("child-reopened")
	ownKey := c.workflow("child-reopened-own", c.parent.Key).slot(t, "own").Key
	owedRetro := func(launch string) bool {
		task := launch[:strings.LastIndex(launch, "/")]
		return strings.HasPrefix(task, "generated/retro/") && strings.HasSuffix(task, "/"+ownKey)
	}
	retros := func() []string {
		var found []string
		for _, launch := range c.taskLaunches(c.parent.Key) {
			if owedRetro(launch) {
				found = append(found, launch)
			}
		}
		return found
	}
	c.holds(func() {
		var again []string
		for _, launch := range c.taskLaunches(c.parent.Key) {
			if !slices.Contains(launched, launch) && !owedRetro(launch) {
				again = append(again, launch)
			}
		}
		if len(again) != 0 || len(retros()) > 1 {
			t.Fatalf("after the reopen of %s the daemon launched %q for the parent (%q before) and the retro of own %d times; want no task of the plan run again and at most the one retro the delivery of own owes",
				c.child.Key, again, launched, len(retros()))
		}
	})
	if owed := retros(); len(owed) != 1 {
		t.Fatalf("the parent's launches hold %d retros of own (%q); want the one generated/retro/…/%s launch the delivery of own owes", len(owed), owed, ownKey)
	}
}

// daemonClosed waits for the daemon's own close of issue, which Dispatch verified, and returns that close's event.
// S closes a finished child itself right after its merge (run s4tf-first3), so a case reads that close and drives none.
func (c *taskForm) daemonClosed(label, issue string) string {
	c.t.Helper()
	var closed composedCloseState
	testwait.WithinPolling(c.t, 2*time.Minute, testwait.Poll, label+": the daemon's verified close of "+issue, func() bool {
		closed = c.readClose(label, issue)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(c.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil || closed.Request.Issue != issue ||
		closed.Request.Actor != actor || closed.Request.RequestID == "" ||
		closed.Request.Outcome != "closed" && closed.Request.Outcome != "already_closed" {
		c.t.Fatalf("%s: the close of %s = %+v; want the daemon's own verified close", label, issue, closed)
	}
	if closed.Request.Outcome == "already_closed" {
		return c.verifiedCloseEvent(issue, "", actor)
	}
	return c.verifiedCloseEvent(issue, closed.Request.RequestID, actor)
}

// holds runs check now and then once a second for taskFormHold; check fails the test itself.
func (c *taskForm) holds(check func()) {
	c.t.Helper()
	check()
	testwait.Holds(taskFormHold, time.Second, func() bool {
		check()
		return false
	})
}

func (c *taskForm) started(label, issue, task string, role claim.Role) composedWorker {
	c.t.Helper()
	worker := c.worker(c.home, issue, role)
	c.assertStart(worker, issue, c.workflow(label, issue).slot(c.t, task))
	return worker
}

func (c *taskForm) reportChild(work composedWorker) {
	c.t.Helper()
	receipt := c.report(work, report.Facts{Summary: "Delegated child work is ready", Commit: c.childPull.head,
		PullRequest: c.childPull.result(), Body: `{}`})
	c.completed("child-work-report", c.child.Key, work, receipt)
}

// waits holds, for taskFormHold, that the parent's task waiting, which needs the task delegated to the child, is
// neither ready nor started, and that the daemon launched no other worker of waiting's role for the parent.
func (c *taskForm) waits(label string) {
	c.t.Helper()
	launched := c.launchesOf(c.parent.Key, c.waitingRole)
	c.holds(func() {
		slot := c.workflow(label+"-waiting", c.parent.Key).slot(c.t, "waiting")
		if slot.Ready || slot.Attempt != "" {
			c.t.Fatalf("%s: the parent's task waiting, which needs the task delegated to %s, is ready %t with attempt %q; want it waiting for the child's verified close",
				label, c.child.Key, slot.Ready, slot.Attempt)
		}
		if got := c.launchesOf(c.parent.Key, c.waitingRole); got != launched {
			c.t.Fatalf("%s: the daemon launched %d %s workers for %s, %d before; want no start of waiting before the verified close of %s",
				label, got, c.waitingRole, c.parent.Key, launched, c.child.Key)
		}
	})
}

// works holds, for taskFormHold, that a started task keeps its attempt in Dispatch, that its launch neither ended
// nor was stopped, and that the daemon launched no other worker of its role for its issue.
func (c *taskForm) works(label string, worker composedWorker, task string, role claim.Role) {
	c.t.Helper()
	issue := worker.start.Issue
	launched := c.launchesOf(issue, role)
	built := c.streams[c.home]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	c.holds(func() {
		launch, stopped, found := c.launchOf(worker)
		if !found {
			c.t.Fatalf("UNKNOWN: %s: the fixture holds no launch of %s attempt %s on claim %s", label, task, worker.start.Attempt, worker.start.Claim)
		}
		saved, recorded, err := launchStore.LatestTaskLaunch(c.t.Context(), issue, launch.task, launch.attempt)
		if err != nil {
			c.t.Fatal(err)
		}
		slot := c.workflow(label+"-"+task, issue).slot(c.t, task)
		got := c.launchesOf(issue, role)
		if stopped || !recorded || saved.EndedAt != nil || slot.Attempt != worker.start.Attempt || got != launched {
			c.t.Fatalf("%s: the task %s of %s = stopped %t, launch recorded %t ended at %v, attempt %q (it started on %q), %d %s launches (%d before); "+
				"want it still working on its attempt with no other launch", label, task, issue, stopped, recorded, saved.EndedAt,
				slot.Attempt, worker.start.Attempt, got, role, launched)
		}
	})
}

// childBlocksClose holds that the parent's close basis names its child under CLOSE_CHILD_OPEN and that Dispatch
// refuses the parent's close for it.
func (c *taskForm) childBlocksClose(label string) composedCloseState {
	c.t.Helper()
	state := c.readClose(label+"-parent-basis", c.parent.Key)
	if state.State != "open" || !slices.ContainsFunc(state.Blockers, func(b composedCloseBlocker) bool {
		return b.Rule == "CLOSE_CHILD_OPEN" && slices.Contains(b.Keys, c.child.Key)
	}) {
		c.t.Fatalf("%s: the parent's close basis = %+v; want it open with CLOSE_CHILD_OPEN naming %s", label, state, c.child.Key)
	}
	c.refusedClose(label, "CLOSE_CHILD_OPEN")
	return state
}

// refusedClose holds that Dispatch refuses the daemon's close of the parent with code and leaves it open.
func (c *taskForm) refusedClose(label, code string) {
	c.t.Helper()
	team := composedTeam{rig: c.home, issue: c.parent.Key}
	for try := range 8 {
		state := c.readClose(fmt.Sprintf("%s-parent-close-basis-%d", label, try+1), c.parent.Key)
		if state.State != "open" {
			c.t.Fatalf("%s: the parent's close state = %+v; want open", label, state)
		}
		refusal := c.closeRequest(fmt.Sprintf("%s-parent-close-%d", label, try+1), team, state, uuid.NewString(), http.StatusConflict)
		if refusal.Code != nil && *refusal.Code == "CLOSE_REVISION_STALE" {
			continue
		}
		if refusal.Outcome != "refused" || refusal.Code == nil || *refusal.Code != code {
			c.t.Fatalf("%s: Dispatch answered the parent's close with %+v; want refused %s", label, refusal, code)
		}
		if after := c.readClose(label+"-parent-still-open", c.parent.Key); after.State != "open" || after.Disposition != nil {
			c.t.Fatalf("%s: the refused close changed the parent's close state to %+v", label, after)
		}
		return
	}
	c.t.Fatalf("UNKNOWN: %s: the parent's revision moved under each of eight close requests", label)
}

func taskFormOwnBlockers(state composedCloseState) []string {
	var own []string
	for _, b := range state.Blockers {
		if b.Rule != "CLOSE_CHILD_OPEN" {
			own = append(own, b.Rule+" "+strings.Join(b.Keys, ","))
		}
	}
	return own
}

func (c *taskForm) newestOf(key string) int64 {
	c.t.Helper()
	var newest int64
	for _, event := range c.home.issueEvents(key) {
		newest = max(newest, event.ID)
	}
	return newest
}

// moves writes a status of key in Dispatch as identity and returns Dispatch's event of it once the daemon applied it.
func (c *taskForm) moves(label, key, status string, identity scratchIdentity) scratchEvent {
	c.t.Helper()
	newest := c.newestOf(key)
	if identity == asPerson {
		c.home.setStatus(key, status)
	} else {
		c.home.patch(key, identity, map[string]any{"status": status})
	}
	return c.appliedMove(label, key, status, identity, newest)
}

func (c *taskForm) appliedMove(label, key, status string, identity scratchIdentity, after int64) scratchEvent {
	c.t.Helper()
	var moved scratchEvent
	for _, event := range c.home.issueEvents(key) {
		if event.ID > after && event.status() == status {
			moved = event
		}
	}
	if moved.ID == 0 {
		c.t.Fatalf("UNKNOWN: %s: Dispatch's event log of %s holds no move to %s after event %d", label, key, status, after)
	}
	if person := moved.Actor.Kind == "user"; person != (identity == asPerson) {
		c.t.Fatalf("UNKNOWN: %s: Dispatch's event %s of the move of %s to %s names the actor %+v; want %s", label, moved.factID(), key, status, moved.Actor, identity)
	}
	composedCapture(c.t, c.name+"-"+label+"-event.json", moved)
	c.home.applied(moved)
	return moved
}

// replay publishes Dispatch's stored notification of event again on each subject whose newest message it is.
func (c *taskForm) replay(label string, event scratchEvent) {
	c.t.Helper()
	ctx := c.t.Context()
	js, err := jetstream.New(testnats.Connect(c.t, c.home.cfg.NatsURLs[0]))
	if err != nil {
		c.t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		c.t.Fatal(err)
	}
	var subjects []string
	for _, subject := range []string{dispatchSubject(c.child.Key, event.Type), dispatchSubject(c.home.cfg.Project+"."+c.child.Key, event.Type)} {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
			continue
		}
		if _, err := js.Publish(ctx, subject, message.Data); err != nil {
			c.t.Fatal(err)
		}
		subjects = append(subjects, subject)
	}
	if len(subjects) == 0 {
		c.t.Fatalf("UNKNOWN: %s: no subject's newest message is Dispatch's event %s of %s", label, event.factID(), c.child.Key)
	}
	c.t.Logf("%s: published Dispatch's event %s of %s again on %q", label, event.factID(), c.child.Key, subjects)
}

func (c *taskForm) launchesOf(issue string, role claim.Role) int {
	count := 0
	for _, launch := range c.workerRuntimes[c.home].launchesFor(issue) {
		if launch.spec.Role == role {
			count++
		}
	}
	return count
}

// taskLaunches names each launch of a task of issue that the daemon made, as task/attempt.
func (c *taskForm) taskLaunches(issue string) []string {
	var tasks []string
	for _, launch := range c.workerRuntimes[c.home].launchesFor(issue) {
		if launch.task != "" {
			tasks = append(tasks, launch.task+"/"+launch.attempt)
		}
	}
	return tasks
}

func (c *taskForm) launchOf(worker composedWorker) (composedLaunch, bool, bool) {
	rt := c.workerRuntimes[c.home]
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var launch composedLaunch
	var stopped, found bool
	for _, candidate := range rt.launches {
		if candidate.spec.Claim != worker.start.Claim || candidate.attempt != worker.start.Attempt || candidate.locator.Incarnation == "" {
			continue
		}
		p := rt.processes[composedProcessOf(candidate.locator)]
		launch, stopped, found = *candidate, p != nil && (p.stopping || p.stopped), true
	}
	return launch, stopped, found
}

// noteChild logs and keeps the daemon's record of the child, which shows whether a next change of it started.
func (c *taskForm) noteChild(label string) {
	c.t.Helper()
	issue := c.home.record(c.child.Key)
	c.t.Logf("%s: the daemon's record of %s: phase %v, generation %v, next change %v, next changes %v, on a next change %t",
		label, c.child.Key, issue.Phase, issue.Generation, issue.NextChange, issue.NextChanges, record.OnNextChange(issue))
	composedCapture(c.t, c.name+"-"+label+"-child-record.json", issue)
}
