package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// InternalPrefix is the root of the calls that only Dispatch's own programs make. The public
// document and the index of /api/v2 name none of them.
const InternalPrefix = routing.InternalRoot

// RowAddress is the method and the pattern that a row declares, without the prefix.
type RowAddress struct {
	Method  string
	Pattern string
}
