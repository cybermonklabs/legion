//go:build e2e

package daemon

import (
	"time"
)

func (f *composedOutside) withholdControllerTicks() {
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		tune := rig.tune
		rig.tune = func(o *overrides) {
			tune(o)
			o.controllerTicks = make(chan time.Time)
		}
	}
}
