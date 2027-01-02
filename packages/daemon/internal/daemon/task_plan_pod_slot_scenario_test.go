package daemon

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestATmuxRuntimeRefusesATaskPodAndADisplayNameRunsInASlotOfAValidName follows two placements. On a
// real tmux runtime, a selected task that asks for a pod workspace is refused before any process or
// Dispatch confirmation exists, so no pane opens and no launch is recorded. On the real daemon with the
// scratch Dispatch and a controlled pod runtime, a task whose agent key is a display name that is no
// valid role or volume name starts once, in a slot whose own name gives valid volume names, while
// Dispatch keeps the display name as the task's agent.
func TestATmuxRuntimeRefusesATaskPodAndADisplayNameRunsInASlotOfAValidName(t *testing.T) {
	t.Parallel()
	t.Run("a task pod on tmux", func(t *testing.T) {
		t.Parallel()
		taskPodOnTmux(t)
	})
	t.Run("a display name that is no volume name", func(t *testing.T) {
		t.Parallel()
		displayNameSlot(t)
	})
}

func taskPodOnTmux(t *testing.T) {
	const attempt = "5f2e7c1a-9b4d-4e8f-a3c6-0d1b2e4f6a80"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	panes := newRealTaskPanes(t, r.project)
	r.sup.deps.Runtime, r.sup.deps.Specs = panes.runtime(t), panes
	client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
	w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "isolated", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "isolated", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "isolated", Role: "implementer", Workspace: new("pod")}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "isolated", TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 5}

	launchErr := w.launchSelectedTask(ctx, snapshot, slot)
	const want = "task isolated requests a pod workspace, which the tmux runtime cannot provide"
	if launchErr == nil || launchErr.Error() != want {
		t.Errorf("the tmux runtime answered the selected task pod with %v, want the refusal %q", launchErr, want)
	}
	out, err := panes.tmux("list-panes", "-a", "-F", "#{pane_pid}")
	if err != nil && !strings.Contains(out, "no server running") {
		t.Fatalf("list the panes of the test's tmux server: %v: %s", err, out)
	}
	if err == nil && strings.TrimSpace(out) != "" {
		t.Errorf("the tmux runtime opened the panes %q for the refused task pod, want none", strings.Fields(out))
	}
	if sent := client.sent(attempt); len(sent) != 0 {
		t.Errorf("the daemon confirmed the refused task pod with Dispatch %d times, want none", len(sent))
	}
	if launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "isolated", attempt); err != nil || found {
		t.Errorf("the refused task pod recorded the launch %+v (found %t, %v), want none", launch, found, err)
	}
}

func displayNameSlot(t *testing.T) {
	const display = "Data_Prober"
	r, client := newAttestationRig(t)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#probe role="implementer" agent=%[1]q merges="false" workspace="worktree"}
Probe the data.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review the probe.
:::
`, display, block+"probe"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan whose implementer has the agent key %s: HTTP %d %s", display, status, body)
	}
	approveTypedPlan(r)

	starts := func() []fake.Call {
		var found []fake.Call
		for _, call := range r.rt.Calls() {
			if call.Method != "Spawn" && call.Method != "Resume" || call.Spec.Role != claim.RoleImplementer {
				continue
			}
			if issue, _ := call.Spec.Claim.Issue(); issue == r.key {
				found = append(found, call)
			}
		}
		return found
	}
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return len(starts()) != 0 }) {
		t.Fatalf("the task whose agent key is the display name %s started no process within 15s: %+v", display, r.rt.Calls())
	}
	started := starts()
	if len(started) != 1 {
		t.Errorf("the task whose agent key is the display name %s started %d processes, want one: %+v", display, len(started), started)
	}
	slot, ok := started[0].Spec.Claim.Slot()
	if !ok {
		t.Fatalf("the started claim %s names no slot", started[0].Spec.Claim)
	}
	volumeName := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	if string(slot) == display || !volumeName.MatchString(string(slot)) {
		t.Errorf("the task display name %q runs in the slot %q, want a slot of a valid name of its own", display, slot)
	}
	for _, prefix := range claim.SlotVolumePrefixes {
		if volume := claim.SlotVolume(prefix, slot); !volumeName.MatchString(volume) {
			t.Errorf("the task display name %q names the volume %q, which is not a valid volume name", display, volume)
		}
	}
	view := readTypedPlan(t, client, r.key)
	probe := typedPlanSlot(t, view, "probe")
	if attempt := attestationAttempt(t, view, probe.Attempt); attempt.Definition.Agent != display ||
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return launch.Number == 1 }) {
		t.Errorf("Dispatch records the probe attempt %+v, want the agent key %s and its launch 1", attempt, display)
	}
}
