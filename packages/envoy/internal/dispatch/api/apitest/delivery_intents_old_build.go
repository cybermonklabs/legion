//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const OldBuildAge = 2 * model.DeliveryClaimLapse
