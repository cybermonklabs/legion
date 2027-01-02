package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
)

func TestJudgeCheckTimersAdmitsOnlyTheDeclaredDevelopmentProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, cluster, store string
		allowed                   bool
		want                      string
		armed                     bool
	}{
		{name: "unset in pod with invalid store", cluster: "cluster.example", store: "invalid"},
		{name: "ordinary memory", raw: "none", store: "memory", want: "for tests alone"},
		{name: "tagged memory", raw: "none", store: "memory", allowed: true, armed: true},
		{name: "past instant", raw: "2020-01-01T00:00:00Z", store: "memory", allowed: true, armed: true},
		{name: "cluster", raw: "none", cluster: "cluster.example", store: "memory", allowed: true, want: "KUBERNETES_SERVICE_HOST"},
		{name: "cluster precedes malformed", raw: " ", cluster: "cluster.example", store: "invalid", allowed: true, want: "KUBERNETES_SERVICE_HOST"},
		{name: "actual default", raw: "none", allowed: true, want: "aws-secrets-manager"},
		{name: "aws", raw: "none", store: "aws-secrets-manager", allowed: true, want: "aws-secrets-manager"},
		{name: "gcp", raw: "none", store: "gcp-secret-manager", allowed: true, want: "gcp-secret-manager"},
		{name: "onepassword", raw: "none", store: "onepassword", allowed: true, want: "onepassword"},
		{name: "unknown", raw: "none", store: "invalid", allowed: true, want: "BROKER_SECRETS_STORE"},
		{name: "untrimmed", raw: "none", store: " ", allowed: true, want: "BROKER_SECRETS_STORE"},
		{name: "whitespace deadline", raw: " ", store: "invalid", allowed: true, want: "RFC 3339"},
		{name: "duration", raw: "12s", store: "memory", allowed: true, want: "RFC 3339"},
		{name: "zero instant", raw: "0001-01-01T00:00:00Z", store: "memory", allowed: true, want: "RFC 3339"},
	} {
		t.Run(row.name, func(t *testing.T) {
			timers, err := judgeCheckTimers(func(name string) string {
				switch name {
				case "BROKER_TEST_GIVE_UP":
					return row.raw
				case "KUBERNETES_SERVICE_HOST":
					return row.cluster
				case "BROKER_SECRETS_STORE":
					if row.raw == "" {
						t.Fatal("unset give-up read its store declaration")
					}
					return row.store
				default:
					t.Fatalf("standalone admission read full configuration %s", name)
					return ""
				}
			}, row.allowed)
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) || timers != nil {
					t.Fatalf("clock=%v error=%v; want refusal containing %q", timers, err, row.want)
				}
				return
			}
			if err != nil || (timers != nil) != row.armed {
				t.Fatalf("clock=%v error=%v; armed wanted=%t", timers, err, row.armed)
			}
			if row.armed {
				ctx, cancel := timers.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if row.raw == "none" {
					if _, bounded := ctx.Deadline(); bounded {
						t.Fatal("none added a deadline")
					}
				} else if ctx.Err() == nil {
					t.Fatal("a past give-up did not end the operation")
				}
			}
		})
	}
}

func TestServingRefusalsKeepTheirOriginalFirstSetting(t *testing.T) {
	t.Parallel()
	cfg := config.Config{}
	for _, setting := range airlockTestSettings() {
		setting.cfg(&cfg)
	}
	for _, backend := range backends.All() {
		err := refuseAirlockTestSettingsInProduction(cfg, backend)
		if backend.Development() {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.HasPrefix(err.Error(), "BROKER_AIRLOCK_TEST_GITHUB_API_BASE ") {
			t.Fatalf("%s: %v; want original first refusal", backend.Name(), err)
		}
	}
	if err := refuseTestTimeUnitInOrdinaryBuild(cfg, false); err == nil || !strings.HasPrefix(err.Error(), "BROKER_TEST_SECOND ") {
		t.Fatalf("ordinary build changed refusal order: %v", err)
	}
	if err := refuseTestTimeUnitInOrdinaryBuild(cfg, true); err != nil {
		t.Fatal(err)
	}
}

func TestTheDiagnosticRefusesTestSettingsBeforeAnyExchangeOrDispatchRead(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	projection := filepath.Join(t.TempDir(), "projection")
	const credential = "projected-token-not-for-output"
	if err := os.WriteFile(projection, []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}
	ordinary := buildBroker(t)
	tagged := buildBrokerWithTestTimeUnit(t)
	cluster, _ := brokerGivingUpInCluster(t)
	for _, row := range []struct {
		name, binary, raw, store, cluster, want string
	}{
		{"ordinary", ordinary, "none", "memory", "", "for tests alone"},
		{"cluster", tagged, "none", "memory", "cluster.example", "KUBERNETES_SERVICE_HOST"},
		{"default", tagged, "none", "", "", "BROKER_SECRETS_STORE=aws-secrets-manager is no development store"},
		{"aws", tagged, "none", "aws-secrets-manager", "", "BROKER_SECRETS_STORE=aws-secrets-manager is no development store"},
		{"gcp", tagged, "none", "gcp-secret-manager", "", "BROKER_SECRETS_STORE=gcp-secret-manager is no development store"},
		{"onepassword", tagged, "none", "onepassword", "", "BROKER_SECRETS_STORE=onepassword is no development store"},
		{"cluster exception keeps store guard", cluster, "none", "onepassword", "cluster.example", "BROKER_SECRETS_STORE=onepassword is no development store"},
		{"unknown", tagged, "none", "not-registered", "", "BROKER_SECRETS_STORE"},
		{"malformed", tagged, " ", "memory", "", "RFC 3339"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ran := runAtStart(t, "judge diagnostic admission", row.binary, []string{
				"BROKER_JUDGE_DISPATCH_URL=" + server.URL,
				"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + projection,
				"BROKER_PUBLIC_URL=" + server.URL,
				"BROKER_LISTEN_ADDR=" + server.Listener.Addr().String(),
				"BROKER_TEST_GIVE_UP=" + row.raw,
				"BROKER_SECRETS_STORE=" + row.store,
				"KUBERNETES_SERVICE_HOST=" + row.cluster,
			}, judgeDispatchCheckCommand, "--issue", "EX-42", "--ask", "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a")
			if ran.exit != 2 || !strings.Contains(ran.stderr, row.want) || strings.Contains(ran.output(), credential) || strings.Contains(ran.stdout, "status=") {
				t.Fatalf("exit=%d stdout=%q stderr=%q; want configuration refusal %q without reads or credential", ran.exit, ran.stdout, ran.stderr, row.want)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("refused commands sent %d requests", requests.Load())
	}
}
