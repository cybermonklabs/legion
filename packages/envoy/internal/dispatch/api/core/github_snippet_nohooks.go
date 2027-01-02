//go:build !testhooks

package core

type snippetTestHooks struct{}

func (*snippetTestHooks) beforeClaimWait(string) {}

func (*snippetTestHooks) afterCompare() {}
