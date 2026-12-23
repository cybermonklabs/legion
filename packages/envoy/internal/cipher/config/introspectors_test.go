package config

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// The accounts introspectorsEnv lists: a pod's account BROKER_EXCHANGE_ACCOUNTS lists, a read
// entry's account BROKER_EXCHANGE_READ_ACCOUNTS lists, an account no exchange setting lists, and
// the callers BROKER_API_ACCOUNTS lists under each of the broker's three names. testDispatch is
// a second Dispatch listed as listener.
const (
	introspectedWorker = "system:serviceaccount:example-ns:example-worker"
	introspectedReader = "system:serviceaccount:example-ns:example-reader"
	unlistedWorker     = "system:serviceaccount:example-ns:example-unlisted"
	ownDispatch        = "system:serviceaccount:example-ns:example-dispatch"
	testDispatch       = "system:serviceaccount:test-ns:test-dispatch"
	accessReview       = "system:serviceaccount:example-ns:example-access-review"
	unlistedDispatch   = "system:serviceaccount:example-ns:example-unlisted-dispatch"
)

// introspectorsEnv is withExchange with one account entry, one read entry and the three callers,
// so a BROKER_EXCHANGE_INTROSPECTORS entry has rows to bind and accounts to bind them to.
func introspectorsEnv() map[string]string {
	e := withExchange()
	e["BROKER_EXCHANGE_ACCOUNTS"] = introspectedWorker + "=EXAMPLE=ada@example.com"
	e["BROKER_EXCHANGE_READ_ACCOUNTS"] = introspectedReader + "=example-reader=example-reader-session"
	e["BROKER_API_ACCOUNTS"] = "dispatch=" + ownDispatch + " listener=" + testDispatch + " access-review=" + accessReview
	return e
}

