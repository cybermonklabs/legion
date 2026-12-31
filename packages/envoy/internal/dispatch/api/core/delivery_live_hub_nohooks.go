//go:build !testhooks

package core

type hubTestHooks struct{}

func (*hubTestHooks) note(deliveryHubNote) {}

type generationTestHooks struct{}

func (*generationTestHooks) beforeHear() (ended func()) { return func() {} }
