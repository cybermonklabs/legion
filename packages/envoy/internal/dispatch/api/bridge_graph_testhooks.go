//go:build testhooks

package api

import (
	apiMoveContext "context"
	"net/http"
	apiMoveHttp "net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func QueueNodeStateChangedForTest(v *server, ctx apiMoveContext.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	return apiissues.QueueNodeStateChangedForTest(&apiissues.Server{Server: v.Server}, ctx, tx, writer, issue, kind, id, previous)
}

var ServerActingReaderForTest = (*server).ActingReader

var ServerDocumentVersionAtForTest = (*server).DocumentVersionAt

var ServerInSettingsReadForTest = (*server).InSettingsRead

var ServerListReferenceReadsForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&graph.Server{Server: apiMoveServer.Server}).ListReferenceReads(arg0, arg1)
}

var ServerReferenceReadForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveHttp.ResponseWriter, arg2 *apiMoveHttp.Request, arg3 string) graph.ReferenceRead {
	return (&graph.Server{Server: apiMoveServer.Server}).ReferenceRead(arg0, arg1, arg2, arg3)
}

func ServerReferenceReadsForTest(v *server) **http.ServeMux { return &v.ReferenceReads }
