package google

// SettingsFields is what the google provider adds to GET /v1/settings.
type SettingsFields struct {
	// The audience a machine's Google identity token must carry at the token exchange
	// (BROKER_GOOGLE_OIDC_AUDIENCE), on either store; absent where no machine can trade one,
	// which is a broker that lists no VM service (Provider.Settings). A machine's `agent-secrets`
	// mints its identity token for this audience with no setting. No Kubernetes exchange audience
	// is named beside it: a pod's trade mints no launcher credential, so no machine could
	// register a session under it.
	ExchangeAudience string `json:"google_exchange_audience,omitempty"`
}

// Settings is what this provider adds to GET /v1/settings.
func (p *Provider) Settings() SettingsFields {
	if len(p.config.Machines) == 0 {
		return SettingsFields{}
	}
	return SettingsFields{ExchangeAudience: p.config.exchangeAudience()}
}
