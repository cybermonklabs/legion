package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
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

func TestOrdinaryGradeScopeAtBrokerStartup(t *testing.T) {
	t.Parallel()
	const (
		setting        = "BROKER_ORDINARY_GRADE_CONFIG_FILE"
		audience       = "example-broker-pod"
		service        = "example-grade-writer"
		loginAccount   = "system:serviceaccount:example:grade-launcher"
		writerAccount  = "system:serviceaccount:example:grade-writer"
		otherAccount   = "system:serviceaccount:example:other-writer"
		unknown        = "/v1/linux/ordinary/installs/unknown-admission/retire"
		invalid        = "/v1/linux/ordinary/installs/invalid.admission/retire"
		removed        = "/v1/linux/ordinary/installs/unknown-admission/observations/unknown-observation/activation"
		installRefusal = "install_unverified"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "signing-key")
	configPath := filepath.Join(t.TempDir(), "ordinary-grade.json")
	config := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": 123,
		"github_owner": "example",
		"github_app_secret": "ORDINARY_GRADE_APP",
		"protected_workflow": "example/grader/.github/workflows/grade.yml",
		"protected_workflow_ref": "refs/tags/reviewed",
		"publication_bucket": "example-ordinary-grade-copies",
		"shared_layout_repository": "example/shared-grades",
		"installers": [{"operator": "operator@example.com"}]
	}`, service, issuer.URL(), writerAccount)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	start := func(t *testing.T, ordinaryConfig string) podclient.Pods {
		t.Helper()
		broker := startBroker(t, brokerOptions{Env: append(signInOffEnv(),
			"BROKER_DATABASE_URL="+storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t),
			"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
			"BROKER_K8S_OIDC_AUDIENCE="+audience,
			"BROKER_SERVICE_LOGINS="+service+"="+loginAccount,
			"BROKER_SERVICES="+service+"="+writerAccount+" "+service+"="+otherAccount,
			setting+"="+ordinaryConfig,
		)})
		requireHealthy(t, broker.Addr)
		return testPods(t, "http://"+broker.Addr, podclient.IssuerTokens(t, issuer, key, audience))
	}
	check := func(t *testing.T, pods podclient.Pods, p podclient.Pod, path string, wantStatus int, wantCode string) {
		t.Helper()
		status, body := pods.Signed(p, http.MethodPost, path, nil)
		code, _ := brokerRefusal(body)
		if status != wantStatus || code != wantCode {
			t.Errorf("POST %s as %s = %d %s, want %d %s", path, p.RuntimeID, status, body, wantStatus, wantCode)
		}
	}

	t.Run("without ordinary grades", func(t *testing.T) {
		pods := start(t, "")
		writer := pods.Enroll(pods.LogIn(service, loginAccount), "writer-pod", writerAccount)
		check(t, pods, writer, unknown, http.StatusServiceUnavailable, installRefusal)
	})
	t.Run("with ordinary grades", func(t *testing.T) {
		pods := start(t, configPath)
		status, body := accountCall(t, pods.Base, http.MethodPost, unknown, nil, nil)
		if code, _ := brokerRefusal(body); status != http.StatusUnauthorized || code != "PROOF_INVALID" {
			t.Errorf("POST %s without proof = %d %s, want 401 PROOF_INVALID", unknown, status, body)
		}

		launcher := pods.LogIn(service, loginAccount)
		writer := pods.Enroll(launcher, "writer-pod", writerAccount)
		other := pods.Enroll(launcher, "other-pod", otherAccount)
		check(t, pods, other, invalid, http.StatusForbidden, installRefusal)
		check(t, pods, writer, invalid, http.StatusBadRequest, "invalid_install_request")
		check(t, pods, writer, unknown, http.StatusForbidden, installRefusal)
		// The activation route is removed: the router answers it as an unknown path.
		if status, body := pods.Signed(writer, http.MethodGet, removed, nil); status != http.StatusNotFound || string(body) != "404 page not found\n" {
			t.Errorf("GET %s = %d %q, want the router's 404", removed, status, body)
		}
	})
}
