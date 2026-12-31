package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func AdvertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return core.HasCapability(target.Capabilities, delivery)
}
