//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const SnapshotReader = "bob@example.com"

type viewerReadKey struct{}

type AfterTheViewerRead struct {
	Armed atomic.Bool
	Ran   atomic.Bool
	Act   func()
	Reads atomic.Int64
}

func (h *AfterTheViewerRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// At a cut the statement holds the cut's own lists after its marker, so its text differs from
	// access.VisibleProjectsSQL.
	if strings.HasPrefix(data.SQL, access.Marker+"VisibleProjectsSQL */ ") {
		h.Reads.Add(1)
		return context.WithValue(ctx, viewerReadKey{}, true)
	}
	return ctx
}

func (h *AfterTheViewerRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(viewerReadKey{}).(bool); read && h.Armed.CompareAndSwap(true, false) {
		h.Act()
		h.Ran.Store(true)
	}
}

func TakeProjectFromTheReader(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	if err := TakeProject(database, broker, project); err != nil {
		t.Fatal(err)
	}
}

func TakeProject(database *store.Store, broker *events.Broker, project string) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the visibility write: %w", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: BrokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, BrokerTestPerson, by); err != nil {
		return fmt.Errorf("give %s to %s: %w", project, BrokerTestPerson, err)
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
