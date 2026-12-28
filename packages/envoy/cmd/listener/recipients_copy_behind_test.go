package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	natsgo "github.com/nats-io/nats.go"
)

type staleRoleKV struct {
	natsgo.KeyValue
	role  string
	stale natsgo.KeyValueEntry
}

func (kv staleRoleKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return kv.stale, nil
	}
	return kv.KeyValue.Get(key)
}

func holdRoleCopyBehind(t *testing.T, registry *store.Registry, role string) (restore func()) {
	t.Helper()
	base := registryRoleKV(t, registry)
	stale, err := base.Get(role)
	if err != nil {
		t.Fatalf("read %s's claim to hold the copy at: %v", role, err)
	}
	setRegistryRoleKV(t, registry, staleRoleKV{KeyValue: base, role: role, stale: stale})
	return func() { setRegistryRoleKV(t, registry, base) }
}

func requireCopyBehind(t *testing.T, registry *store.Registry, former, next string) {
	t.Helper()
	waitFor(t, "the role claim view to name "+next, func() bool {
		held, err := registry.RolesHeldBy(next)
		return err == nil && slices.Contains(held, lostLaneRole)
	})
	if claim, err := registry.RoleClaim(t.Context(), lostLaneRole); err != nil || claim.HolderSessionID != former {
		t.Fatalf("UNKNOWN: a direct get of %s's claim answers %+v, %v, not the record naming %s, so no copy is behind and the row tests nothing", lostLaneRole, claim, err, former)
	}
}

func TestATakeoverNarrowsTheFormerHolderWhileTheRoleCopyIsBehind(t *testing.T) {
	t.Parallel()
	rig := newLostLaneRig(t)
	const former, next = "ses_behind_takeover_former", "ses_behind_takeover_next"
	rig.subscribe(t, consumerRegistration(former, "epoch-1"))
	claimThroughRoute(t, rig, former, lostLaneRole)
	rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLane))
	requireFilters(t, rig.sessionConsumerRig, former, lostLane)
	rig.subscribe(t, consumerRegistration(next, "epoch-1"))
	restore := holdRoleCopyBehind(t, rig.harness.registry, lostLaneRole)
	claimThroughRoute(t, rig, next, lostLaneRole)
	filters := rig.filters(t, former)
	row, _, rowErr := rig.harness.registry.RefreshAt(t.Context(), former)
	requireCopyBehind(t, rig.harness.registry, former, next)
	restore()
	if slices.Contains(filters, lostLane) {
		t.Errorf("once %s's claim of %s was answered, with the role bucket's copy one write behind, the former holder's consumer still filters on %v", next, lostLaneRole, filters)
	}
	if rowErr != nil || slices.Contains(row.Topics, lostLane) {
		t.Errorf("once the claim was answered, the former holder's interest row is %v (%v), want one without %s", row.Topics, rowErr, lostLane)
	}
}

func TestALaneCountReadsTheClaimFromTheLeaderWhileTheRoleCopyIsBehind(t *testing.T) {
	t.Parallel()
	rig := newLostLaneRig(t)
	const former, next = "ses_behind_count_former", "ses_behind_count_next"
	claimRoles(t, rig.harness.registry, former, lostLaneRole)
	rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLane))
	restore := holdRoleCopyBehind(t, rig.harness.registry, lostLaneRole)
	t.Cleanup(restore)
	claimRoles(t, rig.harness.registry, next, lostLaneRole)
	requireCopyBehind(t, rig.harness.registry, former, next)
	if record, ok := rig.deps.known.Get(former); !ok || !slices.Contains(record.Topics, lostLane) {
		t.Fatalf("UNKNOWN: %s's known-session record is %+v (%t), not one naming %s, so the row tests nothing", former, record, ok, lostLane)
	}
	requireNoticeCounts(t, publishLaneNotice(t, rig), 0, 0)
}
