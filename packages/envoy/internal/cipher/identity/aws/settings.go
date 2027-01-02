package aws

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

var (
	_ identity.ProviderConfig     = Config{}
	_ identity.ServingConfig      = Config{}
	_ identity.IssuerNamingConfig = Config{}
	_ identity.NATSAudienceConfig = Config{}
	_ identity.LoggingConfig      = Config{}
)

// LoadConfig reads the provider's two settings, which are set together or not at all.
func LoadConfig(getenv func(string) string) (Config, error) {
	issuer, audience, err := oidc.ConfigFromEnv(getenv, "BROKER_AWS_OIDC_ISSUER", "BROKER_NATS_AWS_AUDIENCE")
	if err != nil {
		return Config{}, err
	}
	return Config{Issuer: issuer, NATSAudience: audience}, nil
}

// ParseAccount reads account as a role's ARN. claimed is false for the account of another kind.
func ParseAccount(setting, text, account string) (parsed identity.Account, claimed bool, err error) {
	if !strings.HasPrefix(account, "arn:") {
		return identity.Account{}, false, nil
	}
	if !rolePattern.MatchString(account) {
		return identity.Account{}, true, fmt.Errorf("%s must name an AWS role by its whole ARN, %s, with no = in it, got %q", setting, AccountForm, text)
	}
	return identity.Account{Kind: Kind, Address: account}, true, nil
}

// Serves refuses each use but the hub's.
func (c Config) Serves(use identity.Use, site identity.Site) error {
	switch {
	case use != identity.UseNATS && site.Edge:
		return fmt.Errorf("%s entry %q names an AWS role as an edge listener, which also calls the broker's API, and the API takes no AWS role", site.Setting, site.Entry)
	case use != identity.UseNATS:
		return fmt.Errorf("%s names an AWS role, and only BROKER_NATS_SERVICES takes one", site.Setting)
	case c.NATSAudience == "":
		return fmt.Errorf("%s lists %s, an AWS role, and BROKER_NATS_AWS_AUDIENCE is unset, so its token could not be verified", site.Setting, site.Entry)
	}
	return nil
}

// EntryIssuers refuses an entry that names an issuer, since BROKER_AWS_OIDC_ISSUER names the one there is.
func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	if names != "" {
		return nil, fmt.Errorf("%s names an issuer on an AWS role, got %q: BROKER_AWS_OIDC_ISSUER names the one issuer of roles' tokens, so name none", setting, text)
	}
	return nil, nil
}

// Open reads the issuer's keys and builds the provider, where the settings are set.
func (c Config) Open(_ context.Context, keys identity.Keys) (identity.Opened, error) {
	if c.NATSAudience == "" {
		return identity.Opened{Provider: New(c)}, nil
	}
	var err error
	if c.Keys, err = keys(c.Issuer); err != nil {
		return identity.Opened{}, err
	}
	p := New(c)
	return identity.Opened{Provider: p, Callers: map[identity.Use]identity.CallerVerifier{
		identity.UseNATS: p.CallerVerifier([]string{c.NATSAudience}),
	}}, nil
}

// ExchangeListings is empty, as Provider.Listings is.
func (c Config) ExchangeListings() ([]exchange.Listing, error) { return nil, nil }

// Exchanges is false: the token exchange takes no AWS token.
func (c Config) Exchanges() bool { return false }

// ExchangeFields is empty, as Exchanges is false.
func (c Config) ExchangeFields() []any { return nil }

// NATSAudienceSet reports whether BROKER_NATS_AWS_AUDIENCE has a value.
func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }

// LogSettings logs the issuer and the audience, where they are set.
func (c Config) LogSettings() {
	if c.NATSAudience != "" {
		slog.Info("aws role identity at the hub", "issuer", redact.URL(c.Issuer), "audience", c.NATSAudience)
	}
}
