package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/going"
)

type GoingEvent struct {
	Sequence int
	Event    going.Event
}
