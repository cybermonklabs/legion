// Package aws is the broker's identity provider for AWS: an STS web identity token
// (GetWebIdentityToken), verified as an OIDC token of the AWS account's STS issuer and presented
// to the NATS auth service by a service whose BROKER_NATS_SERVICES entry names its IAM role. It
// takes no part in the RFC 8693 exchange, and no caller of the broker's API presents one.
package aws

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

const Kind identity.Kind = "aws"

type Config struct {
	// BROKER_AWS_STS_ISSUER: the issuer of the AWS account's STS web identity tokens, the issuer URL
	// of the account's outbound identity federation, such as
	// https://<id>.tokens.sts.global.api.aws. One URL: every token the broker takes from an IAM role
	// carries it as its iss, and the broker reads its OpenID discovery document and key set at
	// start, which fails while they cannot be read. Needs BROKER_NATS_AWS_AUDIENCE, and is needed by
	// it. Unset, the broker takes no STS web identity token.
	Issuer string
	Keys   *oidc.Keys
	// BROKER_NATS_AWS_AUDIENCE: the audience an STS web identity token must carry for the NATS auth
	// service to take it from a service that a BROKER_NATS_SERVICES entry names by its IAM role,
	// written as the role's ARN with its path, arn:aws:iam::<account id>:role/<path/><name>, such as
	// listener/example-hub/*=arn:aws:iam::111122223333:role/envoy/example-listener. The service is
	// that entry's only where the token's iss is BROKER_AWS_STS_ISSUER and the principal_id of its
	// https://sts.amazonaws.com/ claim is that role's ARN, which STS writes for every session of the
	// role, whatever the token's sub holds; the token is refused, as every service's is, when it
	// names no iat or lives longer than an hour. Such an entry names no issuer after the role, since
	// BROKER_AWS_STS_ISSUER is its one, and an IAM role is refused for an edge listener, which also
	// calls the broker's API, in BROKER_API_ACCOUNTS, and in BROKER_PANE_REGISTRARS, since the
	// exchange takes no STS web identity token. Needs BROKER_AWS_STS_ISSUER and the NATS auth
	// service's own settings. Unset, an entry that names an IAM role refuses the start.
	NATSAudience string
}

type Provider struct{ config Config }

var _ identity.Provider = (*Provider)(nil)

func New(c Config) *Provider { return &Provider{config: c} }

func (p *Provider) Kind() identity.Kind { return Kind }

// TokenTypes is empty: no STS web identity token is traded at the exchange.
func (p *Provider) TokenTypes() []identity.TokenType { return nil }

func (p *Provider) Listings() []exchange.Listing { return nil }

func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, fmt.Errorf("aws: the %s token type is not one this provider decides: it decides none", trade.TokenType)
}

// Principal is empty: an IAM role is no principal of the exchange.
func (p *Provider) Principal(string) string { return "" }
