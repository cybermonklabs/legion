package oauth

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func (p *Provider) FenceDeliveryPod(ctx context.Context,publisher,issuer,namespace,fencer string,receipt *oauthwire.DeliveryFenceReceipt) (oauthwire.DeliveryFenceResponse,error) {
	return p.store.FenceDeliveryPod(ctx,publisher,issuer,namespace,fencer,receipt)
}
