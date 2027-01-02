package daemon

import (
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownJobPods is the daemon's one read of the agents that wait for their own job (OwnJobPods): for each
// issue, whether an agent in its pod or actor has an open declared wait for a job of its own. One rule
// holds a Legion v2 pod and an actor alike: the pod does not go to sleep and the actor does not
// suspend while such a wait is open, and both decisions read this.
//
// A wait counts when it is current, when its attempt, launch and session are those of a task launch
// of the issue that the daemon recorded and that has not ended, and when its own_job is true. A wait
// whose own_job is false waits on something else, such as CI, and one whose own_job is not known
// does not count either: the dispatch command always writes the field.
type ownJobPods struct {
	mu     sync.Mutex
	issues map[string]bool // whether each issue has an open own-job wait, as the task reconcile last read it
}

// read takes what the task reconcile read of the issue: its workflow's waits and its active task
// launches.
func (o *ownJobPods) read(snapshot dispatch.WorkflowSnapshot, launches []store.SavedTaskLaunch) {
	if o == nil {
		return
	}
	waits := snapshot.TaskWaits()
	open := false
	for _, launch := range launches {
		for _, wait := range waits {
			if ownJobWaitOf(wait, launch) {
				open = true
			}
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.issues == nil {
		o.issues = map[string]bool{}
	}
	o.issues[snapshot.Issue] = open
}

func ownJobWaitOf(wait report.TaskWait, launch store.SavedTaskLaunch) bool {
	return wait.Current && wait.OwnJob != nil && *wait.OwnJob &&
		wait.Attempt == launch.Attempt && wait.Launch == launch.Launch && wait.Session == launch.Session
}

// holds says whether an agent in the issue's pod or actor waits for its own job. An issue that the
// task reconcile has not read since the daemon started is held too, since the daemon cannot tell
// that no agent in it waits.
func (o *ownJobPods) holds(issue string) bool {
	if o == nil {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	open, read := o.issues[issue]
	return open || !read
}
