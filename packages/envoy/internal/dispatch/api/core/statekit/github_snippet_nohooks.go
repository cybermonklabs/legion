//go:build !testhooks

package statekit

type snippetTestHooks struct{}

func (*snippetTestHooks) beforeClaimWait(string) {}

func (*snippetTestHooks) afterCompare() {}
