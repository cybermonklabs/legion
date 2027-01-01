//go:build !testhooks

package core

type deliveryTestHooks struct{}

func (*deliveryTestHooks) beforeTreeStore() (hold func()) { return func() {} }
