package onepassword_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

// If this test fails because it is brittle, delete it.
func TestParseConfig(t *testing.T) {
	good := map[string]string{
		"BROKER_ONEPASSWORD_VAULT":          testVault,
		"BROKER_ONEPASSWORD_TOKEN_FILE":     "/run/secrets/onepassword-token",
		"BROKER_ONEPASSWORD_DAILY_REQUESTS": "900",
	}
	with := func(name, value string) func(string) string {
		vars := maps.Clone(good)
		if value == "" {
			delete(vars, name)
		} else {
			vars[name] = value
		}
		return func(n string) string { return vars[n] }
	}
	for _, c := range []struct {
		name, value, prefix, want string
	}{
		{"BROKER_ONEPASSWORD_VAULT", "", testPrefix, "BROKER_ONEPASSWORD_VAULT is required with BROKER_SECRETS_STORE=onepassword"},
		{"BROKER_ONEPASSWORD_TOKEN_FILE", "", testPrefix, "BROKER_ONEPASSWORD_TOKEN_FILE is required with BROKER_SECRETS_STORE=onepassword"},
		{"BROKER_ONEPASSWORD_DAILY_REQUESTS", "", testPrefix, "BROKER_ONEPASSWORD_DAILY_REQUESTS is required with BROKER_SECRETS_STORE=onepassword: the account's type and its other service accounts decide it"},
		{"BROKER_ONEPASSWORD_VAULT", "Agent", testPrefix, `BROKER_ONEPASSWORD_VAULT must be a 1Password vault id, 26 lowercase letters and digits, got "Agent"`},
		{"BROKER_ONEPASSWORD_VAULT", testVault + "a", testPrefix, `BROKER_ONEPASSWORD_VAULT must be a 1Password vault id, 26 lowercase letters and digits, got "` + testVault + `a"`},
		{"BROKER_ONEPASSWORD_DAILY_REQUESTS", "9", testPrefix, `BROKER_ONEPASSWORD_DAILY_REQUESTS must be a whole number from 10 to 1000000, got "9"`},
		{"BROKER_ONEPASSWORD_DAILY_REQUESTS", "1000001", testPrefix, `BROKER_ONEPASSWORD_DAILY_REQUESTS must be a whole number from 10 to 1000000, got "1000001"`},
		{"BROKER_ONEPASSWORD_DAILY_REQUESTS", "900.5", testPrefix, `BROKER_ONEPASSWORD_DAILY_REQUESTS must be a whole number from 10 to 1000000, got "900.5"`},
	} {
		_, err := parse(c.prefix, with(c.name, c.value))
		if err == nil || err.Error() != c.want {
			t.Errorf("ParseConfig and ParseOpen with %s=%q = %v, want %q", c.name, c.value, err, c.want)
		}
	}
	policyAlone := func(n string) string {
		if slices.Contains((onepassword.Backend{}).OpenVariables(), n) {
			t.Errorf("ParseConfig read %s, which is no policy setting", n)
		}
		return good[n]
	}
	if _, err := (onepassword.Backend{}).ParseConfig(testPrefix, policyAlone); err != nil {
		t.Errorf("ParseConfig: %v", err)
	}
	for _, prefix := range []string{"", "cipher", "Cipher-", "cipher_", "production/agent-secrets/", "cipher -", strings.Repeat("a", 64) + "-"} {
		_, err := onepassword.Backend{}.ParseConfig(prefix, with("", ""))
		want := "BROKER_SECRETS_PREFIX must be a 1Password title prefix of lowercase letters, digits and hyphens ending in -, at most 64 bytes, such as cipher-, got " + strconv.Quote(prefix)
		if err == nil || err.Error() != want {
			t.Errorf("ParseConfig(prefix %q) = %v, want %q", prefix, err, want)
		}
	}
	for _, prefix := range []string{testPrefix, "agent-secrets-", strings.Repeat("a", 63) + "-"} {
		cfg, err := parse(prefix, with("", ""))
		if err != nil {
			t.Fatalf("ParseConfig(prefix %q): %v", prefix, err)
		}
		if want := map[string]string{"onepassword_vault": testVault}; cfg.Store() != onepassword.Name || cfg.Prefix() != prefix || !maps.Equal(cfg.Settings(), want) {
			t.Errorf("Config = %s %s %v; want %s, %s and %v", cfg.Store(), cfg.Prefix(), cfg.Settings(), onepassword.Name, prefix, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBackendIsTheOnePasswordStore(t *testing.T) {
	b := onepassword.Backend{}
	if b.Name() != "onepassword" || b.ID() != "onepassword" || b.Development() {
		t.Errorf("Backend is %s (id %s), development %t; want onepassword, onepassword, no development store", b.Name(), b.ID(), b.Development())
	}
	if got := b.ServiceSDKs(); !slices.Equal(got, []string{"github.com/1password/onepassword-sdk-go"}) {
		t.Errorf("ServiceSDKs = %v, want the 1Password SDK", got)
	}
	if got, want := b.Variables(), []string{"BROKER_ONEPASSWORD_VAULT"}; !slices.Equal(got, want) {
		t.Errorf("Variables = %v, want %v", got, want)
	}
	if got, want := b.OpenVariables(), []string{"BROKER_ONEPASSWORD_TOKEN_FILE", "BROKER_ONEPASSWORD_DAILY_REQUESTS"}; !slices.Equal(got, want) {
		t.Errorf("OpenVariables = %v, want %v", got, want)
	}
	if got, want := b.RereadBudget(), (ratelimit.Limit{Every: 10 * time.Second, Burst: 4}); got != want {
		t.Errorf("RereadBudget = %+v, want %+v", got, want)
	}
	const item = "item000000000000000000000a"
	if got, want := onepassword.Source(testVault, item), onepassword.Name+":"+testVault+"/"+item; got != want {
		t.Errorf("Source = %s, want %s", got, want)
	}
}

func TestOpenStoreRefusesATokenFileItCannotUseAndPrintsNoneOfIt(t *testing.T) {
	const token = "ops_eyJzaWduSW5BZGRyZXNzIjoiZXhhbXBsZS4xcGFzc3dvcmQuY29tIn0"
	dir := t.TempDir()
	blank := filepath.Join(dir, "blank")
	if err := os.WriteFile(blank, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken")
	if err := os.WriteFile(broken, []byte(token[:20]+"\n"+token[20:]), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, row := range []struct {
		name, file, want string
		secrets          []string
	}{
		{"a file that does not exist", missing, "read the file BROKER_ONEPASSWORD_TOKEN_FILE names", []string{missing, dir}},
		{"the token itself, pasted where its path belongs", token, "read the file BROKER_ONEPASSWORD_TOKEN_FILE names", []string{token, token[:20]}},
		{"a blank file", blank, "the file BROKER_ONEPASSWORD_TOKEN_FILE names holds no token", []string{blank, dir}},
		{"a token with a line break inside it", broken, "holds white space inside its token", []string{broken, token[:20], token[20:]}},
	} {
		vars := map[string]string{"BROKER_ONEPASSWORD_VAULT": testVault, "BROKER_ONEPASSWORD_TOKEN_FILE": row.file, "BROKER_ONEPASSWORD_DAILY_REQUESTS": "900"}
		cfg, err := parse(testPrefix, func(n string) string { return vars[n] })
		if err != nil {
			t.Fatalf("%s: ParseConfig and ParseOpen: %v", row.name, err)
		}
		_, err = (onepassword.Backend{}).OpenStore(context.Background(), cfg, secretstore.OpenEnv{})
		if err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: OpenStore = %v, want a refusal saying %q", row.name, err, row.want)
			continue
		}
		for _, secret := range row.secrets {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the refusal %q prints %q, which the token file's variable may hold", row.name, err, secret)
			}
		}
	}
}

func TestOpenStoreWordsAFailedSignInByItsClass(t *testing.T) {
	const token = "ops_notAServiceAccountToken0000000000000000000000"
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"BROKER_ONEPASSWORD_VAULT": testVault, "BROKER_ONEPASSWORD_TOKEN_FILE": file, "BROKER_ONEPASSWORD_DAILY_REQUESTS": "900"}
	cfg, err := parse(testPrefix, func(n string) string { return vars[n] })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = (onepassword.Backend{}).OpenStore(ctx, cfg, secretstore.OpenEnv{Database: refusingDatabase{}})
	var words secretstore.Failure
	if !errors.As(err, &words) || !strings.Contains(err.Error(), "sign in to 1Password with the token BROKER_ONEPASSWORD_TOKEN_FILE names") {
		t.Fatalf("OpenStore with a token the SDK refuses = %v; want a secretstore.Failure naming the sign-in and the variable", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "start the 1Password SDK") {
		t.Errorf("the refusal %q prints the token or the SDK's own text", err)
	}
}

func parse(prefix string, getenv func(string) string) (secretstore.Config, error) {
	cfg, err := onepassword.Backend{}.ParseConfig(prefix, getenv)
	if err != nil {
		return nil, err
	}
	return onepassword.Backend{}.ParseOpen(cfg, getenv)
}

type refusingDatabase struct{}

func (refusingDatabase) InTx(context.Context, func(secretstore.Tx) error) error {
	return errors.New("the test's database takes no transaction")
}
