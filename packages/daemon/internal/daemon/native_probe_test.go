package daemon

// Scratch runtime probes (INFRA-9179, DroppingRig3). Not for merge. Each probe runs a red
// reconcile-rig behaviour through the native issue worker production always wires, and logs
// what native custody does. A probe fails when native custody does not deliver the behaviour.

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func probeUntil(within time.Duration, done func() bool) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if done() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return done()
}

func probeRecord(t *testing.T, rig *issueReconcileRig, key string) string {
	t.Helper()
	got := readIssue(t, rig.w.pool, key)
	if got == nil {
		return "no record"
	}
	return fmt.Sprintf("%v/%s gen %d dispatch %s@%d stoppedBy %q", got.Phase, got.Status, got.Generation, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy)
}

func TestProbeNativeLinks(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	t.Run("control: the link received by the issue worker, no read before it", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.refresh(t)
		event := rig.client.linkPullRequest(t, reconcileRunning, link)
		rig.receiveWithTaskWorker(t, event)
		probeUntil(3*time.Second, func() bool { return len(linksOf(t, rig, reconcileRunning)) == 1 })
		rig.settleTaskAdmission(t)
		got := linksOf(t, rig, reconcileRunning)
		t.Logf("PROBE links control: links %+v, record %s", got, probeRecord(t, rig, reconcileRunning))
		if len(got) != 1 || got[0] != want {
			t.Errorf("PROBE links control: native custody took links %+v from the received link event, want %+v", got, want)
		}
	})
	t.Run("the link then a person's todo, both received, no read before them", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.refresh(t)
		linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
		todoEvent := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		rig.receiveWithTaskWorker(t, linkEvent)
		rig.receiveWithTaskWorker(t, todoEvent)
		probeUntil(3*time.Second, func() bool { return len(linksOf(t, rig, reconcileRunning)) == 1 })
		rig.settleTaskAdmission(t)
		got := linksOf(t, rig, reconcileRunning)
		t.Logf("PROBE links lifecycle: links %+v, record %s", got, probeRecord(t, rig, reconcileRunning))
		if len(got) != 1 || got[0] != want {
			t.Errorf("PROBE links lifecycle: native custody took links %+v from the received todo, want %+v", got, want)
		}
	})
	t.Run("control: the read of the row alone, no event", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.refresh(t)
		rig.client.linkPullRequest(t, reconcileRunning, link)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
		probeUntil(3*time.Second, func() bool { return len(linksOf(t, rig, reconcileRunning)) == 1 })
		rig.settleTaskAdmission(t)
		got := linksOf(t, rig, reconcileRunning)
		t.Logf("PROBE links row read: links %+v, record %s", got, probeRecord(t, rig, reconcileRunning))
		if len(got) != 1 || got[0] != want {
			t.Errorf("PROBE links row read: native custody took links %+v from the gap read of the row, want %+v", got, want)
		}
	})
	later := map[string]func(*testing.T, *issueReconcileRig) intake.DispatchIssue{
		"level": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
		},
		"stale": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		},
	}
	for _, read := range []string{"level", "stale"} {
		t.Run("the gap read then both events received, "+read, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			rig.refresh(t)
			linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
			laterEvent := later[read](t, rig)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			probeUntil(3*time.Second, func() bool {
				got := readIssue(t, rig.w.pool, reconcileRunning)
				return got != nil && got.LastDispatchSeq == 3
			})
			rig.settleTaskAdmission(t)
			t.Logf("PROBE links %s after the read: links %+v, record %s", read, linksOf(t, rig, reconcileRunning), probeRecord(t, rig, reconcileRunning))
			rig.receiveWithTaskWorker(t, linkEvent)
			rig.receiveWithTaskWorker(t, laterEvent)
			probeUntil(3*time.Second, func() bool { return len(linksOf(t, rig, reconcileRunning)) == 1 })
			rig.settleTaskAdmission(t)
			got := linksOf(t, rig, reconcileRunning)
			t.Logf("PROBE links %s after both events: links %+v, record %s", read, got, probeRecord(t, rig, reconcileRunning))
			if len(got) != 1 || got[0] != want {
				t.Errorf("PROBE links %s: native custody took links %+v, want %+v", read, got, want)
			}
		})
	}
}

