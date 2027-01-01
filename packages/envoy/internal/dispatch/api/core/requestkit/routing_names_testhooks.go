//go:build testhooks

package requestkit

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

// These names go when their last user names them in platform/routing.
type BodyKindForTest = routing.BodyKind

const (
	AsOfUnsetForTest  = routing.AsOfUnset
	BodyNoneForTest   = routing.BodyNone
	SightUnsetForTest = routing.SightUnset
)
