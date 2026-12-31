//go:build !testhooks

package core

import "context"

type prioritiesTestHooks struct{}

func (*prioritiesTestHooks) PriorityPageIsOff() bool { return false }

func (*prioritiesTestHooks) aroundPrioritySide(judge func(context.Context, []int16, bool) bool) func(context.Context, []int16, bool) bool {
	return judge
}