func TestProbeNativeStoppedRootsTodo(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	type laterEdit struct {
		name, changed string
		edit          func(*dispatch.IssueSummary)
		stopsAgain    bool
	}
	for _, later := range []laterEdit{
		{name: "a retitle", changed: "title", edit: func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }},
		{name: "a person's in_progress", changed: "status", edit: func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }},
		{name: "a person's backlog again", changed: "status", edit: backlog, stopsAgain: true},
	} {
		for _, readFirst := range []bool{false, true} {
			name := "the todo and " + later.name + ", events alone"
			if readFirst {
				name = "the todo and " + later.name + ", the reconcile's read first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newIssueReconcileRig(t)
				rig.useTaskIssueWorker(t)
				rig.refresh(t)
				rig.receiveWithTaskWorker(t, rig.client.move(t, reconcileRunning, "status", backlog))
				rig.settleTaskAdmission(t)
				stopped := readIssue(t, rig.w.pool, reconcileRunning)
				t.Logf("PROBE stopped root %s: after the backlog: %s", name, probeRecord(t, rig, reconcileRunning))
				if stopped == nil || stopped.StoppedBy != reconcileRunning {
					t.Fatalf("PROBE premise: the person's backlog did not stop %s natively", reconcileRunning)
				}
				moved := rig.client.move(t, reconcileRunning, "status", todo)
				edited := rig.client.move(t, reconcileRunning, later.changed, later.edit)
				resumed := func() bool {
					got := readIssue(t, rig.w.pool, reconcileRunning)
					return got != nil && got.Generation == stopped.Generation+1
				}
				if readFirst {
					rig.w.wakeIssueReconcile(reconcileRunning)
					probeUntil(5*time.Second, resumed)
					rig.settleTaskAdmission(t)
					t.Logf("PROBE stopped root %s: after the read: %s (owed read %d)", name, probeRecord(t, rig, reconcileRunning), rig.owedTaskRead(reconcileRunning))
				}
				rig.receiveWithTaskWorker(t, moved)
				rig.receiveWithTaskWorker(t, edited)
				probeUntil(3*time.Second, resumed)
				rig.settleTaskAdmission(t)
				got := readIssue(t, rig.w.pool, reconcileRunning)
				t.Logf("PROBE stopped root %s: after the events: %s", name, probeRecord(t, rig, reconcileRunning))
				if got.Generation != stopped.Generation+1 || (got.StoppedBy != "") != later.stopsAgain {
					t.Errorf("PROBE stopped root %s: native left generation %d stopped by %q, want generation %d stopped again: %t",
						name, got.Generation, got.StoppedBy, stopped.Generation+1, later.stopsAgain)
				}
			})
		}
	}
}

func TestProbeNativeControllersTodo(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-962"
	for _, direct := range []bool{false, true} {
		for _, readFirst := range []bool{false, true} {
			how := "through the daemon"
			if direct {
				how = "its own"
			}
			name := "the controller's todo " + how + ", events alone"
			if readFirst {
				name = "the controller's todo " + how + ", the reconcile's read first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newIssueReconcileRig(t)
				putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: reconcileRunning, Parent: new(reconcileRunning), Project: "CAPTURE",
					Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
					LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				rig.client.mu.Lock()
				rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: child,
					Status: "in_progress", Rank: "C", Parent: new(reconcileRunning), LastSeq: 1})
				rig.client.mu.Unlock()
				rig.useTaskIssueWorker(t)
				rig.refresh(t)
				rig.receiveWithTaskWorker(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }))
				rig.receiveWithTaskWorker(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }))
				rig.settleTaskAdmission(t)
				stopped := readIssue(t, rig.w.pool, child)
				t.Logf("PROBE controller %s: child after the root's backlog and todo: %s; root %s", name, probeRecord(t, rig, child), probeRecord(t, rig, reconcileRunning))
				if stopped == nil || stopped.StoppedBy != reconcileRunning {
					t.Fatalf("PROBE premise: the root's backlog did not stop %s natively", child)
				}
				toTodo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
				var todoEvent intake.DispatchIssue
				if direct {
					todoEvent = rig.client.moveWith(t, child, "status", dispatch.Actor{Kind: "session", ID: "ses-controller"}, map[string]any{"status_role": "controller"}, toTodo)
				} else {
					recordOwnWriteIn(t, rig.w.pool, record.OwnWriteAsker{Issue: child, ReadingSeq: stopped.LastDispatchSeq, Status: "todo",
						Requester: claim.RoleController, Operation: "legion:set_status:" + child + ":controller-todo"})
					todoEvent = rig.client.moveBy(t, child, "status", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(child)}, toTodo)
				}
				edited := rig.client.move(t, child, "status", func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })
				resumed := func() bool {
					got := readIssue(t, rig.w.pool, child)
					return got != nil && got.Generation == stopped.Generation+1
				}
				if readFirst {
					rig.w.wakeIssueReconcile(child)
					probeUntil(5*time.Second, resumed)
					rig.settleTaskAdmission(t)
					t.Logf("PROBE controller %s: after the read: %s", name, probeRecord(t, rig, child))
				}
				rig.receiveWithTaskWorker(t, todoEvent)
				rig.receiveWithTaskWorker(t, edited)
				probeUntil(3*time.Second, resumed)
				rig.settleTaskAdmission(t)
				got := readIssue(t, rig.w.pool, child)
				t.Logf("PROBE controller %s: after the events: %s", name, probeRecord(t, rig, child))
				if got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
					t.Errorf("PROBE controller %s: native left %s generation %d stopped by %q, want generation %d and no stop",
						name, child, got.Generation, got.StoppedBy, stopped.Generation+1)
				}
			})
		}
	}
}
