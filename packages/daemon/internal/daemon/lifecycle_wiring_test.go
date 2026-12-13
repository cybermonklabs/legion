package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestLifecycleCleanupReachesALeftChildWithALiveClaim(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeAsOperator(t, rig)

	candidates, err := rig.st.LeftPods(context.Background(), "LEGION", "legion", record.OutOfWorkflowStatuses)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(candidates, []string{rig.issue.Key}) {
		t.Fatalf("cleanup candidates = %v, want the left child %s with its live planner", candidates, rig.issue.Key)
	}
	if queued := rig.queuedBy(t, func() { rig.w.closeLeftPods(context.Background()) }); !slices.Equal(queued, []string{"issue_bundle"}) {
		t.Fatalf("cleanup queued %v, want the workspace check before any stop", queued)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateReady && got.State != supervise.StateIdle {
		t.Fatalf("the planner before the workspace check = %s, want it still live", got.State)
	}
	rig.drain(t)
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon || got.Session != "ses-planner" || got.Locator != nil {
		t.Fatalf("the planner after cleanup = %+v, want daemon suspension with its session kept and no process", got)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
		t.Fatalf("teardowns = %v, want the park and then lifecycle cleanup", asked)
	}
	if rig.marked(t) {
		t.Fatal("lifecycle cleanup left an automatic-release mark")
	}
}

func TestKubernetesSharedPodWiringNeedsNoIdleConfiguration(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	w := &workflowRuntime{pool: rig.pool, records: rig.issues, outbox: rig.runner, projectID: "legion", dispatchProject: "LEGION", log: quietLogger()}
	s := &supervision{supervisor: rig.sup, log: quietLogger(), cfg: config.Config{Runtime: config.Runtime{
		Name: "kubernetes", Kubernetes: &config.Kubernetes{IdleRelease: config.IdleReleaseConfig{BackstopMinutes: 73}},
	}}}
	w.attachPodLifecycle(s)
	if w.idleStore != rig.st || w.idleRuntime != rig.rt {
		t.Fatal("shared lifecycle stores and pod reader are not wired without idle configuration")
	}
	if got := rig.runner.backstop; got != 73*time.Minute {
		t.Fatalf("backstop = %s, want the configured 73 minutes without idle configuration", got)
	}
	if got := releaseBackstop(s.cfg); got != 73*time.Minute {
		t.Fatalf("pause backstop = %s, want the configured 73 minutes without idle configuration", got)
	}
}

func TestAPodStartWaitIsToldWithoutAnAutomaticRelease(t *testing.T) {
	t.Parallel()
	runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	notice, err := runner.podlessWaitNotice(context.Background(), issue.Key, "checker", "pod-1", "before the deployment defined checker")
	if err != nil {
		t.Fatal(err)
	}
	if notice == nil || notice.Kind != record.PodWaitHeldNotice || notice.Role != "checker" {
		t.Fatalf("pod-start wait notice = %+v, want the controller told because no update walk owns the pod", notice)
	}
}
