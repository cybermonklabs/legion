//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

type AfterTheBatchOf struct {
	SQL   string
	Armed atomic.Bool
	Ran   atomic.Bool
	Act   func()
}

type batchOfKey struct{}

func (*AfterTheBatchOf) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*AfterTheBatchOf) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *AfterTheBatchOf) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if slices.ContainsFunc(data.Batch.QueuedQueries, func(queued *pgx.QueuedQuery) bool { return queued.SQL == h.SQL }) {
		return context.WithValue(ctx, batchOfKey{}, true)
	}
	return ctx
}

func (*AfterTheBatchOf) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *AfterTheBatchOf) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if of, _ := ctx.Value(batchOfKey{}).(bool); of && h.Armed.CompareAndSwap(true, false) {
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
	case searchkit.RelatedKeywordMatchesQueryForTest:
		if !h.Leg {
			return context.WithValue(ctx, relatedMatchKey{}, true)
		}
		_, _ = testwait.ReceiveInHelper("betweenTheStagesReads", "the cross-project leg to read its grants", h.Acted)
	case searchkit.RelatedOtherProjectsSQLForTest:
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
