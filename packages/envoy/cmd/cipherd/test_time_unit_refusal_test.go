package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewTestSecondVar is the test-only time unit of agent-secrets renew (cmd/cipher's
// renewTestSecondVar), which every ordinary build of agent-secrets refuses, from the environment
// and from the settings file alike.
const renewTestSecondVar = "AGENT_SECRETS_RENEW_TEST_SECOND"

// agentSecretsUsageExit is cmd/cipher's exitUsageError, the exit of a setting agent-secrets
// refuses before it sends anything.
const agentSecretsUsageExit = 2

// TestProductionBinariesRefuseTheTestTimeUnit: the ordinary builds every deployment runs, the
// broker of buildBroker and the agent-secrets of buildAgentSecrets, refuse each test-only time
// setting at start, naming it. The broker refuses BROKER_TEST_SECOND,
// BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL and BROKER_TEST_GIVE_UP on every store the registry holds
// before it opens its database: on a production store as a local stack's setting, on the
// development store as one no ordinary build takes, in a cluster as a setting
// KUBERNETES_SERVICE_HOST refuses, and blank or without BROKER_PROJECT_ACCESS_URL as a value it
// cannot read. agent-secrets renew refuses AGENT_SECRETS_RENEW_TEST_SECOND, in the environment of
// a pod's renewal and of a sign-in's, and in the settings file, with a usage error and before it
// sends the broker anything, never printing the value; an unknown key of the settings file stays
// unnamed, as before.
//
// The named reverts: take refuseTestTimeUnitInOrdinaryBuild out of main, and the development
// store's rows outside a cluster reach for the database instead of naming the setting; take
// renewModel out of cmdRenew, and a pod's renewal sends its renewal to the stand-in and exits 76
// on its refusal.
func TestProductionBinariesRefuseTheTestTimeUnit(t *testing.T) {
	t.Parallel()
	t.Run("broker", func(t *testing.T) {
		t.Parallel()
		brokerRefusesTheTestTimeUnit(t, buildBroker(t))
	})
	t.Run("agent-secrets", func(t *testing.T) {
		t.Parallel()
		agentSecretsRefusesTheTestTimeUnit(t, buildAgentSecrets(t))
	})
}

// TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction is the positive and
// production-refusal control for the cipher_test_time_unit build (buildBrokerWithTestTimeUnit):
// on the development store outside a cluster with a real test database, it starts on
// BROKER_TEST_SECOND=50ms with BROKER_LEASE_SECONDS=30 and BROKER_SWEEP_SECONDS=1 and answers 200
// on /healthz; on every non-development store in backends.All() outside a cluster, and on the
// development store inside a cluster (KUBERNETES_SERVICE_HOST set), it still refuses
// BROKER_TEST_SECOND=50ms, BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms and BROKER_TEST_GIVE_UP=none
// before opening its database, naming each setting.
func TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction(t *testing.T) {
	t.Parallel()
	binary := buildBrokerWithTestTimeUnit(t)
	t.Run("starts locally on the development store", func(t *testing.T) {
		t.Parallel()
		databaseURL := storetest.URL(t)
		memorySecretsFile := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": []}`))
		broker := startBroker(t, brokerOptions{
			Binary: binary,
			Env: []string{
				"BROKER_DATABASE_URL=" + databaseURL,
				"BROKER_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_PUBLIC_URL=http://127.0.0.1:0",
				"BROKER_SECRETS_STORE=memory",
				"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
				"KUBERNETES_SERVICE_HOST=",
				"BROKER_TEST_SECOND=50ms",
				"BROKER_LEASE_SECONDS=30",
				"BROKER_SWEEP_SECONDS=1",
			},
		})
		requireHealthy(t, broker.Addr)
	})
	brokerRefusesOnEveryStore(t, binary, "refuses ", func(b secretstore.Backend) []brokerRefusalRow {
		rows := []brokerRefusalRow{
			{"test second 50ms", []string{"BROKER_TEST_SECOND=50ms"}, []string{"BROKER_TEST_SECOND", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"project access failure TTL 50ms", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"test give-up none", []string{"BROKER_TEST_GIVE_UP=none"}, []string{"BROKER_TEST_GIVE_UP", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
		}
		if b.Development() {
			rows = []brokerRefusalRow{
				{"test second in a cluster", []string{"BROKER_TEST_SECOND=50ms", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, []string{"BROKER_TEST_SECOND", "KUBERNETES_SERVICE_HOST"}},
				{"project access failure TTL in a cluster", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "KUBERNETES_SERVICE_HOST"}},
				{"test give-up in a cluster", []string{"BROKER_TEST_GIVE_UP=none", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, []string{"BROKER_TEST_GIVE_UP", "KUBERNETES_SERVICE_HOST"}},
			}
		}
		return rows
	})
}

// refusalStoreEnv is each registered store's own settings, by its registry ID, as config.Load and
// that store's ParseConfig take them, so that no refusal of the store's configuration can stand in
// for the refusal a row wants. A store backends.All() holds and this map does not fails the test.
var refusalStoreEnv = map[string]func(t *testing.T) []string{
	"aws": func(*testing.T) []string {
		return []string{"BROKER_SECRETS_KMS_KEY_ARN=" + testSecretsKMSKeyARN}
	},
	"gcp": func(*testing.T) []string {
		return []string{
			"BROKER_SECRETS_PREFIX=projects/000000000000/secrets/agent-secrets-",
			"BROKER_SECRETS_KMS_KEY_NAME=projects/example-project/locations/global/keyRings/broker/cryptoKeys/secrets",
			"BROKER_SECRETS_KMS_KEY_ARN=",
		}
	},
	"memory": func(t *testing.T) []string {
		return []string{
			"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": []}`)),
			"BROKER_SECRETS_KMS_KEY_ARN=",
		}
	},
	"onepassword": func(*testing.T) []string {
		return []string{
			"BROKER_SECRETS_PREFIX=cipher-",
			"BROKER_ONEPASSWORD_VAULT=abcdefghijklmnopqrstuvwxyz",
			"BROKER_ONEPASSWORD_TOKEN_FILE=/run/refusal-test/token",
			"BROKER_ONEPASSWORD_DAILY_REQUESTS=900",
			"BROKER_SECRETS_KMS_KEY_ARN=",
		}
	},
}

// stackProjectAccessEnv is the Dispatch BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL depends on, as a
// local stack sets it. Nothing dials it, and the broker reads the token file when it asks, never
// at boot.
var stackProjectAccessEnv = []string{"BROKER_PROJECT_ACCESS_URL=http://127.0.0.1:18084", "BROKER_PROJECT_ACCESS_TOKEN_FILE=/run/stack/token"}

// brokerRefusalRow is one start of the broker that must be refused: the settings it adds to the
// store's, and what its refusal must name.
type brokerRefusalRow struct {
	name string
	env  []string
	want []string
}

// brokerRefusesTheTestTimeUnit starts binary, the ordinary broker, once for each row on each store
// the registry holds, and holds each start to its refusal.
func brokerRefusesTheTestTimeUnit(t *testing.T, binary string) {
	brokerRefusesOnEveryStore(t, binary, "", func(b secretstore.Backend) []brokerRefusalRow {
		rows := []brokerRefusalRow{
			{"test second 50ms", []string{"BROKER_TEST_SECOND=50ms"}, []string{"BROKER_TEST_SECOND", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"test second 1s", []string{"BROKER_TEST_SECOND=1s"}, []string{"BROKER_TEST_SECOND", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"project access failure TTL 50ms", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"project access failure TTL 2s", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=2s"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"test give-up none", []string{"BROKER_TEST_GIVE_UP=none"}, []string{"BROKER_TEST_GIVE_UP", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"test give-up at a moment", []string{"BROKER_TEST_GIVE_UP=2026-12-23T12:00:00Z"}, []string{"BROKER_TEST_GIVE_UP", "BROKER_SECRETS_STORE=" + b.Name() + " is no development store"}},
			{"test second blank", []string{"BROKER_TEST_SECOND= "}, []string{"BROKER_TEST_SECOND", "1ms", "1s"}},
			{"project access failure TTL blank", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL= "}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "1ms", "2s"}},
			{"test give-up blank", []string{"BROKER_TEST_GIVE_UP= "}, []string{"BROKER_TEST_GIVE_UP", "RFC 3339"}},
		}
		if b.Development() {
			rows = []brokerRefusalRow{
				{"test second outside a cluster", []string{"BROKER_TEST_SECOND=50ms"}, []string{"BROKER_TEST_SECOND", "for tests alone"}},
				{"project access failure TTL outside a cluster", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "for tests alone"}},
				{"test give-up outside a cluster", []string{"BROKER_TEST_GIVE_UP=none"}, []string{"BROKER_TEST_GIVE_UP", "for tests alone"}},
				{"test second in a cluster", []string{"BROKER_TEST_SECOND=50ms", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, []string{"BROKER_TEST_SECOND", "KUBERNETES_SERVICE_HOST"}},
				{"project access failure TTL in a cluster", append([]string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, stackProjectAccessEnv...), []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "KUBERNETES_SERVICE_HOST"}},
				{"test give-up in a cluster", []string{"BROKER_TEST_GIVE_UP=none", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, []string{"BROKER_TEST_GIVE_UP", "KUBERNETES_SERVICE_HOST"}},
				{"project access failure TTL with no project access URL", []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms", "BROKER_PROJECT_ACCESS_URL="}, []string{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", "BROKER_PROJECT_ACCESS_URL"}},
			}
		}
		return rows
	})
}

// brokerRefusesOnEveryStore runs, for each store the registry holds, a parallel subtest named
// subtestPrefix and the store's ID that starts binary once for each of rowsFor's rows on that
// store over the store's own settings (refusalStoreEnv), and holds each start to its refusal
// (assertBrokerRefusesRows). A registry that holds no store, or a store refusalStoreEnv gives no
// settings, fails t.
func brokerRefusesOnEveryStore(t *testing.T, binary, subtestPrefix string, rowsFor func(secretstore.Backend) []brokerRefusalRow) {
	t.Helper()
	stores := backends.All()
	if len(stores) == 0 {
		t.Fatal("UNKNOWN: the registry holds no store, so no broker row ran")
	}
	for _, b := range stores {
		storeEnv, ok := refusalStoreEnv[b.ID()]
		if !ok {
			t.Fatalf("the registry holds the store %s (ID %s) and refusalStoreEnv gives it no settings: add them, so that its broker is held to these refusals too", b.Name(), b.ID())
		}
		rows := rowsFor(b)
		t.Run(subtestPrefix+b.ID(), func(t *testing.T) {
			t.Parallel()
			assertBrokerRefusesRows(t, binary, b.Name(), storeEnv, rows)
		})
	}
}

// assertBrokerRefusesRows runs each row of rows against binary on storeName, failing t unless the
// broker exits non-zero before reaching for its database or logging "broker listening", with output
// naming every string in row.want.
func assertBrokerRefusesRows(t *testing.T, binary, storeName string, storeEnv func(*testing.T) []string, rows []brokerRefusalRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := append([]string{
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				"BROKER_SECRETS_STORE=" + storeName,
				"BROKER_TEST_SECOND=",
				"BROKER_TEST_GIVE_UP=",
				"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=",
				"BROKER_PROJECT_ACCESS_URL=",
				"BROKER_PROJECT_ACCESS_TOKEN_FILE=",
				"KUBERNETES_SERVICE_HOST=",
			}, storeEnv(t)...)
			env = append(env, row.env...)
			exit, out := startRefusedBroker(t, binary, env)
			var wrong []string
			if exit == 0 {
				wrong = append(wrong, "it exited 0")
			}
			for _, want := range row.want {
				if !strings.Contains(out, want) {
					wrong = append(wrong, fmt.Sprintf("its output does not name %q", want))
				}
			}
			if len(recordsWith(out, "database sign-in", nil)) != 0 || strings.Contains(out, "open the database") {
				wrong = append(wrong, "it reached for its database, which the refusal must come before")
			}
			if strings.Contains(out, "broker listening") {
				wrong = append(wrong, `it logged "broker listening"`)
			}
			if len(wrong) > 0 {
				t.Errorf("the broker on %s with %q exited %d, and %s; want a non-zero exit before it reaches for its database, its output naming each of %q. Its output:\n%s",
					storeName, row.env, exit, strings.Join(wrong, ", "), row.want, out)
			}
		})
	}
}

// startRefusedBroker starts binary in refusedBrokerEnv(t, env), as runRefusedBroker does, and
// answers its exit code and its combined output.
func startRefusedBroker(t *testing.T, binary string, env []string) (exit int, output string) {
	t.Helper()
	ran := runAtStart(t, "the broker", binary, refusedBrokerEnv(t, env))
	return ran.exit, ran.output()
}

// agentSecretsRefusesTheTestTimeUnit runs cli, the ordinary agent-secrets, as each row's renewer,
// each against a broker stand-in of its own that counts every request it gets, and holds each run
// to its refusal.
func agentSecretsRefusesTheTestTimeUnit(t *testing.T, cli string) {
	const marker = "secret-marker-not-printed"
	for _, row := range []struct {
		name string
		// signIn runs renew --sign-in, a sign-in's renewer, in place of a pod's.
		signIn bool
		// env is the row's own environment, over the pod's.
		env []string
		// settings is the one line of the row's settings file, and "" for no file.
		settings string
		// names is what stderr must name, and never what it must never print.
		names, never []string
	}{
		{name: "a pod's renewal in a cluster at a short unit", env: []string{renewTestSecondVar + "=50ms", "KUBERNETES_SERVICE_HOST=34.118.224.1"},
			names: []string{renewTestSecondVar}, never: []string{"50ms"}},
		{name: "a pod's renewal in a cluster at a unit of a second", env: []string{renewTestSecondVar + "=1s", "KUBERNETES_SERVICE_HOST=34.118.224.1"},
			names: []string{renewTestSecondVar}, never: []string{"1s"}},
		{name: "a pod's renewal outside a cluster at a short unit", env: []string{renewTestSecondVar + "=50ms", "KUBERNETES_SERVICE_HOST="},
			names: []string{renewTestSecondVar}, never: []string{"50ms"}},
		{name: "a sign-in's renewal at a short unit", signIn: true, env: []string{renewTestSecondVar + "=50ms"},
			names: []string{renewTestSecondVar}, never: []string{"50ms"}},
		{name: "the settings file sets the unit", settings: renewTestSecondVar + "=50ms",
			names: []string{renewTestSecondVar}, never: []string{"50ms"}},
		{name: "the settings file sets the unit to a marker", settings: renewTestSecondVar + "=" + marker,
			names: []string{renewTestSecondVar}, never: []string{marker}},
		{name: "the settings file sets an unknown key", settings: "ARBITRARY_UNKNOWN_SETTING=marker-of-the-value",
			names: []string{"(not printed)"}, never: []string{"ARBITRARY_UNKNOWN_SETTING", "marker-of-the-value"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			keyDir, args := "", []string{"renew", "--sign-in"}
			if !row.signIn {
				keyDir = filepath.Join(t.TempDir(), "pod")
				keygen := runAtStart(t, "agent-secrets keygen", cli,
					append(agentSecretsEnv("", keyDir), "HOME="+home, "XDG_STATE_HOME="), "keygen", "--out", keyDir)
				if keygen.exit != 0 {
					t.Fatalf("agent-secrets keygen --out %s exited %d: %s", keyDir, keygen.exit, keygen.stderr)
				}
				writeWhole(t, filepath.Join(keyDir, "enrollment"), "enrollment-of-the-pod\n")
				args = []string{"renew", "--pod-token-file", writeTempFile(t, "token", []byte("token-of-the-pod\n"))}
			}
			if row.settings != "" {
				dir := filepath.Join(home, ".config", "agent-secrets")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config"), []byte(row.settings+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stand := startNotLiveBroker(t)
			env := append(agentSecretsEnv(stand.URL, keyDir), "HOME="+home, "XDG_STATE_HOME=", "KUBERNETES_SERVICE_HOST=")
			ran := runAtStart(t, "agent-secrets "+strings.Join(args, " "), cli, append(env, row.env...), args...)
			stand.Close()
			requests := stand.requests.Load()
			var wrong []string
			if ran.exit != agentSecretsUsageExit {
				wrong = append(wrong, fmt.Sprintf("it exited %d", ran.exit))
			}
			if requests != 0 {
				wrong = append(wrong, fmt.Sprintf("it sent the broker %d request(s)", requests))
			}
			for _, name := range row.names {
				if !strings.Contains(ran.stderr, name) {
					wrong = append(wrong, fmt.Sprintf("its stderr does not name %q", name))
				}
			}
			for _, value := range row.never {
				if strings.Contains(ran.stderr, value) {
					wrong = append(wrong, fmt.Sprintf("its stderr prints %q", value))
				}
			}
			if len(wrong) > 0 {
				t.Errorf("agent-secrets %s with %q and settings file %q: %s; want exit %d with no request sent, its stderr naming each of %q and printing none of %q. Its stderr:\n%s",
					strings.Join(args, " "), row.env, row.settings, strings.Join(wrong, ", "), agentSecretsUsageExit, row.names, row.never, ran.stderr)
			}
		})
	}
}

// notLiveBroker is a broker stand-in that refuses every request as an ended enrollment's renewal
// (HTTP 401 ENROLLMENT_NOT_LIVE, which agent-secrets renew stops on with exit 76), and counts each
// one it gets.
type notLiveBroker struct {
	*httptest.Server
	requests atomic.Int64
}

// startNotLiveBroker starts a notLiveBroker, closed when t ends.
func startNotLiveBroker(t *testing.T) *notLiveBroker {
	t.Helper()
	b := &notLiveBroker{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"ENROLLMENT_NOT_LIVE","message":"not live"}`)
	}))
	t.Cleanup(b.Close)
	return b
}

// ranAtStart is what one run of a compiled binary that must end at its start left: its exit code
// and what it wrote.
type ranAtStart struct {
	exit           int
	stdout, stderr string
}

func (r ranAtStart) output() string {
	return r.stdout + r.stderr
}

// runAtStart runs binary with args and env under the shared wait's bound (testwait.Context). A
// binary that runs on, as a broker that took a setting it must refuse and then served would, is
// killed at that bound and fails t with what it wrote, rather than holding the test to its own
// timeout. name is what a failure calls the binary.
func runAtStart(t *testing.T, name, binary string, env []string, args ...string) ranAtStart {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	ran := ranAtStart{stdout: stdout.String(), stderr: stderr.String()}
	var exited *exec.ExitError
	switch {
	case ctx.Err() != nil:
		t.Fatalf("%s still ran when the test's waits gave up (%v); want it to end at its start. Its stdout:\n%s\nIts stderr:\n%s", name, ctx.Err(), ran.stdout, ran.stderr)
	case errors.As(err, &exited):
		ran.exit = exited.ExitCode()
	case err != nil:
		t.Fatalf("run %s: %v", name, err)
	}
	return ran
}
