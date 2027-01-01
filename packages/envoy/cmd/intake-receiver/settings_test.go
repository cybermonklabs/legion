package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

const startBound = 30 * time.Second

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(heldLinesEnv); ok {
		os.Exit(receiverWithItsLinesHeld())
	}
	os.Exit(cmdtest.Main(m))
}

func ownSettings(t *testing.T) []string {
	t.Helper()
	return []string{
		"ENVOY_GITHUB_WEBHOOK_SECRET=intake-test-github-secret",
		"ENVOY_SLACK_SIGNING_SECRET=intake-test-slack-secret",
		"ENVOY_INTAKE_QUEUE_CI=pubsub://example/ci",
		"ENVOY_INTAKE_QUEUE_OTHER=pubsub://example/other",
		"ENVOY_INTAKE_LISTEN=" + testport.Refused(t),
		"ENVOY_INTAKE_METRICS_LISTEN=" + testport.Refused(t),
	}
}

func startReceiver(t *testing.T, environ []string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startBound)
	defer cancel()
	command := exec.CommandContext(ctx, cmdtest.Build(t, name))
	command.Env = environ
	var stderr strings.Builder
	command.Stderr = &stderr
	err := command.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	return 0, stderr.String()
}

func TestTheReceiverRefusesEverySettingOutsideItsList(t *testing.T) {
	t.Parallel()
	for _, refused := range []string{
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"DISPATCH_APP_PEM_B64",
		"LEGION_PRIVATE_NAME_RULES_FILE",
		"ENVOY_VERDICT_APP_ID",
		"ENVOY_WEBHOOKS",
		"ENVOY_INTAKE_HOOK_LIST",
		"DATABASE_URL",
		"BROKER_DATABASE_URL",
		"AGENT_SECRETS_URL",
		"MERGE_WINDOW_LISTEN",
		"NATS_URLS",
		"NATS_NKEY_SEED",
		"NATS_NKEY_SEED_FILE",
		"NATS_SERVICE_TOKEN_FILE",
		"NATS_SERVICE_GOOGLE_AUDIENCE",
		"ENVOY_INTAKE_READ_CI",
		"ENVOY_INTAKE_READ_OTHER",
		"ENVOY_INTAKE_FAILED",
	} {
		t.Run(refused, func(t *testing.T) {
			t.Parallel()
			code, stderr := startReceiver(t, append(ownSettings(t), refused+"=a-value"))
			if code != 2 || !strings.Contains(stderr, refused) {
				t.Errorf("the receiver's start beside %s exited %d, want 2 with a refusal naming %s; stderr:\n%s", refused, code, refused, stderr)
			}
			if strings.Contains(stderr, "a-value") {
				t.Errorf("the refusal of %s prints its value; stderr:\n%s", refused, stderr)
			}
		})
	}
	t.Run("control: its own settings alone", func(t *testing.T) {
		t.Parallel()
		fixture := queuetest.NewPubSub(t, nil)
		process, _, observations := receiverProcess(t, fixture)
		awaitCLIHealth(t, process, observations, "/readyz", 200)
		process.Terminate(t)
		process.WaitExit(t, "receiver with only its own settings")
		if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("receiver with only its own settings exited %d:\n%s", code, process.Output.String())
		}
	})
}
