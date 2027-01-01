package oidcissuer_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/oidcissuer"
)

const (
	issuerURL       = "https://actors.example"
	audience        = "https://cipher.example"
	accountPointer  = "/actor.example/space"
	instancePointer = "/actor.example/uid"
	account         = "oidc:actors:team-a"
	person          = "ada@example.com"
	project         = "EXAMPLE"
)

func issuersValue(url string) string {
	return "actors=" + url + "=" + audience + "=" + accountPointer + "=" + instancePointer
}

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadConfigReadsTheIssuersAndTheAccounts(t *testing.T) {
	cfg, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting: issuersValue(issuerURL) + " workers=https://workers.example:8443=https://cipher.example:9443=/sub=/claims~1instance/0",
		oidcissuer.AccountsSetting: account + "=" + project + "=" + person + " oidc:actors:solo==" + person + "=solo-session" +
			" oidc:workers:robot==",
	}))
	if err != nil {
		t.Fatalf("LoadConfig = %v, want the two issuers and three accounts", err)
	}
	if len(cfg.Issuers) != 2 || cfg.Issuers[0].Name != "actors" || cfg.Issuers[0].URL != issuerURL || cfg.Issuers[0].Audience != audience ||
		cfg.Issuers[0].Account.String() != accountPointer || cfg.Issuers[0].Instance.String() != instancePointer ||
		cfg.Issuers[1].Name != "workers" || cfg.Issuers[1].Instance.String() != "/claims~1instance/0" {
		t.Errorf("Issuers = %+v, want actors and workers as written", cfg.Issuers)
	}
	want := []oidcissuer.AccountEntry{
		{Account: account, Project: project, Person: person},
		{Account: "oidc:actors:solo", Person: person, Session: "solo-session"},
		{Account: "oidc:workers:robot"},
	}
	if len(cfg.Accounts) != len(want) {
		t.Fatalf("Accounts = %+v, want %+v", cfg.Accounts, want)
	}
	for i := range want {
		if cfg.Accounts[i] != want[i] {
			t.Errorf("Accounts[%d] = %+v, want %+v", i, cfg.Accounts[i], want[i])
		}
	}
	empty, err := oidcissuer.LoadConfig(env(nil))
	if err != nil || len(empty.Issuers) != 0 || len(empty.Accounts) != 0 || empty.Exchanges() || empty.ExchangeFields() != nil {
		t.Errorf("LoadConfig(nothing set) = %+v, %v; want no issuer, no account and no exchange line fields", empty, err)
	}
}

func TestLoadConfigRefusesMalformedSettings(t *testing.T) {
	good := issuersValue(issuerURL)
	for _, row := range []struct {
		name, issuers, accounts string
		words                   []string
	}{
		{"four fields", "actors=" + issuerURL + "=" + audience + "=" + accountPointer, "", []string{oidcissuer.IssuersSetting, "entry 1", "five fields"}},
		{"a name that is no DNS label", "Actors=" + issuerURL + "=" + audience + "=" + accountPointer + "=" + instancePointer, "", []string{"entry 1", "DNS label"}},
		{"an http issuer off loopback", issuersValue("http://actors.example"), "", []string{"entry 1", "not https"}},
		{"http on localhost by name", issuersValue("http://localhost:8080"), "", []string{"entry 1", "not https"}},
		{"an issuer with a path", issuersValue("https://actors.example/tenant"), "", []string{"entry 1", "has a path"}},
		{"an issuer with a trailing slash", issuersValue("https://actors.example/"), "", []string{"entry 1", "has a path"}},
		{"an issuer with a user name", issuersValue("https://user@actors.example"), "", []string{"entry 1", "user name"}},
		{"an audience with a path", "actors=" + issuerURL + "=https://cipher.example/x=" + accountPointer + "=" + instancePointer, "", []string{"entry 1", "audience"}},
		{"an audience that is not https", "actors=" + issuerURL + "=cipher=" + accountPointer + "=" + instancePointer, "", []string{"entry 1", "audience"}},
		{"a claim that is no pointer", "actors=" + issuerURL + "=" + audience + "=actor.example=" + instancePointer, "", []string{"account claim", "opens with /"}},
		{"a pointer with a bad escape", "actors=" + issuerURL + "=" + audience + "=" + accountPointer + "=/a~2b", "", []string{"instance claim", "~0 or ~1"}},
		{"a pointer with an empty token", "actors=" + issuerURL + "=" + audience + "=/a//b=" + instancePointer, "", []string{"account claim", "empty reference token"}},
		{"one claim for both", "actors=" + issuerURL + "=" + audience + "=" + accountPointer + "=" + accountPointer, "", []string{"one claim"}},
		{"a name twice", good + " actors=https://other.example=" + audience + "=/a=/b", "", []string{"entries 1 and 2", "actors"}},
		{"a URL twice", good + " other=" + issuerURL + "=" + audience + "=/a=/b", "", []string{"entries 1 and 2", "one issuer URL"}},
		{"accounts with no issuer", "", account + "=" + project + "=" + person, []string{oidcissuer.AccountsSetting, oidcissuer.IssuersSetting}},
		{"an account of no oidc form", good, "system:serviceaccount:ns:sa=" + project + "=" + person, []string{oidcissuer.AccountsSetting, "entry 1", "oidc:<issuer name>"}},
		{"an account of an unlisted issuer", good, "oidc:workers:team-a=" + project + "=" + person, []string{"entry 1", "workers"}},
		{"an account with no value", good, "oidc:actors:=" + project + "=" + person, []string{"entry 1", "oidc:<issuer name>"}},
		{"a project with no person", good, account + "=" + project + "=", []string{"entry 1", "no person"}},
		{"an account twice", good, account + "=" + project + "=" + person + " " + account + "==" + person, []string{"twice", account}},
		{"a fixed pod/ session", good, account + "==" + person + "=pod/abc", []string{"entry 1", "pod/"}},
		{"a fixed daemon session", good, account + "=" + project + "=" + person + "=legion-daemon:" + project, []string{"entry 1", "legion-daemon:"}},
		{"too few fields", good, account + "=" + project, []string{"entry 1", "<oidc account>=<project>=<person>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := oidcissuer.LoadConfig(env(map[string]string{oidcissuer.IssuersSetting: row.issuers, oidcissuer.AccountsSetting: row.accounts}))
			if err == nil {
				t.Fatal("LoadConfig took it, want a refusal")
			}
			for _, word := range row.words {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("LoadConfig = %v, want it to name %q", err, word)
				}
			}
			if strings.Contains(err.Error(), "actors.example") || strings.Contains(err.Error(), "localhost:8080") {
				t.Errorf("LoadConfig = %v, which repeats an issuer URL", err)
			}
		})
	}
}

