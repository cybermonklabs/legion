package oauth

const UserCodeAttempts = userCodeAttempts

func SetUserCodeDraws(p *Provider, draw func() (string, error)) {
	p.strategy.testNewUserCode = draw
}
