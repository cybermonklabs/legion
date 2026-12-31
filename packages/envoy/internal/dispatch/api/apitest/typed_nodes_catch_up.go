//go:build testhooks

package apitest

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func ZeroFormsMemo[M any](func(context.Context, refs.OwedQueue, refs.Owed, M) (docs.RefsFormsTick, error)) M {
	var memo M
	return memo
}
