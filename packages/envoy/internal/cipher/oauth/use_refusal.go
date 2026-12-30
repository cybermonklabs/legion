package oauth

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func (p *Provider) recordFinalUseRefusal(ctx context.Context, session string, number int64, cause error) {
	if p.uses == nil || !errors.Is(cause, oauthstore.ErrUseUnconfirmed) {
		return
	}
	a, err := p.store.ReadUseAdmission(ctx, session, number)
	if err == nil {
		err = p.store.RecordUseCost(ctx, a, p.uses.clock.Now())
	}
	if err == nil {
		err = p.store.RefuseUseCost(ctx, number)
	}
	if err != nil {
		p.uses.log.Warn("broker session use refusal measurement failed", "error", err)
	}
	p.uses.notify()
}
