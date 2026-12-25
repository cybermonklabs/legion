package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAWakeOfANumberedAgentIsStampedAndAwaitedOnItsOwnResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("stampPodResume", func(t *testing.T) {
		t.Parallel()
		w, pool, _ := wakeRuntime(t)
		at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
		own := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		numbered := secondAgentToken(t, "LEGION-208", claim.RoleImplementer)
		ownID := recordPodWake(t, w.idleStore, store.PodResume{Project: "legion", Issue: "LEGION-208",
			Role: string(claim.RoleImplementer), Claim: string(own), Kind: pods.WakeRoleMessage, At: at})
		numberedID := recordPodWake(t, w.idleStore, store.PodResume{Project: "legion", Issue: "LEGION-208",
			Role: string(claim.RoleImplementer), Claim: string(numbered), Kind: pods.WakeRoleMessage, At: at})

		resume := supervise.Claim{Token: numbered, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateReady}
		w.podResume(resume, supervise.StateReady)
		awaitResume(t, pool, numberedID, "pod_ready_at")
		w.podResume(resume, supervise.StateWorking)
		awaitResume(t, pool, numberedID, "first_turn_at")

		if _, _, found, err := w.idleStore.OpenPodResume(ctx, "legion", "LEGION-208", numbered); err != nil || found {
			t.Fatalf("the numbered claim's open resume = %t, %v; want none: its first turn ended it", found, err)
		}
		if _, _, found, err := w.idleStore.OpenPodResume(ctx, "legion", "LEGION-208", own); err != nil || !found {
			t.Fatalf("the role's own claim's open resume = %t, %v; want it still open, untouched by the numbered claim's wake", found, err)
		}
		if ready, turn := stampedTimes(t, pool, ownID); ready || turn {
			t.Fatalf("the role's own claim's resume reads pod_ready_at %t, first_turn_at %t; want neither stamped", ready, turn)
		}
	})
}

func stampedTimes(t *testing.T, pool *store.Pool, id int64) (ready, turn bool) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`select pod_ready_at is not null, first_turn_at is not null from pod_resumes where id = $1`, id).Scan(&ready, &turn); err != nil {
		t.Fatalf("read the resume's stamps: %v", err)
	}
	return ready, turn
}
