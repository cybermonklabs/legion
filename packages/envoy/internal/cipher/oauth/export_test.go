package oauth

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

const UserCodeAttempts = userCodeAttempts

func SetUserCodeDraws(p *Provider, draw func() (string, error)) {
	p.strategy.testNewUserCode = draw
}

// SetPolicy gives p the broker's policy, which a fixture can load only once p's own database is open.
func SetPolicy(p *Provider, current *policy.Current) { p.policy = current }

// HeadPolicy is the set a caller of p's broker is checked under now.
func HeadPolicy(ctx context.Context, p *Provider) (*policy.Set, error) {
	return p.policy.AtHeadGeneration(ctx)
}
