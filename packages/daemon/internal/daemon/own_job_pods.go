package daemon

import (
	"slices"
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
//
// The wait holds the pod or actor that serves its launch: the one of the launch's claim, which for a task of another
// team is the team issue's, not the one of the issue that holds the wait. Each issue that the reconcile reads adds
// its own waits, so the waits of two issues that one actor serves hold it independently.
type ownJobPods struct {
	mu sync.Mutex
	// seen has each issue that the task reconcile read since the daemon started.
	seen map[string]bool
	// serving has, for each issue that the task reconcile read, the issues whose pod or actor serves a launch of it
	// with an open own-job wait, as the last read of it found them.
	serving map[string]map[string]bool
	// changed, when set, is told each read that changes what holds says of an issue, after the read: the quiet
	// decision arms or stops the issue's timer by it, so that it keeps no scan.
	changed func(issue string, held bool)
}

// read takes what the task reconcile read of the issue: its workflow's waits and its active task
// launches.
func (o *ownJobPods) read(snapshot dispatch.WorkflowSnapshot, launches []store.SavedTaskLaunch) {
	if o == nil {
		return
	}
	waits := snapshot.TaskWaits()
	serving := map[string]bool{}
	for _, launch := range launches {
		for _, wait := range waits {
			if ownJobWaitOf(wait, launch) {
				serving[servingIssue(snapshot.Issue, launch)] = true
			}
		}
	}
	o.mu.Lock()
	if o.seen == nil {
		o.seen, o.serving = map[string]bool{}, map[string]map[string]bool{}
	}
	affected := map[string]bool{snapshot.Issue: true}
	for issue := range o.serving[snapshot.Issue] {
		affected[issue] = true
	}
	for issue := range serving {
		affected[issue] = true
	}
	before := map[string]bool{}
	for issue := range affected {
		before[issue] = o.holdsLocked(issue)
	}
	o.seen[snapshot.Issue], o.serving[snapshot.Issue] = true, serving
	var flips []string
	for issue := range affected {
		if o.holdsLocked(issue) != before[issue] {
			flips = append(flips, issue)
		}
	}
	changed := o.changed
	held := map[string]bool{}
	for _, issue := range flips {
		held[issue] = o.holdsLocked(issue)
	}
	o.mu.Unlock()
	if changed == nil {
		return
	}
	slices.Sort(flips)
	for _, issue := range flips {
		changed(issue, held[issue])
	}
}

// servingIssue is the issue whose pod or actor serves the launch: the one of its claim, or source when the claim
// names none.
func servingIssue(source string, launch store.SavedTaskLaunch) string {
	if issue, ok := launch.Claim.Issue(); ok && issue != "" {
		return issue
	}
	return source
}

// onChange sets the function that each read which changes what holds says is told of it.
func (o *ownJobPods) onChange(changed func(issue string, held bool)) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.changed = changed
}

func ownJobWaitOf(wait report.TaskWait, launch store.SavedTaskLaunch) bool {
	return wait.Current && wait.OwnJob != nil && *wait.OwnJob &&
		wait.Attempt == launch.Attempt && wait.Launch == launch.Launch && wait.Session == launch.Session
}

// holds says whether an agent in the issue's pod or actor waits for its own job, in a launch of the issue or of
// another issue that the actor serves. An issue that the task reconcile has not read since the daemon started is
// held too, since the daemon cannot tell that no agent in it waits.
func (o *ownJobPods) holds(issue string) bool {
	if o == nil {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.holdsLocked(issue)
}

func (o *ownJobPods) holdsLocked(issue string) bool {
	if !o.seen[issue] {
		return true
	}
	for _, serving := range o.serving {
		if serving[issue] {
			return true
		}
	}
	return false
}
