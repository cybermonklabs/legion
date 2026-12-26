//go:build !testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func resultsMissPermit(permit func(context.Context) error) func(context.Context) error {
	return permit
}

func (*comparisonReader) resultsHoldOverride(context.Context, string, string, string, causeKey) (heldAnswer[delivery.HoldAnswer], bool) {
	return heldAnswer[delivery.HoldAnswer]{}, false
}
