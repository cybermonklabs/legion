//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// RequireListReadsItsCallerAndRowsTogether reads the list at address as bob, and while that read has his
// projects and not yet the rows, change adds a row of project VAULT and VAULT becomes alice's alone. The list
// answers the rows of the moment at which it read the caller, which are none. prepare makes VAULT beforehand.
// The answer is the page that bob and the one that alice reads afterwards.
func RequireListReadsItsCallerAndRowsTogether(t *testing.T, options TestServerOptions, address string, prepare func(writer http.Handler), change func(writer http.Handler, database *store.Store)) (bob, alice apitest.ListPage) {
	t.Helper()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	options.Store = storetest.TracedStore(t, database, commitInSnapshot{commits})
	handler, _, _ := NewTestServer(t, options)
	writer, _, _ := NewTestServer(t, TestServerOptions{Store: database})
	apitest.SeedPeople(t, database, "alice", "bob")
	prepare(writer)
	commits.Arm(func() {
		change(writer, database)
		apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	})
	read := func(login string) apitest.ListPage {
		t.Helper()
		return apitest.ReadListPage(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, address, nil, login))
	}
	during := read("bob")
	if !commits.Fired() {
		t.Fatal("no row landed while the request read the caller's projects")
	}
	if during.Total != 0 || len(during.Items) != 0 {
		t.Errorf("%s answers a row that landed after it read the caller: %s", address, during.Items)
	}
	return read("bob"), read("alice")
}

// commitInSnapshot commits after a read inside a transaction alone, since the route's gate reads the
// caller's projects before the handler opens its snapshot.
type commitInSnapshot struct{ *storetest.CommitBetweenReads }

func (c commitInSnapshot) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() != 'T' {
		return ctx
	}
	return c.CommitBetweenReads.TraceQueryStart(ctx, conn, data)
}
