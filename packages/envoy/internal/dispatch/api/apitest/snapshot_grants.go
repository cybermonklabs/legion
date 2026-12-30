//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
<<<<<<< refs/scratch/c29
	if err := store.LockRestriction(ctx, tx); err != nil {
		return err
	}
	by := model.Actor{Kind: "user", ID: BrokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, BrokerTestPerson, by); err != nil {
		return fmt.Errorf("give %s to %s: %w", project, BrokerTestPerson, err)
=======
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, owner, by); err != nil {
		return fmt.Errorf("give %s to %s: %w", project, owner, err)
>>>>>>> refs/scratch/j14201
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
	storetest.TurnRowSecurityOn(t, database)
	SeedExec(t, database, "the snapshot reader, a full member", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, SnapshotReader)
}

type BetweenTheStagesReads struct {
	Leg   bool
	After string
	Act   func()
	Armed atomic.Bool
	once  sync.Once
	Acted chan struct{}
}

type relatedMatchKey struct{}

func (h *BetweenTheStagesReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.Armed.Load() {
		return ctx
	}
	if h.After != "" {
		return context.WithValue(ctx, relatedMatchKey{}, data.SQL == h.After)
	}
	switch data.SQL {
	case core.RelatedKeywordMatchesQueryForTest:
		if !h.Leg {
			return context.WithValue(ctx, relatedMatchKey{}, true)
		}
		_, _ = testwait.ReceiveInHelper("betweenTheStagesReads", "the cross-project leg to read its grants", h.Acted)
	case core.RelatedOtherProjectsSQLForTest:
		if h.Leg {
			h.run()
		}
	}
	return ctx
}

func (h *BetweenTheStagesReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if match, _ := ctx.Value(relatedMatchKey{}).(bool); match {
		h.run()
	}
}

func (h *BetweenTheStagesReads) run() {
	h.once.Do(func() {
		h.Act()
		h.Armed.Store(false)
		close(h.Acted)
	})
}

func (h *BetweenTheStagesReads) RequireActed(t *testing.T, what string, taken *error) {
	t.Helper()
	select {
	case <-h.Acted:
	default:
		t.Fatalf("%s: nothing was taken from %s between the check's two reads of its grants", what, SnapshotReader)
	}
	if *taken != nil {
		t.Fatalf("%s: take %s from %s: %v", what, PrivateTestProject, SnapshotReader, *taken)
	}
}
