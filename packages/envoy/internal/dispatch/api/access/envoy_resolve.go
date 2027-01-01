package access

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func AdvertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	recorded := target.State == dispatchenvoy.StateStopped || target.FromRecord
	if recorded && len(target.Capabilities) == 0 {
		return true
	}
	return core.HasCapability(target.Capabilities, delivery)
}
