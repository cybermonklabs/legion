package brokersettings

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
)

// DeploymentDrainSeconds is the broker's drain on both cloud deployments.
const DeploymentDrainSeconds = brokerstop.DefaultDrainSeconds

// DeploymentStopSeconds leaves time after the runtime deadline for signal delivery and process exit.
// Add any platform-specific preStop time separately.
func DeploymentStopSeconds(withCallout bool) int {
	const exitMargin = 5 * time.Second
	budget := brokerstop.For(time.Duration(DeploymentDrainSeconds)*time.Second, withCallout)
	return int((budget.Total() + exitMargin) / time.Second)
}
