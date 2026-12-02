package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const taskBranchPodWaitPrefix = "start waits for its pod: "

// waitForTaskBranchPod runs before a start can create a claim or deliver its
// task. The update sweep uses the UID to replace only the pod we read here.
func (r *outbox) waitForTaskBranchPod(issue string, start record.SuperviseRequest) error {
	if start.Branch == "" {
		return nil
	}
	reader, ok := r.supervisor.deps.Runtime.(interface{ TaskBranchPod(string) (string, bool) })
	if !ok {
		return nil
	}
	pod, other := reader.TaskBranchPod(issue)
	if !other {
		r.supervisor.branchWaits.Delete(issue)
		return nil
	}
	r.supervisor.branchWaits.Store(issue, pod)
	return wait.Errorf("%s%s on %s needs %s, but pod %s runs another image: %w",
		taskBranchPodWaitPrefix, start.Role, issue, start.Branch, pod, runtime.ErrAwaitingPodRound)
}
