// The helpers the listener's tests of the holder epoch share (role_epoch_answers_test.go,
// role_epoch_routes_test.go, role_epoch_raise_test.go): the registries their rigs open, a read of
// a role's claim from the role bucket stream's leader, a grant made through a store as a claim or
// another listener makes one, a claim as the build before the holder epoch writes it, and the
// topics of a session's interest record as the bucket holds it.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// setupEpochSessions is setupSessionsTest with both registries on a clock that follows the wall
// clock (clocktest.Held) rather than one that stands still: a grant's raise waits for the
// interest registry's clock to pass the epoch of the record it replaces, so on a still clock every
// grant after a role's first waits out its budget and answers 503.
func setupEpochSessions(t *testing.T) (*store.Registry, *session.SessionRegistry) {
	t.Helper()
	return setupSessionsTestAt(t, testnats.URL(t), clocktest.Held(), nil, nil)
}

// epochLeaderClaim is role's claim as the role bucket stream's leader holds it
// (store.Registry.RoleClaimFromLeader), at the revision it is stored at, and the zero claim where
// the key holds no claim, a delete marker included. A row reads it before and after an effect:
// the same claim at the same revision is an effect that wrote nothing, no claim, no marker and no
// mark.
func epochLeaderClaim(t *testing.T, registry *store.Registry, role string) store.RoleClaim {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	claim, err := registry.RoleClaimFromLeader(ctx, role)
	if err != nil {
		t.Fatalf("read %s's claim from the role bucket stream's leader: %v", role, err)
	}
	return claim
}

// grantEpochRole has registry grant role to sessionID's process instance, as the hard claim of
// POST /v1/roles/set does (store.Registry.SetRoleWithPrevious), within ctx. It is the grant a row
// lands from a goroutine that is not its test's, such as a hook inside another call's read, so it
// answers its error rather than failing the test.
func grantEpochRole(ctx context.Context, registry *store.Registry, sessionID, instance, role string) error {
	_, _, err := registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
		SessionID:        sessionID,
		MachineID:        "test-machine",
		ClientInstanceID: instance,
		Role:             role,
	})
	return err
}

// mustGrantEpochRole is grantEpochRole on the test's goroutine: it fails the test on an error and
// answers the claim the role bucket stream's leader holds once the grant has landed.
func mustGrantEpochRole(t *testing.T, registry *store.Registry, sessionID, instance, role string) store.RoleClaim {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := grantEpochRole(ctx, registry, sessionID, instance, role); err != nil {
		t.Fatalf("grant %s to %s's process %q: %v", role, sessionID, instance, err)
	}
	return epochLeaderClaim(t, registry, role)
}

// openEpochListenerStore opens the store of another listener on client's account, the role bucket
// the test's own listener serves among its buckets, with options after its replica count (a clock
// of its own, say), and waits for its caches as a listener's start waits for them. A row grants
// through it what another listener grants: a claim landing beside the test's listener, or one
// stamped by a clock that is not the test listener's.
func openEpochListenerStore(t *testing.T, client *bus.Client, options ...store.OpenOption) *store.Registry {
	t.Helper()
	registry, err := store.Open(t.Context(), client.Conn, append([]store.OpenOption{store.WithReplicas(1)}, options...)...)
	if err != nil {
		t.Fatalf("open another listener's store: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	return registry
}

// previousBuildRoleClaim is a role claim record as the build before the holder epoch (e6bc1bf8)
// writes it: the stored fields of store.RoleClaim at that build, so a grant id of the 32
// hexadecimal characters id.New gives and no holder_epoch.
type previousBuildRoleClaim struct {
	HolderSessionID       string `json:"holder_session_id"`
	ClaimedAt             int64  `json:"claimed_at"`
	PreviousSessionID     string `json:"previous_session_id"`
	GrantID               string `json:"grant_id,omitempty"`
	ClientInstanceID      string `json:"client_instance_id,omitempty"`
	RenewedAt             int64  `json:"renewed_at,omitempty"`
	RenewedWithoutProcess bool   `json:"renewed_without_process,omitempty"`
	HandedBack            bool   `json:"handed_back,omitempty"`
}

// grantAsThePreviousBuild writes role's claim as the previous build's grant writes one where no
// claim stands: a fresh record naming sessionID and its process instance, under a grant id of its
// own, created with the bucket's own handle, conditional on the key holding no record. No renewal
// of this build has bound an epoch to it.
func grantAsThePreviousBuild(t *testing.T, client *bus.Client, role, sessionID, instance string) {
	t.Helper()
	roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	now := time.Now().UnixMilli()
	record, err := json.Marshal(previousBuildRoleClaim{
		HolderSessionID:  sessionID,
		ClaimedAt:        now,
		GrantID:          id.New(),
		ClientInstanceID: instance,
		RenewedAt:        now,
	})
	if err != nil {
		t.Fatalf("encode %s's claim as the previous build writes it: %v", role, err)
	}
	if _, err := roles.Create(role, record); err != nil {
		t.Fatalf("grant %s to %s as the previous build grants it: %v", role, sessionID, err)
	}
}

// epochRecordTopics is the topics of sessionID's interest record as the bucket holds it
// (store.Registry.RefreshAt), and none for a session the bucket holds no record for.
func epochRecordTopics(t *testing.T, registry *store.Registry, sessionID string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, _, err := registry.RefreshAt(ctx, sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	return record.Topics
}
