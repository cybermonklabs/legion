//go:build testhooks

package api

import (
	apiMoveContext "context"
	"net/http"
	apiMoveHttp "net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerActingReaderForTest = (*server).ActingReader

var ServerDocumentVersionAtForTest = (*server).DocumentVersionAt

var ServerGraphReaderForTest = (*server).GraphReader

var ServerInSettingsReadForTest = (*server).InSettingsRead

var ServerListReferenceReadsForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&graph.Server{Server: apiMoveServer.Server}).ListReferenceReads(arg0, arg1)
}

var ServerReferenceReadForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveHttp.ResponseWriter, arg2 *apiMoveHttp.Request, arg3 string) graph.ReferenceRead {
	return (&graph.Server{Server: apiMoveServer.Server}).ReferenceRead(arg0, arg1, arg2, arg3)
}

func ServerReferenceReadsForTest(v *server) **http.ServeMux { return &v.ReferenceReads }
