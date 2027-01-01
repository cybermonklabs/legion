//go:build testhooks

package api

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of plain alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerWriteAdviceForTest = func(s *server, ctx context.Context, tx pgx.Tx, route string, issueKey string, actor model.Actor, asks documentkit.AdviceAsks, status string, appending string, opensAQuestion bool) *displaymodel.WriteAdvice {
	return documentkit.Of(s.Server).WriteAdvice(ctx, tx, route, issueKey, actor, asks, status, appending, opensAQuestion)
}
