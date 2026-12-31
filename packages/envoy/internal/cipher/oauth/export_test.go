package oauth

import "context"

const UserCodeAttempts = userCodeAttempts

func SetUserCodeDraws(p *Provider, draw func() (string, error)) {
	p.strategy.testNewUserCode = draw
}

func (p *Provider) NumberSessionUses(ctx context.Context) { p.numberSessionUses(ctx) }

func (p *Provider) MeasureSessionUses(ctx context.Context) error {
	return p.uses.measure(ctx)
}
