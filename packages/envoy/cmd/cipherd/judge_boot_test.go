// packages/envoy/cmd/cipherd/judge_boot_test.go
// The model judge as the real binary boots it: the broker runs none of the judge and links none of
// its code, so each of the judge's own settings refuses the start naming cipher-judge, the program
// that reads it now, and the broker's one judge line says whether the judge runs beside it, remote
// where BROKER_API_ACCOUNTS names the caller judge and off where it names none.
package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// judgeAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the caller judge here,
// cipher-judge's own; this repository is public, so it names no real cluster.
const judgeAccount = "system:serviceaccount:example-ns:example-judge"

// judgeOwnSettings are the model judge's own settings with a value each would take in
// cipher-judge's environment: its model's URL, id, protocol and audience, the account whose
// identity token it presents, and the local stack's switch that skips its checks. The broker
// refuses each.
var judgeOwnSettings = []struct{ name, value string }{
	{"BROKER_JUDGE_MODEL_URL", "https://model.example/v1"},
	{"BROKER_JUDGE_MODEL", "claude-opus-4-6"},
	{"BROKER_JUDGE_MODEL_PROTOCOL", "anthropic-messages"},
	{"BROKER_JUDGE_MODEL_AUDIENCE", "https://model.example"},
	{"BROKER_JUDGE_MODEL_ACCOUNT", "judge-model@example-project.iam.gserviceaccount.com"},
	{"BROKER_JUDGE_TEST_SKIP_CHECKS", "true"},
}

// isJudgeOwnSetting reports whether name is one of the judge's own settings by its form: a model
// setting (BROKER_JUDGE_MODEL and every name under it) or the skip-checks switch.
func isJudgeOwnSetting(name string) bool {
	return strings.HasPrefix(name, "BROKER_JUDGE_MODEL") || name == "BROKER_JUDGE_TEST_SKIP_CHECKS"
}

// TestTheBrokerRefusesAModelSetting drives the real binary with each of the judge's own settings
// on an otherwise whole start: each refuses the start, before the broker opens the database it is
// given, which nothing can reach, naming the setting and cipher-judge, where it belongs now. The
// guard: every setting config.Load reads whose name is a judge setting's form has a row here, and
// every row is a setting Load reads, so a model setting added to the broker later fails this test
// until it is refused too.
func TestTheBrokerRefusesAModelSetting(t *testing.T) {
	t.Parallel()
	start := []string{
		"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
		"BROKER_PUBLIC_URL=https://secrets.internal.example",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
	}
	env := map[string]string{}
	for _, entry := range append(productionEnv(t, start), start...) {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	read := map[string]bool{}
	if _, err := config.Load(func(name string) string { read[name] = true; return env[name] }); err != nil {
		t.Fatalf("config.Load of the start every row adds one setting to = %v; want it loaded, so it reads every setting", err)
	}
	rows := map[string]bool{}
	for _, row := range judgeOwnSettings {
		rows[row.name] = true
		if !read[row.name] {
			t.Errorf("config.Load reads no %s; take the row out", row.name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(read)) {
		if isJudgeOwnSetting(name) && !rows[name] {
			t.Errorf("config.Load reads %s, a judge setting with no row here: refuse it naming cipher-judge and add its row", name)
		}
	}

	binary := buildBroker(t)
	for _, row := range judgeOwnSettings {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := runRefusedBroker(t, binary, append(slices.Clone(start), row.name+"="+row.value)...)
			if !strings.Contains(out, row.name+" is removed") || !strings.Contains(out, "cipher-judge") {
				t.Fatalf("the broker refused, but its output does not name %s and cipher-judge:\n%s", row.name, out)
			}
		})
	}
}

// TestTheBinaryLogsWhichJudgeItBooted drives the real binary two ways round, off one build: with
// BROKER_API_ACCOUNTS naming the caller judge, and with no caller at all. Each boot says in one
// line whether the judge runs beside it. The one beside a judge holds requests for it, and its held
// answer, read as the caller judge, says test_store on the memory store, the development store
// beside which cipher-judge honours its skip-checks switch.
func TestTheBinaryLogsWhichJudgeItBooted(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)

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
