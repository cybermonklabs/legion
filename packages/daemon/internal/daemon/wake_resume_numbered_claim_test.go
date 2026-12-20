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

// A wake of a numbered agent of a role (`…-implementer-2`) is stamped and awaited on the resume of
// its own claim, read by the claim's token and not by the role (pod_resumes.claim): the two daemon
// reads of a woken claim's resume reach the numbered claim's resume and leave the role's own
// claim's resume, open for another wake, untouched. stampPodResume (reached from podResume) stamps
// the ready and the first turn on the numbered claim's resume; wakeComing answers true while the
// numbered claim's resume is open and false once it has its first turn, and the role's own claim's
// open resume does not make the numbered claim's wakeComing answer true.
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

		// The numbered claim's durable ready and its first turn reach the daemon as podResume does,
		// the ready awaited before the working so the ready's stamp reads the open resume.
		resume := supervise.Claim{Token: numbered, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateReady}
		w.podResume(resume, supervise.StateReady)
		awaitResume(t, pool, numberedID, "pod_ready_at")
		w.podResume(resume, supervise.StateWorking)
		awaitResume(t, pool, numberedID, "first_turn_at")

		// The numbered claim's resume now carries both stamps, so its first turn closes it to the
		// open read.
		if _, _, found, err := w.idleStore.OpenPodResume(ctx, "legion", "LEGION-208", numbered); err != nil || found {
			t.Fatalf("the numbered claim's open resume = %t, %v; want none: its first turn ended it", found, err)
		}
		// The role's own claim's resume carries neither stamp and is still open: the reads reached
		// the numbered claim's resume alone.
		if _, _, found, err := w.idleStore.OpenPodResume(ctx, "legion", "LEGION-208", own); err != nil || !found {
			t.Fatalf("the role's own claim's open resume = %t, %v; want it still open, untouched by the numbered claim's wake", found, err)
		}
		if ready, turn := stampedTimes(t, pool, ownID); ready || turn {
			t.Fatalf("the role's own claim's resume reads pod_ready_at %t, first_turn_at %t; want neither stamped", ready, turn)
		}
	})

	t.Run("wakeComing", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		st := outboxTreeStore(t, pool, "LEGION-208")
		r := &outbox{trees: st, project: "legion", now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
		at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
		own := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		numbered := secondAgentToken(t, "LEGION-208", claim.RoleImplementer)
		numberedID := recordPodWake(t, st, store.PodResume{Project: "legion", Issue: "LEGION-208",
			Role: string(claim.RoleImplementer), Claim: string(numbered), Kind: pods.WakeRoleMessage, At: at})
		recordPodWake(t, st, store.PodResume{Project: "legion", Issue: "LEGION-208",
			Role: string(claim.RoleImplementer), Claim: string(own), Kind: pods.WakeRoleMessage, At: at})

		// The numbered claim is launching with no resume delayed and not released, as claimWakeOf
		// reads it; the resume read alone decides whether a wake is coming.
		wake := claimWake{view: supervise.ClaimView{Claim: supervise.Claim{Token: numbered,
			Role: claim.RoleImplementer, State: supervise.StateLaunching}}}

		if coming, err := r.wakeComing(ctx, "LEGION-208", wake); err != nil || !coming {
			t.Fatalf("wakeComing for the launching numbered claim with its resume open = %t, %v; want true", coming, err)
		}

		// Its first turn ends the numbered claim's resume; the role's own claim's resume is left
		// open, and it must not make the numbered claim's wakeComing answer true.
		if err := st.MarkPodResumeFirstTurn(ctx, numberedID, at.Add(time.Minute)); err != nil {
			t.Fatalf("stamp the numbered claim's first turn: %v", err)
		}
		if _, _, found, err := st.OpenPodResume(ctx, "legion", "LEGION-208", own); err != nil || !found {
			t.Fatalf("the role's own claim's open resume = %t, %v; want it still open: the control the numbered claim's read must not read", found, err)
		}
		if coming, err := r.wakeComing(ctx, "LEGION-208", wake); err != nil || coming {
			t.Fatalf("wakeComing for the numbered claim once its resume has its first turn = %t, %v; want false: the role's own claim's open resume does not count for it", coming, err)
		}
	})
}

// stampedTimes is whether id's resume carries a pod-ready stamp and a first-turn stamp.
func stampedTimes(t *testing.T, pool *store.Pool, id int64) (ready, turn bool) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`select pod_ready_at is not null, first_turn_at is not null from pod_resumes where id = $1`, id).Scan(&ready, &turn); err != nil {
		t.Fatalf("read the resume's stamps: %v", err)
	}
	return ready, turn
}
