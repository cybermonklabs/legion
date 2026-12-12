package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
)

// startBound is how long a start that its settings do not refuse is let run before it is
// stopped: a refusal comes before any dial, so far within it.
const startBound = 30 * time.Second

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

// ownSettings is the receiver's own environment: values from its closed settings list.
// Both listen addresses are deliberately occupied, and its NATS address refuses dials.
func ownSettings(t *testing.T) []string {
	t.Helper()
	values := map[string]string{
		"ENVOY_GITHUB_WEBHOOK_SECRET": "intake-test-github-secret",
		"ENVOY_SLACK_SIGNING_SECRET":  "intake-test-slack-secret",
		"NATS_URLS":                   "nats://" + testport.Refused(t),
		"ENVOY_INTAKE_LISTEN":         testport.Refused(t),
		"ENVOY_INTAKE_METRICS_LISTEN": testport.Refused(t),
	}
	environ := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	for _, setting := range receiver.Settings() {
		if value, ok := values[setting.Name]; ok {
			environ = append(environ, setting.Name+"="+value)
		}
	}
	return environ
}

// startReceiver runs the receiver's binary with environ and no argument, and answers its exit
// code and its standard error. A start that its settings refuse exits 2 before it dials anything.
// Passing settings admission can instead fail at the occupied listen addresses before any dial.
// A start still running after startBound is stopped, which reads as -1.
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

// Startup refuses settings belonging to other programs without printing their values.
// The control proves settings admission with the receiver's own settings alone, not a NATS dial.
func TestTheReceiverRefusesEverySettingOutsideItsList(t *testing.T) {
	t.Parallel()
	for _, refused := range []string{
		"GITHUB_TOKEN",                   // a GitHub credential
		"GH_TOKEN",                       // the gh command's GitHub credential
		"DISPATCH_APP_PEM_B64",           // Dispatch's GitHub App key
		"LEGION_PRIVATE_NAME_RULES_FILE", // the private-name term list
		"ENVOY_VERDICT_APP_ID",           // the listener's and the processor's verdict App
		"ENVOY_WEBHOOKS",                 // the listener's webhook routes
		"ENVOY_INTAKE_HOOK_LIST",         // the processor's hook list
		"DATABASE_URL",                   // Dispatch's database
		"BROKER_DATABASE_URL",            // the broker's database
		"AGENT_SECRETS_URL",              // the Cipher client's broker
		"MERGE_WINDOW_LISTEN",            // the merge window's address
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
		code, stderr := startReceiver(t, ownSettings(t))
		if code == 2 {
			t.Errorf("the receiver refused its own settings (exit 2); stderr:\n%s", stderr)
		}
	})
}
