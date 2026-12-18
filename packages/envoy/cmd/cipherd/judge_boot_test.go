// packages/envoy/cmd/cipherd/judge_boot_test.go
// The model judge as the real binary boots it: the broker's one judge line says which owner decides
// the requests it holds, on for its own in-process judge (the legacy settings), remote where
// BROKER_API_ACCOUNTS names the caller judge, cipher-judge, and off for neither; neither the model
// nor Dispatch is called before a request is ever judged; and a start that names both owners is
// refused.
package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/redact"
)

// testJudgeModel is the model id every broker here is told the judge asks, as the endpoint at
// its model URL names it, testJudgeAudience the audience of the Google identity token the
// judge would present to that endpoint, and testJudgeAccount the service account a judge with
// BROKER_JUDGE_MODEL_ACCOUNT would mint that token as. Nothing mints one here: a boot asks the
// model nothing.
const (
	testJudgeModel    = "claude-opus-4-6"
	testJudgeAudience = "https://model.example"
	testJudgeAccount  = "judge-model@example-project.iam.gserviceaccount.com"
)

// judgeAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the caller judge here,
// cipher-judge's own; this repository is public, so it names no real cluster.
const judgeAccount = "system:serviceaccount:example-ns:example-judge"

// countingServer is an httptest server that records how many requests reached it, so a test can
// say "and nothing called this" about a boot rather than only about a log line.
type countingServer struct {
	*httptest.Server
	calls atomic.Int64
}

func newCountingServer(t *testing.T, body string) *countingServer {
	t.Helper()
	s := &countingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s
}

// judgeTokenFile writes the projected ServiceAccount token the judge would present to Dispatch,
// the file BROKER_JUDGE_DISPATCH_TOKEN_FILE names. It is read when the judge calls Dispatch and
// never at boot, so what is in it does not matter here; that it exists is what a deployment has
// to get right.
func judgeTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(path, []byte("dispatch-service-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// judgeBootEnv is what a broker with the in-process judge is started with here: a database and an
// address of its own, no secrets, and the five legacy judge settings, its model endpoint and its
// Dispatch pointed at model and dispatch.
func judgeBootEnv(t *testing.T, model, dispatch *countingServer) []string {
	t.Helper()
	return []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_JUDGE_MODEL_URL=" + model.URL,
		"BROKER_JUDGE_MODEL=" + testJudgeModel,
		"BROKER_JUDGE_MODEL_AUDIENCE=" + testJudgeAudience,
		"BROKER_JUDGE_DISPATCH_URL=" + dispatch.URL,
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE=" + judgeTokenFile(t),
	}
}

// TestTheBinaryLogsWhichJudgeItBooted drives the real binary five ways round, off one build: with
// the five legacy judge settings pointed at two stand-in servers, with those five and userinfo in
// the Dispatch URL, with those five and an account whose identity token the judge mints, with
// BROKER_API_ACCOUNTS naming the caller judge, and with neither. Each boot says in one line which
// judge it runs. An in-process one says which identity its judge presents and asks no stand-in
// anything while booting: the model endpoint is reached on a judged request and nowhere else. The
// one beside cipher-judge holds requests for it, and its held answer, read as the caller judge,
// says test_store on the memory store, the development store beside which cipher-judge honours its
// skip-checks switch.
func TestTheBinaryLogsWhichJudgeItBooted(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)

	t.Run("configured", func(t *testing.T) {
		model := newCountingServer(t, `{}`)
		dispatch := newCountingServer(t, `{"key":"INFRA-1353","title":"","status":"doing"}`)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: judgeBootEnv(t, model, dispatch)})
		record := broker.AwaitRecord(t, "model judge", nil)
		if want := (map[string]any{"state": "on", "model": testJudgeModel, "protocol": "anthropic-messages", "dispatch": dispatch.URL, "identity": "metadata"}); !carries(record, want) {
			t.Fatalf("the boot line %v does not carry %v", record, want)
		}
		if calls := model.calls.Load() + dispatch.calls.Load(); calls != 0 {
			t.Fatalf("booting the judge made %d calls to the model and Dispatch; want none until a request is judged", calls)
		}
	})

	// A Dispatch URL with a made-up user name and password, which the loader takes (an http(s)
	// URL with a host): the line names it as redact.NotPrinted, and no line of the boot holds
	// either part of the credential.
	t.Run("configured with userinfo in the Dispatch URL", func(t *testing.T) {
		const credential = "madeUpJudgeUser0123:madeUpJudgePassword0123"
		model := newCountingServer(t, `{}`)
		dispatch := newCountingServer(t, `{"key":"INFRA-1353","title":"","status":"doing"}`)
		env := judgeBootEnv(t, model, dispatch)
		for i, entry := range env {
			if strings.HasPrefix(entry, "BROKER_JUDGE_DISPATCH_URL=") {
				env[i] = "BROKER_JUDGE_DISPATCH_URL=" + strings.Replace(dispatch.URL, "http://", "http://"+credential+"@", 1)
			}
		}
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		record := broker.AwaitRecord(t, "model judge", nil)
		if want := (map[string]any{"state": "on", "dispatch": redact.NotPrinted}); !carries(record, want) {
			t.Fatalf("the boot line %v does not carry %v", record, want)
		}
		for i := 0; i+10 <= len(credential); i++ {
			if strings.Contains(broker.Boot, credential[i:i+10]) {
				t.Fatalf("the boot log holds %q of the Dispatch URL's userinfo:\n%s", credential[i:i+10], broker.Boot)
			}
		}
	})

	// The judge of a pod with no identity token of its own, which mints its account's at
	// generateIdToken. Its line names that account, and its boot reads no access token from
	// the metadata server: a mint, and the read that comes before it, wait for a judged
	// request, so a metadata server that saw nothing proves IAM saw nothing either.
	t.Run("configured with an account", func(t *testing.T) {
		model := newCountingServer(t, `{}`)
		dispatch := newCountingServer(t, `{"key":"INFRA-1353","title":"","status":"doing"}`)
		metadata := newCountingServer(t, `{}`)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: append(judgeBootEnv(t, model, dispatch),
			"BROKER_JUDGE_MODEL_ACCOUNT="+testJudgeAccount,
			"GCE_METADATA_HOST="+strings.TrimPrefix(metadata.URL, "http://"),
		)})
		record := broker.AwaitRecord(t, "model judge", nil)
		if want := (map[string]any{"state": "on", "model": testJudgeModel, "dispatch": dispatch.URL, "identity": testJudgeAccount}); !carries(record, want) {
			t.Fatalf("the boot line %v does not carry %v", record, want)
		}
		if calls := model.calls.Load() + dispatch.calls.Load() + metadata.calls.Load(); calls != 0 {
			t.Fatalf("booting the judge made %d calls to the model, Dispatch and the metadata server; want none until a request is judged", calls)
		}
	})

	t.Run("remote", func(t *testing.T) {
		cluster := oidctest.New(t)
		clusterKey := cluster.PublishKey(t, "signing-key")
		broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
			"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
			"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
			"BROKER_API_ACCOUNTS=judge=" + judgeAccount,
		}})
		record := broker.AwaitRecord(t, "model judge", nil)
		if record["state"] != "remote" {
			t.Fatalf("the boot line %v does not report the judge remote", record)
		}
		status, held := newPlainBroker(broker.Addr).callAs(t, http.MethodGet, "/v1/judge/held", accountToken(t, cluster, clusterKey, judgeAccount), "", "")
		if records, _ := held["records"].([]any); status != http.StatusOK || held["test_store"] != true || records == nil || len(records) != 0 {
			t.Fatalf("GET /v1/judge/held as the judge = %d %v; want 200, no record and test_store true on the memory store", status, held)
		}
	})

	// The broker every deployment runs until a judge is configured. It names the model settings
	// that would turn the in-process judge on and the setting that would list cipher-judge, so an
	// operator reads which of the brokers this process is off the boot rather than out of a
	// request that waited for a person.
	t.Run("not configured", func(t *testing.T) {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		}})
		record := broker.AwaitRecord(t, "model judge", nil)
		if record["state"] != "off" {
			t.Fatalf("the boot line %v does not report the judge off", record)
		}
		detail, _ := record["detail"].(string)
		for _, setting := range append(config.JudgeSettings[:3:3], "BROKER_API_ACCOUNTS") {
			if !strings.Contains(detail, setting) {
				t.Fatalf("the off line's detail does not name %s, one of the settings that turn a judge on: %v", setting, record)
			}
		}
	})
}