// TestBrokerExchangeIntrospectorsReadsEachBinding: each entry binds its account to the listed
// accounts it names, in the order it names them, an account entry's and a read entry's alike, and
// an unset or blank setting binds nothing.
// If this test fails because it is brittle, delete it.
func TestBrokerExchangeIntrospectorsReadsEachBinding(t *testing.T) {
	account := func(text string) identity.Account {
		t.Helper()
		parsed, err := ParseAccount("BROKER_EXCHANGE_INTROSPECTORS", text, text)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	e := introspectorsEnv()
	e["BROKER_EXCHANGE_INTROSPECTORS"] = " " + introspectedWorker + "=" + testDispatch + "," + ownDispatch + "\n\t" + introspectedReader + "=" + testDispatch + " "
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	want := map[identity.Account][]identity.Account{
		account(introspectedWorker): {account(testDispatch), account(ownDispatch)},
		account(introspectedReader): {account(testDispatch)},
	}
	if !reflect.DeepEqual(cfg.Introspectors, want) {
		t.Errorf("Introspectors = %v, want %v", cfg.Introspectors, want)
	}
	for _, unset := range []string{"", " \n "} {
		e := introspectorsEnv()
		e["BROKER_EXCHANGE_INTROSPECTORS"] = unset
		if cfg, err := Load(env(e)); err != nil || cfg.Introspectors != nil {
			t.Errorf("Load(BROKER_EXCHANGE_INTROSPECTORS=%q) = (%v, %v), want a broker that binds no token", unset, cfg.Introspectors, err)
		}
	}
}

// TestBrokerExchangeIntrospectorsNamesTheNATSAuthService: on a broker that runs the NATS auth
// service, the word nats among an entry's accounts binds the entry's tokens to that service,
// read as NATSAuthReader, beside the listed accounts the entry names, in the order given.
//
// Control: take the word out of the parser and Load refuses the entry, nats being no account a
// provider reads.
// If this test fails because it is brittle, delete it.
func TestBrokerExchangeIntrospectorsNamesTheNATSAuthService(t *testing.T) {
	user, issuer, curve, _ := natsSeeds(t)
	e := introspectorsEnv()
	e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
	e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
	e["BROKER_NATS_SEED_FILE"] = user
	e["BROKER_NATS_ISSUER_SEED_FILE"] = issuer
	e["BROKER_NATS_XKEY_SEED_FILE"] = curve
	e["BROKER_EXCHANGE_INTROSPECTORS"] = introspectedWorker + "=" + testDispatch + "," + NATSAuthReaderWord
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	dispatch, err := ParseAccount("BROKER_EXCHANGE_INTROSPECTORS", testDispatch, testDispatch)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := ParseAccount("BROKER_EXCHANGE_INTROSPECTORS", introspectedWorker, introspectedWorker)
	if err != nil {
		t.Fatal(err)
	}
	want := map[identity.Account][]identity.Account{worker: {dispatch, NATSAuthReader()}}
	if !reflect.DeepEqual(cfg.Introspectors, want) {
		t.Errorf("Introspectors = %v, want %v", cfg.Introspectors, want)
	}
}

// TestBrokerExchangeIntrospectorsRefusesWhatItCannotBind: each BROKER_EXCHANGE_INTROSPECTORS value
// below refuses the start, naming the setting and what is wrong, since a binding the broker cannot
// keep would leave a row's tokens readable by an account the operator meant to shut out, or by
// none. The first row is the one the binding is for: an account BROKER_API_ACCOUNTS does not list
// could never read a token back, so a binding naming one names a caller that does not exist.
//
// Control: take the check against BROKER_API_ACCOUNTS out of the parser and the first two rows
// fail, the unlisted account then refused as a caller that reads no token back, which does not say
// the list leaves it out.
// If this test fails because it is brittle, delete it.
func TestBrokerExchangeIntrospectorsRefusesWhatItCannotBind(t *testing.T) {
	for _, row := range []struct {
		name, value string
		says        []string
	}{
		{"an account BROKER_API_ACCOUNTS does not list",
			introspectedWorker + "=" + unlistedDispatch,
			[]string{unlistedDispatch, "BROKER_API_ACCOUNTS does not list"}},
		{"one listed account and one BROKER_API_ACCOUNTS does not list",
			introspectedWorker + "=" + testDispatch + "," + unlistedDispatch,
			[]string{unlistedDispatch, "BROKER_API_ACCOUNTS does not list"}},
		{"a caller that reads no token back",
			introspectedWorker + "=" + accessReview,
			[]string{accessReview, `"access-review"`}},
		{"an account no exchange entry lists",
			unlistedWorker + "=" + testDispatch,
			[]string{unlistedWorker, "no exchange entry"}},
		{"an API account as the account whose tokens are bound",
			testDispatch + "=" + ownDispatch,
			[]string{testDispatch, "no exchange entry"}},
		{"an entry with no =", introspectedWorker, []string{strconv.Quote(introspectedWorker)}},
		{"an entry naming no account to bind to", introspectedWorker + "=", []string{strconv.Quote(introspectedWorker + "=")}},
		{"an empty account among the accounts", introspectedWorker + "=" + testDispatch + ",", []string{strconv.Quote(introspectedWorker + "=" + testDispatch + ",")}},
		{"an account no provider reads", introspectedWorker + "=not-an-account", []string{strconv.Quote(introspectedWorker + "=not-an-account")}},
		{"one row bound twice",
			introspectedWorker + "=" + testDispatch + " " + introspectedWorker + "=" + ownDispatch,
			[]string{introspectedWorker, "twice"}},
		{"one account named twice for one row",
			introspectedWorker + "=" + testDispatch + "," + testDispatch,
			[]string{testDispatch, "twice"}},
		{"the NATS auth service on a broker that runs none",
			introspectedWorker + "=" + testDispatch + "," + NATSAuthReaderWord,
			[]string{introspectedWorker, NATSAuthReaderWord, "BROKER_NATS_URLS"}},
		{"the NATS auth service named twice for one row",
			introspectedWorker + "=" + NATSAuthReaderWord + "," + NATSAuthReaderWord,
			[]string{NATSAuthReaderWord, "twice"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := introspectorsEnv()
			e["BROKER_EXCHANGE_INTROSPECTORS"] = row.value
			_, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(BROKER_EXCHANGE_INTROSPECTORS=%q) started the broker, want a refusal", row.value)
			}
			for _, want := range append([]string{"BROKER_EXCHANGE_INTROSPECTORS"}, row.says...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(BROKER_EXCHANGE_INTROSPECTORS=%q) = %v, want a refusal naming %s", row.value, err, want)
				}
			}
		})
	}
}
