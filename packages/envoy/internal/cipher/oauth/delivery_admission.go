package oauth

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func (p *Provider) DeliveryAdmission(ctx context.Context, owner string, pod identity.PodIdentity, container string, req oauthwire.DeliveryAdmissionRequest) (oauthwire.DeliveryAdmission, error) {
	var result oauthwire.DeliveryAdmission
	var err error
	switch req.Operation {
	case "open":
		err = p.store.OpenDeliveryPublisher(ctx, req.Publisher, owner, pod, container)
		result.Publisher, result.Ready = req.Publisher, err == nil
	case "check":
		err = p.store.CheckDeliveryPublisher(ctx, req.Publisher, owner, pod)
		result.Ready = err == nil
	case "begin":
		if req.Write == nil {
			return result, oauthstore.ErrPublicDeliveryClosed
		}
		result.Disposition, err = p.store.BeginPublicDelivery(ctx, req.Publisher, owner, pod, req.Promise, *req.Write, req.Public)
		result.Ready = err == nil && result.Disposition == oauthwire.DeliveryAdmitted
	case "settle":
		err = p.store.SettlePublicDelivery(ctx, req.Publisher, owner, pod, req.Promise, req.Disposition)
		result.Ready = err == nil
	case "close":
		result.Ready, err = p.store.ClosePublicDelivery(ctx, req.Project, req.Revision)
	default:
		err = oauthstore.ErrPublicDeliveryClosed
	}
	return result, err
}

func (p *Provider) CheckDeliveryPublisher(ctx context.Context, publisher, owner string, pod identity.PodIdentity) error {
	return p.store.CheckDeliveryPublisher(ctx, publisher, owner, pod)
}
