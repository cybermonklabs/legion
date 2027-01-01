//go:build !testhooks

package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type LiveSocketShut struct{}

func (*LiveSocketShut) AfterAgeStarts(clock.Timer) {}

func (*LiveSocketShut) AroundAge(code int, reason string) (int, string) { return code, reason }

// LiveSocketHooks is empty: the production build runs no code of a test's between two frames.
type LiveSocketHooks struct{}

func (LiveSocketHooks) beforePick(*LiveSocket, bool) {}

type openSocketsTestHooks struct{}

func (*openSocketsTestHooks) afterOpen(*LiveSocket) {}

func (*openSocketsTestHooks) afterClose(*LiveSocket) {}
