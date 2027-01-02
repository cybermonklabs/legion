//go:build testhooks

package storetest

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func observeStore(mounted func(route string), sent func(ctx context.Context, sql string, args []any)) {
	store.ObserveMountedRoutesForTest(mounted)
	store.ObserveRequestStatementsForTest(sent)
}

func watchRequestViewers(ctx context.Context, see func(sql, role string, viewer store.Viewer)) context.Context {
	return store.WithRequestViewerObserverForTest(ctx, func(_ context.Context, state store.RequestViewerStateForTest) {
		see(state.SQL, state.Role, state.Viewer)
	})
}

func eventKeyFunctions() []string { return store.EventKeyFunctionsForTest() }

func routeOf(ctx context.Context) string { return store.RouteOf(ctx) }
