package access

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	dispatchenvoy "github.com/cybermonklabs/legion/dispatch/internal/envoy"
)

func AdvertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	recorded := target.State == dispatchenvoy.StateStopped || target.FromRecord
	if recorded && len(target.Capabilities) == 0 {
		return true
	}
	return core.HasCapability(target.Capabilities, delivery)
}
