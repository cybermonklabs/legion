package oauth

// UserCodeAttempts is userCodeAttempts, the draws one device authorization makes before it fails.
const UserCodeAttempts = userCodeAttempts

// SetUserCodeDraws makes p's device authorizations draw their user codes from draw in place of
// NewUserCode, so a test can draw a code a stored device code already holds. Set it before p
// serves a device authorization.
func SetUserCodeDraws(p *Provider, draw func() (string, error)) {
	p.strategy.testNewUserCode = draw
}
