//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const SnapshotReader = "bob@example.com"

type ViewerReadKey struct{}

func TakeProjectFromTheReader(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	if err := TakeProject(database, broker, project); err != nil {
		t.Fatal(err)
	}
}

func GiveProjectBackToTheReader(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	AccessWrite(t, database, "make "+project+" public again", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, broker, project, model.ProjectPublic, model.Actor{Kind: "user", ID: BrokerTestPerson})
		return err
	})
}

func MakeProjectPrivateTo(t *testing.T, database *store.Store, broker *events.Broker, project, owner string) {
	t.Helper()
	if err := makePrivateTo(database, broker, project, owner); err != nil {
		t.Fatal(err)
	}
}

func TakeProject(database *store.Store, broker *events.Broker, project string) error {
	return makePrivateTo(database, broker, project, BrokerTestPerson)
}

func makePrivateTo(database *store.Store, broker *events.Broker, project, owner string) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the visibility write: %w", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, owner, by); err != nil {
		return fmt.Errorf("give %s to %s: %w", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, project, model.ProjectPrivate, by); err != nil {
		return fmt.Errorf("make %s private: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the visibility write: %w", err)
	}
	return nil
}

func SeedSnapshotReader(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "the snapshot reader, a full member", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, SnapshotReader)
}
