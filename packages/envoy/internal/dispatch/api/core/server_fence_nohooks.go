//go:build !testhooks

package core

type fenceTestHooks struct{}

func (*fenceTestHooks) RunBeforeFenceMount(string) {}

func (*fenceTestHooks) RunAfterFenceCheck() {}
