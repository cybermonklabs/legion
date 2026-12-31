//go:build !testhooks

package core

type LiveSocketShut struct{}

func (*LiveSocketShut) Open() {}

func (*LiveSocketShut) asked() <-chan struct{} { return nil }

func (*LiveSocketShut) codeAndReason() (int, string) { return 0, "" }
