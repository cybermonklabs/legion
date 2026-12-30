//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/going/agentwire"
)

func WireError(refusal *agentwire.Error) error {
	if refusal == nil {
		return nil
	}
	return refusal
}
