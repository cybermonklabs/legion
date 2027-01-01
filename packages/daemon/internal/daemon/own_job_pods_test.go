package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var ownJobDeclared = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func ownJobLaunch(issue string) store.SavedTaskLaunch {
	return store.SavedTaskLaunch{
		TaskLaunch: claim.TaskLaunch{Issue: issue, Task: issue + "-t1", Attempt: "attempt-1", Launch: 2},
		Claim:      claim.Token("legion-legion-" + issue + "-tester"), Session: "ses_tester", ProcessGeneration: 3,
	}
}

// waitsOn is the workflow snapshot of the launch's issue holding the waits.
func waitsOn(launch store.SavedTaskLaunch, waits ...report.TaskWait) dispatch.WorkflowSnapshot {
	people := &dispatch.WorkflowPeople{}
	for _, wait := range waits {
		people.Waits = append(people.Waits, dispatch.WorkflowWait{ID: wait.ID, Current: wait.Current, TaskWait: &wait})
	}
	return dispatch.WorkflowSnapshot{
		Issue:    launch.Issue,
		Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, Current: true}},
		People:   people,
	}
}

// openWaitOf is an open declared wait of the launch's agent, whose own_job is ownJob.
func openWaitOf(launch store.SavedTaskLaunch, ownJob *bool) report.TaskWait {
	return report.TaskWait{ID: "wait-1", Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Session: launch.Session,
		WaitingOn: "its own test job", DeclaredAt: ownJobDeclared, WakeAt: ownJobDeclared.Add(time.Hour), OwnJob: ownJob, Current: true}
}

// The daemon's one read of own-job waits counts a wait only when it is current, its attempt, launch
// and session are an active launch's of the issue, and its own_job is true: own_job false (a wait on
// CI) and own_job not known let the pod sleep and the actor suspend. An issue the task reconcile has
// not read is held, since the daemon cannot tell that no agent in it waits.
//
// Controls: a read that ignores own_job holds the issue of the wait on CI and of the wait whose
// own_job is not known; a hold that ignores whether the issue was read lets the unread issue go.
func TestOwnJobPodsCountsOnlyAnOpenWaitForTheAgentsOwnJob(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	launch := ownJobLaunch("LEGION-401")
	for _, tc := range []struct {
		name string
		wait func(report.TaskWait) report.TaskWait // nil: the task reconcile has not read the issue
		held bool
	}{
		{"an issue the task reconcile has not read", nil, true},
		{"a wait for the agent's own job", func(w report.TaskWait) report.TaskWait { return w }, true},
		{"a wait on CI (own_job false)", func(w report.TaskWait) report.TaskWait { w.OwnJob = &no; return w }, false},
		{"a wait whose own_job is not known", func(w report.TaskWait) report.TaskWait { w.OwnJob = nil; return w }, false},
		{"a wait that is no longer current", func(w report.TaskWait) report.TaskWait { w.Current = false; return w }, false},
		{"a wait of another attempt", func(w report.TaskWait) report.TaskWait { w.Attempt = "attempt-0"; return w }, false},
		{"a wait of another launch", func(w report.TaskWait) report.TaskWait { w.Launch = 1; return w }, false},
		{"a wait of another session", func(w report.TaskWait) report.TaskWait { w.Session = "ses_earlier"; return w }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pods := &ownJobPods{}
			if tc.wait != nil {
				pods.read(waitsOn(launch, tc.wait(openWaitOf(launch, &yes))), []store.SavedTaskLaunch{launch})
			}
			if got := pods.holds(launch.Issue); got != tc.held {
				t.Errorf("holds(%s) with %s = %t, want %t", launch.Issue, tc.name, got, tc.held)
			}
		})
	}
}

// The read follows the task reconcile: an issue is held from its first read of an open own-job wait
// until the read that finds the wait ended, and an issue whose active launches hold none is not held.
//
// Control: a read that keeps the first answer of an issue holds it after its wait ended.
func TestOwnJobPodsFollowsEachReadOfTheIssue(t *testing.T) {
	t.Parallel()
	yes := true
	launch := ownJobLaunch("LEGION-402")
	pods := &ownJobPods{}
	if !pods.holds(launch.Issue) {
		t.Fatal("holds of an issue the task reconcile has not read = false, want true: the daemon cannot tell that no agent in it waits")
	}
	pods.read(waitsOn(launch, openWaitOf(launch, &yes)), []store.SavedTaskLaunch{launch})
	if !pods.holds(launch.Issue) {
		t.Fatal("holds after the read of an open own-job wait = false, want true")
	}
	ended := openWaitOf(launch, &yes)
	ended.Current = false
	pods.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
	if pods.holds(launch.Issue) {
		t.Fatal("holds after the read of the ended wait = true, want false: the pod may sleep and the actor suspend")
	}
	pods.read(waitsOn(launch, openWaitOf(launch, &yes)), nil)
	if pods.holds(launch.Issue) {
		t.Fatal("holds of an issue whose open wait names no active launch = true, want false")
	}
	other := ownJobLaunch("LEGION-403")
	pods.read(waitsOn(other), []store.SavedTaskLaunch{other})
	if pods.holds(other.Issue) {
		t.Fatal("holds of an issue with an active launch and no wait = true, want false")
	}
}
