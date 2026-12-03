package kindtest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A failure that gave up waiting on a pod names what the pod was doing (PodState): its phase and
// conditions, each init and main container's state with its restarts and the last lines of its
// log, its previous run's log too where it restarted, and the namespace's events about it. No log
// is read of a container that has not started. A pod that cannot be read is named so, and its
// events are read all the same.
func TestPodStateNamesThePhaseEachContainerWithItsLogAndTheEvents(t *testing.T) {
	t.Parallel()
	const pod = `{"metadata": {"name": "s4a-root"},
"spec": {"initContainers": [{"name": "workspace-init"}], "containers": [{"name": "roles"}]},
"status": {"phase": "Pending",
  "conditions": [{"type": "PodScheduled", "status": "True"},
    {"type": "Initialized", "status": "False", "reason": "ContainersNotInitialized", "message": "containers with incomplete status: [workspace-init]"}],
  "initContainerStatuses": [{"name": "workspace-init", "restartCount": 1,
    "state": {"running": {"startedAt": "2026-11-29T09:14:00Z"}},
    "lastState": {"terminated": {"reason": "Error", "exitCode": 1}}}],
  "containerStatuses": [{"name": "roles", "state": {"waiting": {"reason": "PodInitializing"}}}]}}`
	answers := map[string]string{
		"get pod s4a-root -o json":                             pod,
		"logs s4a-root -c workspace-init --tail=20":            "waiting for the repository cache to be ready: no such host\n",
		"logs s4a-root -c workspace-init --tail=20 --previous": "fatal: transport 'http' not allowed\n",
		"get events --field-selector involvedObject.name=s4a-root --sort-by=.lastTimestamp": "LAST SEEN   TYPE     REASON    OBJECT         MESSAGE\n" +
			"2m          Normal   Started   pod/s4a-root   Started container workspace-init\n",
	}
	var asked []string
	got := podState("legion", "s4a-root", func(args ...string) (string, error) {
		key := strings.Join(args, " ")
		asked = append(asked, key)
		if answer, ok := answers[key]; ok {
			return answer, nil
		}
		return "", fmt.Errorf("no answer for %q", key)
	})
	for _, want := range []string{
		"pod legion/s4a-root: phase Pending; PodScheduled True, Initialized False (ContainersNotInitialized: containers with incomplete status: [workspace-init])\n",
		"  init container workspace-init: running since 2026-11-29T09:14:00Z, restarts: 1, its last run ended Error, exit 1\n" +
			"    its log, its last 20 lines at most:\n      | waiting for the repository cache to be ready: no such host\n" +
			"    its previous run's log, its last 20 lines at most:\n      | fatal: transport 'http' not allowed\n",
		"  container roles: waiting PodInitializing, restarts: 0\n    no log: it has not started\n",
		"  its events:\n    | LAST SEEN   TYPE     REASON    OBJECT         MESSAGE\n" +
			"    | 2m          Normal   Started   pod/s4a-root   Started container workspace-init",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("PodState lacks %q; it is:\n%s", want, got)
		}
	}
	if slices.ContainsFunc(asked, func(key string) bool { return strings.HasPrefix(key, "logs s4a-root -c roles") }) {
		t.Errorf("PodState read the log of roles, which has not started: %q", asked)
	}

	gone := podState("legion", "s4a-gone", func(args ...string) (string, error) {
		if slices.Equal(args[:2], []string{"get", "pod"}) {
			return "", errors.New(`exit status 1: pods "s4a-gone" not found`)
		}
		return "", nil
	})
	if want := "pod legion/s4a-gone: could not be read: exit status 1: pods \"s4a-gone\" not found\n  no event names it"; gone != want {
		t.Errorf("PodState of a pod that cannot be read is:\n%s\nwant:\n%s", gone, want)
	}
}
