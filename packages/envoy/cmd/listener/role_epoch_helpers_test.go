package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func grantEpochRole(ctx context.Context, registry *store.Registry, sessionID, instance, role string) error {
	_, _, err := registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
		SessionID:        sessionID,
		MachineID:        "test-machine",
		ClientInstanceID: instance,
		Role:             role,
	})
	return err
}

func mustGrantEpochRole(t *testing.T, registry *store.Registry, sessionID, instance, role string) store.RoleClaim {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := grantEpochRole(ctx, registry, sessionID, instance, role); err != nil {
		t.Fatalf("grant %s to %s's process %q: %v", role, sessionID, instance, err)
	}
	return epochLeaderClaim(t, registry, role)
}

func mustGrantLaterEpochProcess(t *testing.T, registry *store.Registry, earlier store.RoleClaim, role string) store.RoleClaim {
	t.Helper()
	later := mustGrantEpochRole(t, registry, earlier.HolderSessionID, secondProcess, role)
	if later.HolderSessionID != earlier.HolderSessionID || later.ClientInstanceID != secondProcess || later.HolderEpoch() <= earlier.HolderEpoch() {
		t.Fatalf("UNKNOWN: the later process's grant of %s left %+v, not a claim of %s's process %s above epoch %d, so the row tests nothing", role, later, earlier.HolderSessionID, secondProcess, earlier.HolderEpoch())
	}
	return later
}

func mustStoreUnlanedEpochClaim(t *testing.T, registry *store.Registry, standIn, sessionID, instance, role string) store.RoleClaim {
	t.Helper()
	granted := mustGrantEpochRole(t, registry, standIn, instance, role)
	granted.HolderSessionID = sessionID
	record, err := json.Marshal(granted)
	if err != nil {
		t.Fatalf("encode %s's claim: %v", role, err)
	}
	if _, err := registryRoleKV(t, registry).Put(role, record); err != nil {
		t.Fatalf("store %s's claim for %s: %v", role, sessionID, err)
	}
	testwait.Eventually(t, "the role claim copy to name "+sessionID+"'s claim of "+role, func() bool {
		held, err := registry.RolesHeldBy(sessionID)
		return err == nil && slices.Contains(held, role)
	})
	stored, topics := epochLeaderClaim(t, registry, role), epochRecordTopics(t, registry, sessionID)
	if stored.HolderSessionID != sessionID || stored.ClientInstanceID != instance || stored.HolderEpoch() != granted.HolderEpoch() || stored.HolderEpoch() <= 1 ||
		slices.Contains(topics, epochLane(role)) {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s and %s's record names %v, not a claim of %s's process %q at epoch %d that no row names, so the row tests nothing",
			stored, role, sessionID, topics, sessionID, instance, granted.HolderEpoch())
	}
	return stored
}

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
