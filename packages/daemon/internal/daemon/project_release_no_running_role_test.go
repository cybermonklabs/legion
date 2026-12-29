package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const releasePodWithoutRole = "legion-legion-legion-208"

func releaseWithoutRunningRole(t *testing.T, pods *releasePods, dryRun bool) api.ReleasedSandbox {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	pods.sandboxes = []runtime.ProjectSandbox{{Name: releasePodWithoutRole, Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-208",
		Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	if !dryRun {
		return releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods)}, releasePodWithoutRole)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
	}
	return releaseLine(t, view, releasePodWithoutRole)
}

func TestProjectReleaseDeletesAPodWithNoRunningRole(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{false, true} {
		pods := &releasePods{}
		line := releaseWithoutRunningRole(t, pods, dryRun)
		if line.Outcome != api.ReleaseDeleted || line.Reason != "" || len(line.Asked) != 0 {
			t.Errorf("dry run %v: the pod's line is %s, want deletion without an ask", dryRun, lineJSON(line))
		}
		pods.mu.Lock()
		deleted := slices.Clone(pods.deleted)
		pods.mu.Unlock()
		if dryRun && len(deleted) != 0 || !dryRun && !slices.Equal(deleted, []string{"LEGION-208"}) {
			t.Errorf("deleted issue pods: %v on dry run %t", deleted, dryRun)
		}
	}
}
