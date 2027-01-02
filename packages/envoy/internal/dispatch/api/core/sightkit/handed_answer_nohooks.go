//go:build !testhooks

package sightkit

type handedHooks struct{}

func (*handedHooks) broken(string) bool { return false }
