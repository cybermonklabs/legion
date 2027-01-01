//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// RepairIssueAsks runs one pass without taking the lease or retrying issues from an earlier pass.
func RepairIssueAsks(ctx context.Context, deps core.Deps, markedSince *time.Time) (issuekit.IssueAskRepair, error) {
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
	repair, _, _, err := api.ServerRepairIssueAsksForTest(s, ctx, markedSince, nil)
	return repair, err
}

type RepairFixture struct {
	Handler   http.Handler
	Database  *store.Store
	Documents *docs.Service
	Rooms     *docstest.SignalWire
	Deps      core.Deps
	served    *api.ServerForTest
}

func NewRepairFixtureWith(t *testing.T, settle time.Duration, tracer pgx.QueryTracer, specRoots string, documentClock *clocktest.Fake) RepairFixture {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	}
	rooms := docstest.NewSignalWire()
	rooms.Transport = roombus.None()
	documentDeps := docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: settle, RoomIdleTimeout: apitest.RepairRoomsNeverIdleOut, Rooms: rooms, TestHooks: true}
	if documentClock != nil {
		if settle != 0 {
			t.Fatalf("newRepairFixtureWith sets settle %s beside a fake document clock: a fixture on a fake settle clock runs production's settle, so leave settle zero", settle)
		}
		documentDeps.Clock = documentClock
	}
	documents := docs.New(documentDeps)
	testcleanup.Add(t, func() {
		if documentClock != nil {
			_ = docstest.Shutdown(t, testwait.Context(t), documents)
			return
		}
		_ = docstest.Shutdown(t, context.Background(), documents)
	})
	apitest.RunDocumentRoomSync(t, database, documents)
	rooms.AwaitReceiver(t, documents.ProcessID())
	apitest.SeedPeople(t, database, "alice", "bob")
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs:        documents,
		ServerURL:   "https://dispatch.example",
		SpecForm:    SpecFormOn(t, specRoots, apitest.TestOrigins, documents),
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	registerQuietServerUntil(apitest.CleanupsOf(t), database, served, documents, documentClock, nil, false)
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(served))
	return RepairFixture{Handler: mux, Database: database, Documents: documents, Rooms: rooms, Deps: deps, served: served}
}

func RepairNow(t *testing.T, f RepairFixture) issuekit.IssueAskRepair {
	t.Helper()
	repair, err := RepairIssueAsks(context.Background(), f.Deps, nil)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	return repair
}
