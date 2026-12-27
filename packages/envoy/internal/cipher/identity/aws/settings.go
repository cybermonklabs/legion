package aws

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	_ identity.ProviderConfig     = Config{}
	_ identity.ServingConfig      = Config{}
	_ identity.IssuerNamingConfig = Config{}
	_ identity.NATSAudienceConfig = Config{}
)

// AccountForm is how an IAM role is written wherever the broker's settings name one.
const AccountForm = "arn:aws:iam::<account id>:role/<path/><name>"

var rolePattern = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/(?:[A-Za-z0-9+.@_-]+/)*[A-Za-z0-9+.@_-]{1,64}$`)

func LoadConfig(getenv func(string) string) (Config, error) {
	issuer, audience, err := oidc.ConfigFromEnv(getenv, "BROKER_AWS_STS_ISSUER", "BROKER_NATS_AWS_AUDIENCE")
	if err != nil {
		return Config{}, err
	}
	return Config{Issuer: issuer, NATSAudience: audience}, nil
}

// ParseAccount reads an ARN as an IAM role, and refuses, naming setting and text, an ARN of any
// other form: an assumed-role session's names one session of a role, never the role, and a role
// whose name or path holds = or , cannot be written in an entry those separate.
func ParseAccount(setting, text, account string) (identity.Account, bool, error) {
	if !strings.HasPrefix(account, "arn:") {
		return identity.Account{}, false, nil
	}
	if !rolePattern.MatchString(account) {
		return identity.Account{}, true, fmt.Errorf("%s names an ARN that is no IAM role's, got %q: name the role as %s, its path and name of letters, digits and +.@_- alone, and never an assumed-role session", setting, text, AccountForm)
	}
	return identity.Account{Kind: Kind, Address: account}, true, nil
}

func (c Config) Serves(use identity.Use, site identity.Site) error {
	switch {
	case use == identity.UseAPI && site.Edge:
		return fmt.Errorf("%s entry %q names an IAM role as an edge listener, which calls the broker's API, and the broker takes an IAM role's STS web identity token only from a NATS service", site.Setting, site.Entry)
	case use == identity.UseAPI:
		return fmt.Errorf("%s names an IAM role, and the broker takes an IAM role's STS web identity token only from a service BROKER_NATS_SERVICES lists", site.Setting)
	case use == identity.UseExchange:
		return fmt.Errorf("%s names an IAM role, got %q, and the token exchange takes no STS web identity token, so no identity of that role trades there; the broker takes one only from a service BROKER_NATS_SERVICES lists", site.Setting, site.Entry)
	case c.NATSAudience == "":
		return fmt.Errorf("%s lists %s, an IAM role, and BROKER_NATS_AWS_AUDIENCE is unset, so its token could not be verified", site.Setting, site.Entry)
	}
	return nil
}

func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	if names != "" {
		return nil, fmt.Errorf("%s names an issuer on an IAM role, got %q: BROKER_AWS_STS_ISSUER is that role's one issuer, so name none", setting, text)
	}
	return nil, nil
}

func (c Config) Open(_ context.Context, keys identity.Keys) (identity.Opened, error) {
	if c.NATSAudience == "" {
		return identity.Opened{Provider: New(c)}, nil
	}
	var err error
	if c.Keys, err = keys(c.Issuer); err != nil {
		return identity.Opened{}, err
	}
	p := New(c)
	return identity.Opened{Provider: p, Callers: map[identity.Use]identity.CallerVerifier{identity.UseNATS: p.CallerVerifier([]string{c.NATSAudience})}}, nil
}

func (c Config) ExchangeListings() ([]exchange.Listing, error) { return nil, nil }

func (c Config) Exchanges() bool { return false }

func (c Config) ExchangeFields() []any { return nil }

func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }
