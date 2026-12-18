// packages/envoy/cmd/cipherd/judge_boot_test.go
// The model judge as the real binary boots it: the broker's one judge line says which owner decides
// the requests it holds, on for its own in-process judge (the legacy settings), remote where
// BROKER_API_ACCOUNTS names the caller judge, cipher-judge, and off for neither; and a start that
// names both owners is refused.
package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// judgeAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the caller judge here,
// cipher-judge's own; this repository is public, so it names no real cluster.
const judgeAccount = "system:serviceaccount:example-ns:example-judge"

// legacyJudgeSettings are the in-process judge's legacy settings, complete (config.JudgeSettings
// and the protocol), with values a boot reads without calling them: the model is called, and the
// Dispatch token file read, only for a held request.
func legacyJudgeSettings(t *testing.T) []string {
	return []string{
		"BROKER_JUDGE_MODEL_URL=https://model.example/v1",
		"BROKER_JUDGE_MODEL=stand-in-model",
		"BROKER_JUDGE_MODEL_PROTOCOL=anthropic-messages",
		"BROKER_JUDGE_MODEL_AUDIENCE=https://model.example",
		"BROKER_JUDGE_DISPATCH_URL=https://dispatch.example",
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE=" + filepath.Join(t.TempDir(), "dispatch-token"),
	}
}

// TestTheBrokerRefusesTwoJudgeOwners drives the real binary with the complete legacy settings
// beside BROKER_API_ACCOUNTS naming the caller judge: the start is refused before the broker opens
// the database it is given, which nothing can reach, naming both owners, rather than running one of
// them silently (R14's owner-conflict row).
func TestTheBrokerRefusesTwoJudgeOwners(t *testing.T) {
	t.Parallel()
	cluster := oidctest.New(t)
	start := append([]string{
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=judge=" + judgeAccount,
	}, legacyJudgeSettings(t)...)
	out := runRefusedBroker(t, buildBroker(t), start...)
	if !strings.Contains(out, "BROKER_JUDGE_MODEL_URL") || !strings.Contains(out, "caller judge") {
		t.Fatalf("the broker refused, but its output does not name the legacy settings and the caller judge:\n%s", out)
	}
}

// TestTheBinaryLogsWhichJudgeItBooted drives the real binary three ways round, off one build: with
// the legacy settings, with BROKER_API_ACCOUNTS naming the caller judge, and with neither. Each
// boot says in one line which judge it runs. The one beside a judge holds requests for it, and its held
// answer, read as the caller judge, says test_store on the memory store, the development store
// beside which cipher-judge honours its skip-checks switch.
func TestTheBinaryLogsWhichJudgeItBooted(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)

	t.Run("on", func(t *testing.T) {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		}, legacyJudgeSettings(t)...)})
		record := broker.AwaitRecord(t, "model judge", nil)
		if record["state"] != "on" || record["model"] != "stand-in-model" || record["identity"] != "metadata" {
			t.Fatalf("the boot line %v does not report the in-process judge on, with its model and the metadata identity", record)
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

	// The broker every deployment runs until cipher-judge is listed. It names the setting that
	// would list the judge, so an operator reads which of the two this process is off the boot
	// rather than out of a request that waited for a person.
	t.Run("off", func(t *testing.T) {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		}})
		record := broker.AwaitRecord(t, "model judge", nil)
		if detail, _ := record["detail"].(string); record["state"] != "off" || !strings.Contains(detail, "BROKER_API_ACCOUNTS") || !strings.Contains(detail, "caller judge") {
			t.Fatalf("the boot line %v does not report the judge off, naming BROKER_API_ACCOUNTS and the caller judge", record)
		}
	})
}
