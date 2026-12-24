package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestActorOwnerKeepsTheRecordedNameAndFencesStaleWriters(t *testing.T) {
	t.Parallel()
	s := keptPodStore(t)
	ctx := context.Background()
	key := ActorOwnerKey{Project: keptPodProject, Kind: "issue", Key: "INFRA-945"}
	first := ActorOwnerRecord{Key: key, ActorName: "first-actor", Atespace: "legion-infra", IntendedState: "running", TransitionID: "first-launch", Phase: "create", LauncherGeneration: 1, RecoveryGeneration: 1}
	if _, err := s.ReserveActorOwner(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ActorName = "second-actor"
	if row, err := s.ReserveActorOwner(ctx, second); err != nil || row.ActorName != "first-actor" {
		t.Fatalf("duplicate reservation: got %q, %v; want first-actor", row.ActorName, err)
	}
	advance := func(prior ActorOwnerRecord, uid string) error {
		return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			next := prior
			next.ActorUID, next.Phase = uid, "policy"
			return UpdateActorOwner(ctx, tx, prior, next)
		})
	}
	prior, err := s.ActorOwner(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := advance(prior, "first-uid"); err != nil {
		t.Fatal(err)
	}
	if err := advance(prior, "stale-uid"); !errors.Is(err, ErrActorOwnerChanged) {
		t.Fatalf("stale writer: got %v, want ErrActorOwnerChanged", err)
	}
	if got, err := s.ActorOwner(ctx, key); err != nil || got.ActorUID != "first-uid" || got.Phase != "policy" {
		t.Fatalf("bound owner: UID %q, phase %q, err %v", got.ActorUID, got.Phase, err)
	}
	if got, err := s.ActorOwnerByUID(ctx, keptPodProject, "first-uid"); err != nil || got.Key != key {
		t.Fatalf("UID lookup: key %+v, err %v", got.Key, err)
	}
	if _, err := s.ActorOwnerByUID(ctx, "other", "first-uid"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-project lookup: got %v, want no rows", err)
	}
}
