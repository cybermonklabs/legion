package aws

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

const SubjectTokenType = oauthwire.SubjectTokenTypeAWS

const principalPrefix = "aws:"

const (
	noRole      = "the AWS token names no role of the account that issued it, so it names no caller (ask sts:GetWebIdentityToken for it with the SubjectMode AWSIdentity, as the role itself)"
	noRoleBrief = "the AWS token names no role of its account"
)

type Provider struct {
	config Config
	keys   *exchangeKeys
}

func (p *Provider) Kind() identity.Kind { return Kind }

func (p *Provider) TokenTypes() []identity.TokenType {
	if !p.config.Exchanges() {
		return nil
	}
	return []identity.TokenType{{
		Name: SubjectTokenType, Issuer: p.config.Issuer, Audience: p.config.Audience, Keys: p.keys,
		Tolerance: time.Hour, Launcher: identity.LauncherMachine,
	}}
}

func (c Config) listings() []exchange.Listing {
	var listings []exchange.Listing
	for _, role := range slices.Sorted(maps.Keys(c.byRole)) {
		listings = append(listings, exchange.Listing{
			Where: MachineRolesVariable, Principal: principalPrefix + role, Service: c.byRole[role],
		})
	}
	return listings
}

func (p *Provider) Listings() []exchange.Listing { return p.config.listings() }

func (p *Provider) Principal(address string) string {
	if !awsoidc.ValidRoleARN(address) {
		return ""
	}
	return principalPrefix + address
}

func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	role, err := awsoidc.RoleFromVerifiedClaims(trade.Subject)
	if err != nil {
		return exchange.Claims{}, err
	}
	if role.Issuer != p.config.Issuer {
		return exchange.Claims{}, oidc.ErrIssuer
	}
	service, listed := p.config.byRole[role.ARN]
	if !listed {
		return exchange.Claims{}, fmt.Errorf("%w: %s lists no entry for the IAM role", exchange.ErrNoEntry, MachineRolesVariable)
	}
	if len(trade.Projects) != 0 {
		return exchange.Claims{}, fmt.Errorf("%w: the IAM role trades as the service %s", exchange.ErrProjectsNoPerson, service)
	}
	session, err := exchange.ResolveSession("", trade.Session, role.ARN)
	if err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{
		Session: session, Principal: p.Principal(role.ARN), Service: service, Fleet: service, Scope: exchange.ProjectScopePerson,
	}, nil
}

func (p *Provider) LauncherSubject(trade identity.Trade, _ exchange.Claims, thumbprint string) (subject, host string) {
	role, _ := trade.Subject["sub"].(string)
	return p.Principal(role) + "#" + thumbprint, role
}

func (p *Provider) ReadSubject(subject string) (identity.Subject, bool) {
	arn, tagged := strings.CutPrefix(subject, principalPrefix)
	separator := strings.LastIndexByte(arn, '#')
	if !tagged || separator < 0 || separator == len(arn)-1 || !awsoidc.ValidRoleARN(arn[:separator]) {
		return identity.Subject{}, false
	}
	role := arn[:separator]
	return identity.Subject{
		Kind: identity.SubjectMachine, Account: identity.Account{Kind: Kind, Address: role}, Principal: p.Principal(role),
	}, true
}

type callerVerifier struct {
	issuer         string
	verifier       *awsoidc.Verifier
	requireAccount bool
}

func (v callerVerifier) Kind() identity.Kind         { return Kind }
func (v callerVerifier) TakesIssuer(iss string) bool { return iss == v.issuer }

func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	role, err := v.verifier.Verify(ctx, raw)
	if errors.Is(err, awsoidc.ErrNoRole) || (err == nil && v.requireAccount && role.AWSAccount == "") {
		return identity.Caller{}, &identity.NoAccountError{Reason: noRole, Brief: noRoleBrief}
	}
	if err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{
		Account: identity.Account{Kind: Kind, Address: role.ARN}, Subject: role.ARN, IssuedAt: role.IssuedAt, Expiry: role.Expiry,
	}, nil
}

type exchangeKeys struct {
	issuer string
	set    *oidc.IssuerSet
}

func (k exchangeKeys) Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	if alg != "RS256" {
		return nil, oidc.ErrSignature
	}
	return k.set.Key(ctx, k.issuer, kid, alg)
}
