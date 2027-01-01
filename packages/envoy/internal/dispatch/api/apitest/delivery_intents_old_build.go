//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const OldBuildAge = 2 * model.DeliveryClaimLapse
