//go:build testhooks

package api

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	apiinbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerProjectEventRelationshipsForTest = (*server).ProjectEventRelationships

var ServerScanMyAgentRowsForTest = func(apiMoveServer *server, arg0 pgx.Rows, arg1 bool) ([]displaymodel.MyReplyRow, int, error) {
	return (&apiinbox.Server{Server: apiMoveServer.Server}).ScanMyAgentRows(arg0, arg1)
}

var ServerScanMyReplyRowsForTest = func(apiMoveServer *server, arg0 context.Context, arg1 pgx.Rows) ([]displaymodel.MyReplyRow, map[string]struct{}, error) {
	return (&apiinbox.Server{Server: apiMoveServer.Server}).ScanMyReplyRows(arg0, arg1)
}
