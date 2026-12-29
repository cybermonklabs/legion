package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAProjectReleaseEndsTheHoldOfThePodItDeletes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPodHold(ctx, store.PodHold{Project: "legion", Issue: "LEGION-208", Reason: "turn", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
	r := testReleaser(ctx, &projectRelease{}, releasingStore{st}, sup, pods)
	if _, started, err := r.Start(ctx, time.Second, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release recorded", started, err)
	}
	testwait.Eventually(t, "the release finished", func() bool {
		release, found, err := st.ReadProjectRelease(ctx, "legion")
		return err == nil && found && !release.FinishedAt.IsZero()
	})
	pods.mu.Lock()
	deleted := slices.Clone(pods.deleted)
	pods.mu.Unlock()
	if !slices.Equal(deleted, []string{"LEGION-208"}) {
		t.Fatalf("the release deleted the pods of %v, want LEGION-208's", deleted)
	}
	var holding bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pod_holds where project = 'legion' and issue = 'LEGION-208' and not ended)`).
		Scan(&holding); err != nil || holding {
		t.Fatalf("a hold streak of the deleted pod of LEGION-208 runs = %t, %v; want none", holding, err)
	}
}
