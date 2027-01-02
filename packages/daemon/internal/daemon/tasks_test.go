// Whole-daemon tests of an example plan and its legacy tester-only variant: tasks a and b
// `implementer:cd reviewer:r`, and e, which needs d, runs `implementer tester`.
// E's implementer prepares the branch and opens its pull request without changing the tree.
// Each test boots the daemon under the Kubernetes runtime's fake with a real git repository
// behind the fake GitHub, then walks the plan to its merge (tasksRig, tasks_rig_test.go).
package daemon

import (
	"strings"
)

func (r *tasksRig) inOnePod() {
	r.t.Helper()
	launches, creates := r.podLaunches()
	if len(creates) != 1 {
		r.t.Fatalf("the Kubernetes fake created the pods %v, want the one pod of %s", creates, r.key)
	}
	_, pod, _ := strings.Cut(creates[0], " ")
	for _, launch := range launches {
		if launch.pod != pod {
			r.t.Fatalf("%s of %s went into %s, not the one pod %s of the issue", launch.method, launch.claim, launch.pod, pod)
		}
	}
	for _, call := range r.rt.Calls() {
		if call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplaceRoundPodAtLaunch" {
			r.t.Fatalf("Legion asked the runtime for another pod: %s of %s", call.Method, call.PodUID)
		}
	}
}