// TestTheBinaryRefusesAJudgeAccountWithNoJudge drives the real binary with
// BROKER_JUDGE_MODEL_ACCOUNT and none of the model settings: an account whose identity token no
// configured judge would present names a judge that was never configured, so the broker refuses
// to start naming the setting, as config.Load refuses it, before it opens the database it is
// given, which nothing can reach.
func TestTheBinaryRefusesAJudgeAccountWithNoJudge(t *testing.T) {
	t.Parallel()
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_JUDGE_MODEL_ACCOUNT="+testJudgeAccount,
	)
	if !strings.Contains(out, "BROKER_JUDGE_MODEL_ACCOUNT") || !strings.Contains(out, testJudgeAccount) {
		t.Fatalf("the broker refused, but its output does not name BROKER_JUDGE_MODEL_ACCOUNT and its value:\n%s", out)
	}
}

// TestTheBrokerRefusesTwoJudgeOwners drives the real binary with the five legacy judge settings
// beside BROKER_API_ACCOUNTS naming the caller judge: the start is refused before the broker opens
// the database it is given, which nothing can reach, naming both owners, rather than running one of
// them silently (R14's owner-conflict row).
func TestTheBrokerRefusesTwoJudgeOwners(t *testing.T) {
	t.Parallel()
	cluster := oidctest.New(t)
	out := runRefusedBroker(t, buildBroker(t),
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER="+cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+enrolmentAudience,
		"BROKER_API_ACCOUNTS=judge="+judgeAccount,
		"BROKER_JUDGE_MODEL_URL=https://model.example/v1",
		"BROKER_JUDGE_MODEL="+testJudgeModel,
		"BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience,
		"BROKER_JUDGE_DISPATCH_URL=https://dispatch.example",
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE="+judgeTokenFile(t),
	)
	if !strings.Contains(out, "BROKER_JUDGE_MODEL_URL") || !strings.Contains(out, "caller judge") {
		t.Fatalf("the broker refused, but its output does not name the legacy settings and the caller judge:\n%s", out)
	}
}
