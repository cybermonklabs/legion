package config

import (
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

func TestParseNATSClickHouseIssuer(t *testing.T) {
	account, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	accountPublic, _ := account.PublicKey()
	accountSeed, _ := account.Seed()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	userPublic, _ := user.PublicKey()
	userSeed, _ := user.Seed()
	for _, admitted := range []string{"", accountPublic} {
		got, err := ParseNATSClickHouseIssuer(admitted)
		if err != nil || got != admitted {
			t.Errorf("ParseNATSClickHouseIssuer(%q) = %q, %v; want it as given", admitted, got, err)
		}
	}
	for name, refused := range map[string]string{
		"a user key": userPublic, "an account seed": string(accountSeed), "a user seed": string(userSeed), "a word": "clickhouse",
	} {
		_, err := ParseNATSClickHouseIssuer(refused)
		if err == nil {
			t.Errorf("%s was taken as the issuer", name)
			continue
		}
		if !strings.Contains(err.Error(), NATSClickHouseIssuerVariable) || strings.Contains(err.Error(), refused) {
			t.Errorf("the refusal of %s = %q, want one naming %s and not the value", name, err, NATSClickHouseIssuerVariable)
		}
	}
}

func TestParseNATSClickHouseStagingIssuer(t *testing.T) {
	production, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	productionPublic, _ := production.PublicKey()
	staging, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	stagingPublic, _ := staging.PublicKey()
	stagingSeed, _ := staging.Seed()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	userPublic, _ := user.PublicKey()
	for _, admitted := range []struct{ staging, production string }{{"", ""}, {"", productionPublic}, {stagingPublic, ""}, {stagingPublic, productionPublic}} {
		got, err := ParseNATSClickHouseStagingIssuer(admitted.staging, admitted.production)
		if err != nil || got != admitted.staging {
			t.Errorf("ParseNATSClickHouseStagingIssuer(%q, %q) = %q, %v; want it as given", admitted.staging, admitted.production, got, err)
		}
	}
	for name, refused := range map[string]string{
		"a user key": userPublic, "an account seed": string(stagingSeed), "a word": "clickhouse-staging",
	} {
		_, err := ParseNATSClickHouseStagingIssuer(refused, productionPublic)
		if err == nil {
			t.Errorf("%s was taken as the staging issuer", name)
			continue
		}
		if !strings.Contains(err.Error(), NATSClickHouseStagingIssuerVariable) || strings.Contains(err.Error(), refused) {
			t.Errorf("the refusal of %s = %q, want one naming %s and not the value", name, err, NATSClickHouseStagingIssuerVariable)
		}
	}
	_, err = ParseNATSClickHouseStagingIssuer(productionPublic, productionPublic)
	if err == nil || !strings.Contains(err.Error(), NATSClickHouseStagingIssuerVariable) || !strings.Contains(err.Error(), NATSClickHouseIssuerVariable) || strings.Contains(err.Error(), productionPublic) {
		t.Errorf("the refusal of production's issuer as the staging issuer = %v, want one naming both settings and not the value", err)
	}

	env := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	_, err = loadNATSCallout(env(map[string]string{NATSClickHouseIssuerVariable: productionPublic, NATSClickHouseStagingIssuerVariable: productionPublic}), boot.Settings{})
	if err == nil || !strings.Contains(err.Error(), NATSClickHouseStagingIssuerVariable) {
		t.Errorf("loading production's issuer as the staging issuer = %v, want a refusal naming %s", err, NATSClickHouseStagingIssuerVariable)
	}
	_, err = loadNATSCallout(env(map[string]string{NATSClickHouseStagingIssuerVariable: stagingPublic}), boot.Settings{})
	if err == nil || !strings.Contains(err.Error(), "BROKER_NATS_URLS") {
		t.Errorf("loading the staging issuer alone = %v, want the auth service's refusal for want of BROKER_NATS_URLS", err)
	}
}
