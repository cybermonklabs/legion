package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestPendingTaskDeliveryRetainsTheExactLaunchProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: worker.Issue, Task: "build", Attempt: "cc2a4c01-fd55-4492-9b27-3b9d7de7e8f4", Launch: 3}
	proof := claim.TaskLaunchProof{TeamRun: "9c488c93-55df-4df6-8f1c-d8b98f2a109b", BindingID: "0c6774b5-2554-4278-9c04-e882ba5e6d79"}
	first := supervise.Delivery{ID: "task-delivery", Task: "Build the change", QueuedAt: at(1), TaskLaunch: &launch, TaskLaunchProof: proof}
	if err := st.PutDelivery(ctx, worker.Token, first); err != nil {
		t.Fatal(err)
	}
	restored := onlyClaim(t, st)
	if restored.Pending == nil || restored.Pending.ID != first.ID || restored.Pending.TaskLaunch == nil ||
		*restored.Pending.TaskLaunch != launch || restored.Pending.TaskLaunchProof != proof {
		t.Fatalf("the recovered delivery lost its exact launch or worker authority: %+v", restored.Pending)
	}
	legacy := supervise.Delivery{ID: "legacy-delivery", Task: "Read this notice", QueuedAt: at(2)}
	if err := st.PutDelivery(ctx, worker.Token, legacy); err != nil {
		t.Fatal(err)
	}
	pending := onlyClaim(t, st).Pending
	if pending == nil || pending.ID != legacy.ID || pending.TaskLaunch != nil || pending.TaskLaunchProof != (claim.TaskLaunchProof{}) {
		t.Fatalf("the later delivery inherited an earlier launch's authority: %+v", pending)
	}
}
