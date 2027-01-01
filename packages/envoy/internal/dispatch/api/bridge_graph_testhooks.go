//go:build testhooks

package api

import (
	"context"
	"net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func QueueNodeStateChangedForTest(v *server, ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	return apiissues.QueueNodeStateChangedForTest(&apiissues.Server{Server: v.Server}, ctx, tx, writer, issue, kind, id, previous)
}

var ServerActingReaderForTest = (*server).ActingReader

var ServerDocumentVersionAtForTest = func(s *server, ctx context.Context, artifactID string, version int) (versions.Stored, error) {
	return graphkit.Of(s.Server).DocumentVersionAt(ctx, artifactID, version)
}

var ServerInSettingsReadForTest = func(s *server, ctx context.Context, settings string, read func(pgx.Tx) error) error {
	return graphkit.Of(s.Server).InSettingsRead(ctx, settings, read)
}

var ServerListReferenceReadsForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&graph.Server{Server: s.Server}).ListReferenceReads(arg0, arg1)
}

var ServerReferenceReadForTest = func(s *server, arg0 context.Context, arg1 http.ResponseWriter, arg2 *http.Request, arg3 string) graph.ReferenceRead {
	return (&graph.Server{Server: s.Server}).ReferenceRead(arg0, arg1, arg2, arg3)
}

func ServerReferenceReadsForTest(v *server) **http.ServeMux { return &v.ReferenceReads }
