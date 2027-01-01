//go:build !testhooks

package core

type LiveSocketShut struct{}

func (*LiveSocketShut) Open() {}

func (*LiveSocketShut) asked() <-chan struct{} { return nil }

func (*LiveSocketShut) afterAsked(*LiveSocket) {}

// LiveSocketHooks is empty: the production build runs no code of a test's between two frames.
type LiveSocketHooks struct{}

func (LiveSocketHooks) beforePick(*LiveSocket, bool) {}

type openSocketsTestHooks struct{}

func (*openSocketsTestHooks) afterOpen(*LiveSocket) {}

func (*openSocketsTestHooks) afterClose(*LiveSocket) {}
