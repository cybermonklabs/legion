package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestABrokerThatDiesBeforeServingRecordsNoServingBeat(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := testwait.Context(t)
	db := connectToBroker(t, databaseURL)
	serving := func() string {
		t.Helper()
		var rows string
		if err := db.QueryRow(ctx, `select coalesce(string_agg(process || ' ' || last_serving_at::text || ' ' || not_serving_after::text, ', ' order by process), '')
			from broker_serving`).Scan(&rows); err != nil {
			t.Fatalf("read broker_serving: %v", err)
		}
		return rows
	}
	before := serving()
	holder, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the OAuth secret: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), testwait.CleanupShare())
		defer cancel()
		_ = holder.Rollback(cleanup)
	})
	if _, err := holder.Exec(ctx, `lock table oauth_provider_secret in access exclusive mode`); err != nil {
		t.Fatalf("lock oauth_provider_secret: %v", err)
	}

	broker := startBroker(t, brokerOptions{
		Binary: buildBrokerWithTestTimeUnit(t),
		Env: []string{
			"BROKER_DATABASE_URL=" + databaseURL,
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
			"BROKER_TEST_SECOND=50ms",
			"BROKER_SWEEP_SECONDS=1",
		},
	})
	if err := broker.AwaitExit(t); err == nil {
		t.Fatalf("the broker exited 0, want a fatal exit at its OAuth secret's read:\n%s", broker.Log())
	}
	if log := broker.Log(); !strings.Contains(log, "broker: fatal") || !strings.Contains(log, "store OAuth provider secret") {
		t.Fatalf("the broker exited, but not on its OAuth secret's read:\n%s", log)
	}
	if after := serving(); after != before {
		t.Fatalf("broker_serving after a broker that never served = %q, want it left at %q:\n%s", after, before, broker.Log())
	}
}

func TestAnUndiscoverableExchangeIssuerRefusesTheBootBeforeTheBind(t *testing.T) {
	t.Parallel()
	issuer := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(issuer.Close)
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{NoWaitForListening: true, Env: []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_EXCHANGE_GITHUB_ISSUER=" + issuer.URL,
		"BROKER_EXCHANGE_GITHUB_AUDIENCE=example-broker-exchange",
	}})
	if err := broker.AwaitExit(t); err == nil {
		t.Fatalf("the broker exited 0, want a fatal exit at its exchange issuer's discovery:\n%s", broker.Log())
	}
	log := broker.Log()
	if !strings.Contains(log, "broker: fatal") || !strings.Contains(log, "discovering issuer "+issuer.URL) {
		t.Fatalf("the broker exited, but not on its exchange issuer's discovery:\n%s", log)
	}
	if strings.Contains(log, "broker listening") {
		t.Fatalf("the broker bound its socket before reading its exchange issuer:\n%s", log)
	}
}
