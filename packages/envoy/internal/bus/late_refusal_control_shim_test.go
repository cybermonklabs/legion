//go:build testhooks

package bus

import "errors"

// ErrPublishUncertain does not exist on main. This control runs the new tests against main's bus, where
// no error is ever this one.
var ErrPublishUncertain = errors.New("bus: control shim: main has no uncertain publish outcome")
