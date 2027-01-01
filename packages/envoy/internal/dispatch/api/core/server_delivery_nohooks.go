//go:build !testhooks

package core

type deliveryTestHooks struct{}

func (*deliveryTestHooks) BeforeTreeStoreForAPI() (hold func()) { return func() {} }
