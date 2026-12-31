//go:build !testhooks

package core

type hubTestHooks struct{}

func (*hubTestHooks) note(deliveryHubNote) {}

type generationTestHooks struct{}

func newGenerationTestHooks() generationTestHooks { return generationTestHooks{} }

func (*generationTestHooks) catchUpAsked() <-chan chan struct{} { return nil }
