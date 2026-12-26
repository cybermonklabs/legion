package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// taskPodReleasePods lists the Sandboxes of the test and sends the release's deletion to the
// Sandbox runtime over the test's cluster, so the test reads the pod the release left behind.
type taskPodReleasePods struct {
	*releasePods
	rt *sandbox.Runtime
}

func (p *taskPodReleasePods) SuspendIssueSandbox(ctx context.Context, name, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if err := p.rt.SuspendIssueSandbox(ctx, name, issue, tree, authorize, settle...); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deleted = append(p.deleted, name)
	return nil
}

// taskPodSandbox is a Sandbox of issue and tree whose pod the test's cluster stand-in runs.
func taskPodSandbox(name, uid, tree, issue string) map[string]any {
	object := issueSandbox(name, uid, tree, issue)
	spec := object["spec"].(map[string]any)
	spec["podTemplate"] = map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}},
	}}
	return object
}

func TestProjectReleaseDeletesTheTaskPodItReportsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	const issue = "LEGION-208"
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	taskPod := sandbox.SandboxName(token) + "-pod-" + strings.Repeat("a1b2c3", 4)
	if !sandbox.KeyedSandbox(token, taskPod) {
		t.Fatalf("%s is no task pod Sandbox of %s", taskPod, token)
	}
	// The issue runs a task pod, and its own Sandbox is gone: the release holds one row, the task
	// pod's, and the Sandbox its issue resolves to no longer exists.
	kube := newIssueSandboxAPI(taskPodSandbox(taskPod, "sandbox-uid-task", issue, issue))
	rt := issueSandboxRuntime(t, kube, st)
	kube.run(t)
	testwait.Eventually(t, "the task pod of the issue to run", func() bool { return kube.pod(taskPod) })

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue,
		Issue: issue, Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateQueued, Over: true}); err != nil {
		t.Fatal(err)
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: token, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			Session: "ses_implementer", State: supervise.StateWorking}}}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: taskPod, Kind: runtime.ProjectSandboxIssue,
		Issue: issue, Tree: issue, PodUID: kube.podUIDOf(taskPod), ConfiguredImage: true}}}
	result := runRelease(t, records, sup, pods, func(r *projectReleaser) {
		r.pods = &taskPodReleasePods{releasePods: pods, rt: rt}
	})

	if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome != api.ReleaseDeletedUnread {
		t.Fatalf("the task pod's line is %+v, want it deleted with no read", result.Sandboxes)
	}
	pods.mu.Lock()
	deleted := slices.Clone(pods.deleted)
	pods.mu.Unlock()
	if !slices.Equal(deleted, []string{taskPod}) {
		t.Errorf("the release deleted the Sandboxes %v, want the task pod %s it reports deleted", deleted, taskPod)
	}
	if kube.sandbox(taskPod) != nil || kube.pod(taskPod) {
		t.Errorf("the release reported the task pod %s deleted while its Sandbox (standing %t) and its pod (running %t) are still there",
			taskPod, kube.sandbox(taskPod) != nil, kube.pod(taskPod))
	}
}
