package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

func TestTheOperatorEndsAnAWSRoleOnlyWhereTheHubTakesOne(t *testing.T) {
	const role = "arn:aws:iam::111122223333:role/envoy/example-fanout"
	settings, err := identityboot.Load(func(name string) string {
		return map[string]string{
			"BROKER_AWS_OIDC_ISSUER":   "https://0a1b2c3d-1111-4222-8333-444455556666.tokens.sts.global.api.aws",
			"BROKER_NATS_AWS_AUDIENCE": "envoy-nats",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	login := &natslogin.Database{Database: &logindb.Database{}}
	account, pods, err := endRoutes(config.NATSCallout{}, settings, login).Account(role)
	if want := (identity.Account{Kind: "aws", Address: role}); err != nil || account != want || pods {
		t.Errorf("Account(%s) = %v, %v, %v; want %v, whose tokens can end", role, account, pods, err, want)
	}
	if account, _, err := endRoutes(config.NATSCallout{}, identityboot.Settings{}, login).Account(role); err == nil {
		t.Errorf("Account(%s) = %v at a broker that takes no role, want a refusal", role, account)
	}
}
