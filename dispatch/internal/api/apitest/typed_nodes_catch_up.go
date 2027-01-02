//go:build testhooks

package apitest

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func ZeroFormsMemo[M any](func(context.Context, refs.OwedQueue, refs.Owed, M) (docs.RefsFormsTick, error)) M {
	var memo M
	return memo
}
