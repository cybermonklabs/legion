//go:build !testhooks

package statekit

type FenceTestHooks struct{}

func (*FenceTestHooks) RunBeforeFenceMount(string) {}

func (*FenceTestHooks) RunAfterFenceCheck() {}
