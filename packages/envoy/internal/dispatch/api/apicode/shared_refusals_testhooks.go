//go:build testhooks

package apicode

import "slices"

// SharedRefusals is each case that many /api/v2 routes meet: its one condition and its one code, in
// declaration order.
func SharedRefusals() []Refusal { return slices.Clone(sharedRefusals) }
