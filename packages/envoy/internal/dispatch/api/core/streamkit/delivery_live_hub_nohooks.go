//go:build !testhooks

package streamkit

type HubTestHooks struct{}

func (*HubTestHooks) Note(DeliveryHubNote) {}

type GenerationTestHooks struct{}

func (*GenerationTestHooks) BeforeHear() (ended func()) { return func() {} }
