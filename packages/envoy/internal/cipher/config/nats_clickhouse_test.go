package config

import (
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
)

// BROKER_NATS_CLICKHOUSE_ISSUER takes an account public key, and nothing else: unset is no issuer,
// and a user key, a seed of either kind and a word are each refused naming the setting and never
// the value, so a seed pasted where the public key goes reaches no log.
//
// It fails on a build with no ClickHouse issuer (main), where the setting has no reader.
func TestParseNATSClickHouseIssuer(t *testing.T) {
	t.Parallel()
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
