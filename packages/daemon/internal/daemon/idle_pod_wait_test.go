package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// startWaitsForPod queues a start of role on the rig's issue as a try of the outbox leaves it when
// the issue's pod was built before role (the outbox's roleWaitsForItsPod): its awaits_pod_since is
// the moment that try ended (record.Store.RetryOutbox), its last error begins with
// pods.StartWaitsForPodPrefix, and it is due again in an hour.
func (r *idleRig) startWaitsForPod(t *testing.T, role claim.Role) {
	t.Helper()
	r.startWaitsForPodClaim(t, role, "")
}

// startWaitsForPodClaim is startWaitsForPod for a start whose row names the claim named, "" for
// none. A named claim runs in its own slot (claim.Token.Slot), which can be no role's
// (`implementer-2`).
func (r *idleRig) startWaitsForPodClaim(t *testing.T, role claim.Role, named claim.Token) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
		values ('supervise', $1, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $2::text, 'role', $3::text, 'generation', 1,
			'claim', nullif($5::text, ''))), 1,
			now() + interval '1 hour', $4, now())`,
		r.issue.Key, r.issue.Tree, string(role),
		pods.StartWaitsForPodPrefix+string(role)+" of "+r.issue.Key+", in the pod pod-1", string(named)); err != nil {
		t.Fatalf("queue the waiting start of %s: %v", role, err)
	}
}

// refusePodHolds has pool's database refuse every new hold streak (pod_holds), as a store that
// fails the write does, until the func it answers lifts the refusal. pool must be a database of the
// test's own (isolatedOutboxPool), since the trigger stays on it.
func refusePodHolds(t *testing.T, pool *store.Pool) (lift func()) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create function refuse_pod_holds() returns trigger language plpgsql as $$
		begin raise exception 'the store refuses the hold record'; end $$`,
		`create trigger refuse_pod_holds before insert on pod_holds for each row execute function refuse_pod_holds()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store refuse the hold record: %v", err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `drop trigger refuse_pod_holds on pod_holds`); err != nil {
			t.Fatalf("lift the store's refusal of the hold record: %v", err)
		}
	}
}

func TestASuspensionHoldIsRecordedAfterTheStoreRecovers(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.suspendedByOperator(t)
	rig.startWaitsForPod(t, "checker")
	lift := refusePodHolds(t, rig.pool)

	rig.w.releaseUnownedPods(t.Context())
	if holds := rig.records(t).Holds; len(holds) != 0 {
		t.Fatalf("the store refused the hold but recorded %+v", holds)
	}

	lift()
	rig.w.releaseUnownedPods(t.Context())
	rig.w.releaseUnownedPods(t.Context())
	if holds := rig.records(t).Holds; len(holds) != 1 {
		t.Fatalf("after the store recovered, two passes recorded %+v; want one hold streak", holds)
	}
}
