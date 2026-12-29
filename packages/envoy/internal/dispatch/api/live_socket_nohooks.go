//go:build !testhooks

package api

type liveSocketShut struct{}

func (*liveSocketShut) open() {}

func (*liveSocketShut) asked() <-chan struct{} { return nil }

func (*liveSocketShut) codeAndReason() (int, string) { return 0, "" }