func TestLoadConfigTakesALoopbackIssuerOverHTTPForTests(t *testing.T) {
	for _, url := range []string{"http://127.0.0.1:41234", "http://[::1]:41234"} {
		if _, err := oidcissuer.LoadConfig(env(map[string]string{oidcissuer.IssuersSetting: issuersValue(url)})); err != nil {
			t.Errorf("LoadConfig(%s) = %v, want a test's local issuer taken", url, err)
		}
	}
}

func TestParseRegisteredAccount(t *testing.T) {
	cfg, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting: issuersValue(issuerURL), oidcissuer.AccountsSetting: account + "=" + project + "=" + person,
	}))
	if err != nil {
		t.Fatal(err)
	}
	const setting = "BROKER_POD_REGISTRARS"
	if got, claimed, err := cfg.ParseRegisteredAccount(setting, "r="+account, account); err != nil || !claimed || got != account {
		t.Errorf("ParseRegisteredAccount(a listed account) = %q, %t, %v; want it", got, claimed, err)
	}
	if _, claimed, err := cfg.ParseRegisteredAccount(setting, "r=system:serviceaccount:ns:sa", "system:serviceaccount:ns:sa"); claimed || err != nil {
		t.Errorf("ParseRegisteredAccount(a Kubernetes account) = claimed %t, %v; want it left to another provider", claimed, err)
	}
	for _, bad := range []string{"oidc:actors:team-b", "oidc:workers:team-a", "oidc:actors", "oidc::x"} {
		if _, claimed, err := cfg.ParseRegisteredAccount(setting, "r="+bad, bad); !claimed || err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("ParseRegisteredAccount(%q) = claimed %t, %v; want a refusal naming %s", bad, claimed, err, setting)
		}
	}
}

func TestExchangeListingsAreTheAccounts(t *testing.T) {
	cfg, err := oidcissuer.LoadConfig(env(map[string]string{
		oidcissuer.IssuersSetting: issuersValue(issuerURL), oidcissuer.AccountsSetting: account + "=" + project + "=" + person + " oidc:actors:fixed==" + person + "=fixed-session",
	}))
	if err != nil {
		t.Fatal(err)
	}
	listings, err := cfg.ExchangeListings()
	if err != nil || len(listings) != 2 {
		t.Fatalf("ExchangeListings = %+v, %v; want two", listings, err)
	}
	if listings[0].Principal != "account:"+account || listings[0].Person != person || listings[0].Project != project || listings[0].Session != "" {
		t.Errorf("listing 1 = %+v, want %s's", listings[0], account)
	}
	set, err := exchange.NewSet(listings)
	if err != nil || len(set.Reservations()) != 1 || set.Reservations()[0].Session != "fixed-session" {
		t.Errorf("exchange.NewSet(the listings) = %v; want the one fixed session reserved", err)
	}
}
