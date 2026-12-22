package main

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/store"
)

// staleRoleKV is a copy of the role bucket one write behind for one role: a direct get of role
// answers stale, the claim record that copy still holds, as a replica a direct get reaches can
// (bus.KeyValue.GetFromLeader says why), and every other call goes to the bucket. The leader's read
// of a key (bus.KeyValue.GetFromLeader) is a stream message get on the bucket's own connection, not
// a call on this handle, so it answers the newest record.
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

// holdRoleCopyBehind has every direct get of role's claim through registry answer the record the
// bucket holds now, from now on, whatever is written after it, and returns the func that puts the
// bucket's own handle back. Until a claim lands over that record the copy is current, so a claim's
// own read and its conditional write are made against the record that stands.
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

// requireCopyBehind fails the row as UNKNOWN unless a direct get of lostLaneRole's claim names
// former while the role claim view, which follows the bucket on a watch of its own, names next: the
// copy is one write behind the claim, which is the state the row is about.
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

// A stale direct read of the role bucket must not keep the former holder's consumer restricted
// or leave the claimant unrestricted. The control proves that the direct read still names former.
func TestATakeoverNarrowsTheFormerHolderWhileTheRoleCopyIsBehind(t *testing.T) {
	t.Parallel()
	rig := newLostLaneRig(t)
	const former, next = "ses_behind_takeover_former", "ses_behind_takeover_next"
	rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLaneAmbient))
	claimThroughRoute(t, rig, former, lostLaneRole)
	requireFilters(t, rig.sessionConsumerRig, former)
	rig.subscribe(t, consumerRegistration(next, "epoch-1", lostLaneAmbient))
	requireFilters(t, rig.sessionConsumerRig, next, lostLaneAmbient)
	restore := holdRoleCopyBehind(t, rig.harness.registry, lostLaneRole)
	t.Cleanup(restore)
	claimThroughRoute(t, rig, next, lostLaneRole)
	requireFilters(t, rig.sessionConsumerRig, former, lostLaneAmbient)
	requireFilters(t, rig.sessionConsumerRig, next)
	requireCopyBehind(t, rig.harness.registry, former, next)
	if project, ok := rig.deps.holdsControllerRole(t.Context(), former); ok {
		t.Fatalf("the stale replica made the former session look like %s's controller", project)
	}
	if project, ok := rig.deps.holdsControllerRole(t.Context(), next); !ok || project != "PUB" {
		t.Fatalf("the new holder's controller proof = %q, %t; want PUB", project, ok)
	}
}

// The cached audience counts change independently of an outdated direct read of the role bucket.
// The two sessions follow different ambient subjects so exchanging them cannot leave the total
// apparently correct.
func TestALaneCountReadsTheClaimFromTheLeaderWhileTheRoleCopyIsBehind(t *testing.T) {
	t.Parallel()
	rig := newLostLaneRig(t)
	const former, next = "ses_behind_count_former", "ses_behind_count_next"
	const nextFollow = "notifications.team.pub-successor"
	rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLaneAmbient))
	rig.subscribe(t, consumerRegistration(next, "epoch-1", nextFollow))
	claimRoles(t, rig.harness.registry, former, lostLaneRole)
	requireNoticeCounts(t, publishRecipientNotice(t, rig, lostLaneAmbient), 0, 0)
	requireNoticeCounts(t, publishRecipientNotice(t, rig, nextFollow), 1, 1)
	restore := holdRoleCopyBehind(t, rig.harness.registry, lostLaneRole)
	t.Cleanup(restore)
	claimRoles(t, rig.harness.registry, next, lostLaneRole)
	requireCopyBehind(t, rig.harness.registry, former, next)
	requireNoticeCounts(t, publishRecipientNotice(t, rig, lostLaneAmbient), 1, 1)
	requireNoticeCounts(t, publishRecipientNotice(t, rig, nextFollow), 0, 0)
	requireNoticeCounts(t, publishLaneNotice(t, rig), 0, 0)
}
