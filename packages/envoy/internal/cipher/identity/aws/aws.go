package aws

import (
	"errors"
	"regexp"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

// Kind is the kind of an account that is an AWS IAM role.
const Kind identity.Kind = "aws"

// AccountForm is how a setting writes an AWS account: the role's whole ARN.
const AccountForm = "arn:aws:iam::<account number>:role/<role name with its path>"

var rolePattern = regexp.MustCompile(`^arn:aws(?:-[a-z]+)*:iam::([0-9]{12}):role/(?:[!-<>-~]+/)?[A-Za-z0-9_+,.@-]{1,64}$`)

// Config is the AWS account whose roles sign in to the hub.
type Config struct {
	// BROKER_AWS_OIDC_ISSUER: the issuer URL of the AWS account whose roles sign in to the hub with a
	// token of sts:GetWebIdentityToken, such as
	// https://00000000-0000-0000-0000-000000000000.tokens.sts.global.api.aws. AWS gives each account
	// one of its own, which aws iam get-outbound-web-identity-federation-info prints once the account
	// has outbound web identity federation on. Only a token of this issuer is taken. Needs
	// BROKER_NATS_AWS_AUDIENCE. Unset, the broker takes no AWS role.
	Issuer string
	Keys   *oidc.Keys
	// BROKER_NATS_AWS_AUDIENCE: the audience an AWS role's token must carry at the NATS auth service,
	// for an entry of BROKER_NATS_SERVICES whose account is a role's ARN. The entry names the whole
	// role, its AWS account number included, and every task that runs as the role is that one
	// service. No other setting takes a role, and an edge-listener entry takes none, because an edge
	// listener also calls the broker's API. Needs BROKER_AWS_OIDC_ISSUER and BROKER_NATS_URLS. Unset,
	// an entry that names a role refuses the start.
	NATSAudience string
}

// Provider verifies the tokens of AWS roles for the NATS auth service. It trades none.
type Provider struct{ config Config }

var _ identity.Provider = (*Provider)(nil)

// New is the provider of c.
func New(c Config) *Provider { return &Provider{config: c} }

// Kind is the provider's kind.
func (p *Provider) Kind() identity.Kind { return Kind }

// TokenTypes is empty, because the token exchange takes no AWS token.
func (p *Provider) TokenTypes() []identity.TokenType { return nil }

// Listings is empty, because no AWS role is an identity of the token exchange.
func (p *Provider) Listings() []exchange.Listing { return nil }

// Decide refuses every trade.
func (p *Provider) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, errors.New("aws: an AWS role's token is traded for nothing")
}

// Principal is the name of a role, its ARN.
func (p *Provider) Principal(address string) string {
	if !rolePattern.MatchString(address) {
		return ""
	}
	return address
}
