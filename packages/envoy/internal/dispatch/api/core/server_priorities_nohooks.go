//go:build !testhooks

package core

type prioritiesTestHooks struct{}

func (*prioritiesTestHooks) PriorityPageIsOff() bool { return false }

func (*prioritiesTestHooks) beforePrioritySide() (drops, fixed bool) { return false, false }
