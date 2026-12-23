package oauth

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// PrepareDeliveryRegistration records a verified credential without keeping the raw token.
func (p *Provider) PrepareDeliveryRegistration(ctx context.Context, id, owner, token string, credential oauthwire.DeliveryCredential) (oauthwire.DeliveryRegistration, error) {
	return p.store.PrepareDeliveryRegistration(ctx, id, owner, p.deliveryCredentialID(ctx, token, credential), credential)
}

// CheckDeliveryRegistration compares the already verified credential with the immutable address.
func (p *Provider) CheckDeliveryRegistration(ctx context.Context, id, owner, token string, credential oauthwire.DeliveryCredential, activate bool) (oauthwire.DeliveryRegistration, error) {
	return p.store.CheckDeliveryRegistration(ctx, id, owner, p.deliveryCredentialID(ctx, token, credential), credential, activate)
}

func (p *Provider) ActivateDeliveryRegistration(ctx context.Context, id, owner, token, publisher string, credential oauthwire.DeliveryCredential) (oauthwire.DeliveryRegistration, error) {
	return p.store.CheckDeliveryRegistration(ctx, id, owner, p.deliveryCredentialID(ctx, token, credential), credential, true, publisher)
}

func (p *Provider) CloseDeliveryRegistration(ctx context.Context, id, owner, token string, credential oauthwire.DeliveryCredential) (oauthwire.DeliveryRegistration, error) {
	return p.store.CloseDeliveryRegistration(ctx, id, owner, p.deliveryCredentialID(ctx, token, credential), credential)
}

func (p *Provider) RetiredDeliveryRegistration(ctx context.Context, id, owner string) (oauthwire.DeliveryRegistration, error) {
	return p.store.RetiredDeliveryRegistration(ctx, id, owner)
}

func (p *Provider) DeliveryRelayOwner(ctx context.Context, id, session, owner, publisher string) (oauthwire.DeliveryRegistration, error) {
	return p.store.DeliveryRelayOwner(ctx, id, session, owner, publisher)
}

func (p *Provider) deliveryCredentialID(ctx context.Context, token string, credential oauthwire.DeliveryCredential) string {
	if credential.EdgeTokenID != "" {
		return credential.EdgeTokenID
	}
	return p.strategy.AccessTokenSignature(ctx, token)
}

func (p *Provider) DeliveryAddress(ctx context.Context, req oauthwire.DeliveryAddressRequest) (oauthwire.DeliveryAddress, error) {
	return p.store.DeliveryAddress(ctx, req)
}
