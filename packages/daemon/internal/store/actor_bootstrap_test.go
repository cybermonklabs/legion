package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestActorBootstrapConsumesOnlyMatchingUIDOnce(t *testing.T) {
	s := keptPodStore(t)
	ctx := t.Context()
	key := ActorOwnerKey{Project: keptPodProject, Kind: "issue", Key: "INFRA-945"}
	hash := sha256.Sum256([]byte("launcher-fixture-token"))
	owner, err := s.ReserveActorOwner(ctx, ActorOwnerRecord{Key: key, Atespace: "legion-infra", ActorName: "bootstrap-fixture", IntendedState: "running", LauncherGeneration: 7, RecoveryGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	bound := owner
	bound.ActorUID, bound.StartTokenHash = "held-uid", hash[:]
	if err := s.ChangeActorOwner(ctx, owner, bound); err != nil {
		t.Fatal(err)
	}
	consume := func(uid string) (use ActorBootstrapUse, first bool, err error) {
		err = Transact(ctx, s.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			use, first, err = ConsumeActorBootstrap(ctx, tx, key, uid, hash, "fixture-thumbprint")
			return err
		})
		return
	}
	if _, first, err := consume("foreign-uid"); first || !errors.Is(err, ErrActorBootstrapRefused) {
		t.Fatalf("foreign UID: first=%t err=%v", first, err)
	}
	use, first, err := consume(bound.ActorUID)
	if err != nil || !first || use.State != ActorBootstrapConsumed || use.Generation != 7 {
		t.Fatalf("first use: %+v, %t, %v", use, first, err)
	}
	use, first, err = consume(bound.ActorUID)
	if err != nil || first || use.State != ActorBootstrapRevoking || use.Generation != 7 {
		t.Fatalf("replay did not persist revocation: %+v, %t, %v", use, first, err)
	}
	pending, err := s.PendingActorBootstraps(ctx, key)
	if err != nil || len(pending) != 1 || pending[0].State != ActorBootstrapRevoking {
		t.Fatalf("pending revocation: %+v, %v", pending, err)
	}
}
