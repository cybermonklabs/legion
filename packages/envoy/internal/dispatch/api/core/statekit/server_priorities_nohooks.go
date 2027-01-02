//go:build !testhooks

package statekit

import (
	"context"
)

type PrioritiesTestHooks struct{}

func (*PrioritiesTestHooks) PriorityPageIsOff() bool { return false }

func (*PrioritiesTestHooks) AroundPrioritySide(judge func(context.Context, []int16, bool) bool) func(context.Context, []int16, bool) bool {
	return judge
}
