package rendering_test

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
)

func listenerEnv() rendering.ListenerEnv {
	appID, trigger := "1234567", "@legion"
	return rendering.ListenerEnv{
		MachineID:      "example-machine",
		ListenHost:     "0.0.0.0",
		NatsReplicas:   1,
		Webhooks:       []string{"github", "slack"},
		ReviewerAppId:  &appID,
		MentionTrigger: &trigger,
	}
}

func withoutGitHub(e *rendering.ListenerEnv) {
	e.ReviewerAppId, e.VerdictAppId, e.MentionTrigger = nil, nil, nil
}

func TestTheListenersHealthCommandAsksForLifeOnceTheListenerServed(t *testing.T) {
	t.Parallel()
	env := listenerEnv()
	env.NatsUrls, env.Webhooks = []string{"nats://hub.internal.example:4222"}, nil
	withoutGitHub(&env)
	rendered, err := rendering.ListenerContainerDefinitions(rendering.ListenerContainer{Env: env, ApiTokenSecretArn: "arn:example"})
	require.NoError(t, err)
	var containers []struct {
		HealthCheck struct{ Command []string }
	}
	require.NoError(t, json.Unmarshal([]byte(rendered), &containers))
	require.Len(t, containers, 1)
	require.Equal(t, "CMD-SHELL", containers[0].HealthCheck.Command[0])

	type health struct {
		code   int
		status string
	}
	var answer atomic.Pointer[health]
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := answer.Load()
		if now == nil {
			panic(http.ErrAbortHandler)
		}
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(now.code)
			_ = json.NewEncoder(w).Encode(listenerwire.Health{Status: now.status})
		case "/livez":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(listener.Close)
	host, port, err := net.SplitHostPort(listener.Listener.Addr().String())
	require.NoError(t, err)
	failed := &health{http.StatusServiceUnavailable, listenerwire.HealthUnhealthy}
	for _, served := range []string{listenerwire.HealthHealthy, listenerwire.HealthDegraded} {
		t.Run(served, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, testexec.WriteFile(filepath.Join(dir, "hostname"), []byte("#!/bin/sh\necho "+host+" 192.0.2.1\n"), 0o755))
			command := strings.NewReplacer(":9020", ":"+port, "/tmp/has-served", filepath.Join(dir, "has-served")).Replace(containers[0].HealthCheck.Command[1])
			require.Contains(t, command, dir)
			for _, step := range []struct {
				what   string
				answer *health
				passes bool
			}{
				{"a listener whose start NATS refuses", failed, false},
				{"one that starts while the task before it still holds its durable", &health{http.StatusOK, listenerwire.HealthStarting}, true},
				{"one whose start is refused after that", failed, false},
				{"one that serves", &health{http.StatusOK, served}, true},
				{"one that served and lost NATS", failed, true},
				{"one that answers nothing", nil, false},
			} {
				answer.Store(step.answer)
				check := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
				check.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
				output, err := check.CombinedOutput()
				t.Logf("%s: %v %s", step.what, err, output)
				require.Equal(t, step.passes, err == nil, step.what)
			}
		})
	}
}

func TestListenerStartsAfterTheRoleTokenWriters(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := listenerEnv()
	env.NatsUrls, env.Webhooks = []string{"nats://hub.internal.example:4222"}, nil
	withoutGitHub(&env)
	env.Settings.NATSServiceTokenFile = filepath.Join(dir, "nats-token")
	env.Settings.AgentSecretsAccountTokenFile = filepath.Join(dir, "broker-token")
	env.Settings.AgentSecretsURL = "https://broker.example"
	env.Settings.PublicURL = "https://listener.example"
	require.NoError(t, os.WriteFile(env.Settings.AgentSecretsAccountTokenFile, nil, 0o600))

	rendered, err := rendering.ListenerContainerDefinitions(rendering.ListenerContainer{Env: env, ApiTokenSecretArn: "arn:example"})
	require.NoError(t, err)
	var containers []struct {
		EntryPoint  []string
		Command     []string
		Environment []struct{ Name, Value string }
	}
	require.NoError(t, json.Unmarshal([]byte(rendered), &containers))
	require.Len(t, containers, 1)

	launcher := filepath.Join(dir, "envoy-listener")
	require.NoError(t, testexec.WriteFile(launcher, []byte(`#!/bin/sh
set -eu
test "$#" -eq 0
test "$(cat "$NATS_SERVICE_TOKEN_FILE")" = nats-fixture
test "$(cat "$ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" = broker-fixture
printf 'listener started\n'
`), 0o700))
	// Advance the delayed writers only when the launch command waits. Each
	// writer publishes a complete file through a rename, like the sidecars.
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "sleep"), []byte(`#!/bin/sh
set -eu
if [ ! -s "$NATS_SERVICE_TOKEN_FILE" ]; then
    token=nats-fixture
    file="$NATS_SERVICE_TOKEN_FILE"
elif [ ! -s "$ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE" ]; then
    token=broker-fixture
    file="$ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
else
    exit 1
fi
printf '%s\n' "$token" > "$file.tmp"
mv "$file.tmp" "$file"
printf 'writer published %s\n' "$token"
`), 0o700))

	listener := containers[0]
	args := append(listener.EntryPoint, listener.Command...)
	for i, arg := range args {
		if arg == "/usr/local/bin/envoy-listener" {
			args[i] = launcher
		}
	}
	require.NotEmpty(t, args)
	cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	for _, variable := range listener.Environment {
		cmd.Env = append(cmd.Env, variable.Name+"="+variable.Value)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Equal(t, "writer published nats-fixture\nwriter published broker-fixture\nlistener started\n", string(out))

	require.NoError(t, os.Remove(env.Settings.NATSServiceTokenFile))
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\nkill -TERM \"$PPID\"\n"), 0o700))
	stopped := exec.CommandContext(t.Context(), args[0], args[1:]...)
	stopped.Env = cmd.Env
	out, _ = stopped.CombinedOutput()
	require.Equal(t, 143, stopped.ProcessState.ExitCode(), "the start ends itself on a stop while it waits for a token")
	require.Empty(t, string(out), "a stop while the start waits for a token starts no listener")
}

func TestListenerEnvCheck(t *testing.T) {
	appID := func(v string) *string { return &v }
	intRef := func(v int) *int { return &v }
	for _, row := range []struct {
		name   string
		mutate func(*rendering.ListenerEnv)
		input  string
		err    string
	}{
		{name: "github and slack", mutate: func(*rendering.ListenerEnv) {}},
		{name: "no webhook", mutate: func(e *rendering.ListenerEnv) { withoutGitHub(e); e.Webhooks = []string{} }},
		{name: "github alone", mutate: func(e *rendering.ListenerEnv) { e.Webhooks = []string{"github"} }},
		{name: "slack alone", mutate: func(e *rendering.ListenerEnv) { withoutGitHub(e); e.Webhooks = []string{"slack"} }},
		{name: "both in the other order", mutate: func(e *rendering.ListenerEnv) { e.Webhooks = []string{"slack", "github"} }},
		{
			name:   "a webhook this version does not know",
			mutate: func(e *rendering.ListenerEnv) { e.Webhooks = []string{"github", "slack", "ghostwispr"} },
			input:  "webhooks", err: `webhooks[2] "ghostwispr" must be github or slack`,
		},
		{
			name:   "github without an App ID",
			mutate: func(e *rendering.ListenerEnv) { e.ReviewerAppId = nil },
			input:  "verdictAppId", err: `verdictAppId or the legacy reviewerAppId is required with webhook "github"`,
		},
		{
			name:   "github with a blank reviewerAppId",
			mutate: func(e *rendering.ListenerEnv) { e.ReviewerAppId = appID(" ") },
			input:  "reviewerAppId", err: `reviewerAppId is blank`,
		},
		{name: "github with the default mention trigger", mutate: func(e *rendering.ListenerEnv) { e.MentionTrigger = nil }},
		{name: "github with a verdictAppId", mutate: func(e *rendering.ListenerEnv) { e.VerdictAppId = appID("5341240") }},
		{
			name:   "github with a blank verdictAppId",
			mutate: func(e *rendering.ListenerEnv) { e.VerdictAppId = appID(" ") },
			input:  "verdictAppId", err: "verdictAppId is blank",
		},
		{
			name:   "github with a verdictAppId that is not a number",
			mutate: func(e *rendering.ListenerEnv) { e.VerdictAppId = appID("not-a-number") },
			input:  "verdictAppId", err: `verdictAppId "not-a-number" is not a GitHub App id: a whole number above 0, with no leading zero`,
		},
		{
			name:   "github with a verdictAppId with a leading zero",
			mutate: func(e *rendering.ListenerEnv) { e.VerdictAppId = appID("05341240") },
			input:  "verdictAppId", err: `verdictAppId "05341240" is not a GitHub App id`,
		},
		{
			name: "a verdictAppId with github unlisted",
			mutate: func(e *rendering.ListenerEnv) {
				withoutGitHub(e)
				e.Webhooks, e.VerdictAppId = []string{"slack"}, appID("5341240")
			},
			input: "verdictAppId", err: `verdictAppId is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a reviewerAppId with github unlisted",
			mutate: func(e *rendering.ListenerEnv) { e.Webhooks, e.MentionTrigger = []string{"slack"}, nil },
			input:  "reviewerAppId", err: `reviewerAppId is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a mentionTrigger with github unlisted",
			mutate: func(e *rendering.ListenerEnv) { e.Webhooks, e.ReviewerAppId = []string{"slack"}, nil },
			input:  "mentionTrigger", err: `mentionTrigger is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a reviewerAppId with no webhook",
			mutate: func(e *rendering.ListenerEnv) { e.Webhooks, e.MentionTrigger = []string{}, nil },
			input:  "reviewerAppId", err: `reviewerAppId is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a mentionTrigger with no webhook",
			mutate: func(e *rendering.ListenerEnv) { e.Webhooks, e.ReviewerAppId = []string{}, nil },
			input:  "mentionTrigger", err: `mentionTrigger is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a machineId holding '%', refused by core.ListenerConfig.Check",
			mutate: func(e *rendering.ListenerEnv) { e.MachineID = "example%2Ehost" },
			input:  "machineId",
			err:    "machineId holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names",
		},
		{
			name:   "a blank listenHost",
			mutate: func(e *rendering.ListenerEnv) { e.ListenHost = " " },
			input:  "listenHost", err: "listenHost is required: the listener binds 127.0.0.1 without it",
		},
		{
			name:   "no NATS replica",
			mutate: func(e *rendering.ListenerEnv) { e.NatsReplicas = 0 },
			input:  "natsReplicas", err: "natsReplicas 0 is below 1",
		},
		{
			name:   "more NATS replicas than NATS keeps",
			mutate: func(e *rendering.ListenerEnv) { e.NatsReplicas = 6 },
			input:  "natsReplicas", err: "natsReplicas 6 is above 5, the most copies NATS keeps",
		},
		{
			name:   "five NATS replicas",
			mutate: func(e *rendering.ListenerEnv) { e.NatsReplicas = 5 },
		},
		{
			name:   "a sender limit",
			mutate: func(e *rendering.ListenerEnv) { e.SenderMessagesPerMinute, e.SenderMessageBurst = intRef(4), intRef(8) },
		},
		{
			name:   "a sender burst with no rate, refused by core.CheckSenderLimit",
			mutate: func(e *rendering.ListenerEnv) { e.SenderMessageBurst = intRef(8) },
			input:  "senderMessageBurst", err: "senderMessageBurst is given without senderMessagesPerMinute",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := listenerEnv()
			row.mutate(&e)
			err := e.Check()
			if row.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, row.err)
			var refused *core.InputError
			require.True(t, errors.As(err, &refused), "%v is a core.InputError", err)
			require.Equal(t, row.input, refused.Input)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestListenerEnvWritesTheVerdictAppIdOnlyWhenGiven(t *testing.T) {
	e := listenerEnv()
	e.NatsUrls = []string{"nats://example-bus.example-namespace.internal.example:4222"}
	without, err := e.Variables()
	require.NoError(t, err)
	require.NotContains(t, strings.Join(without, "\n"), "ENVOY_VERDICT_APP_ID")

	verdictApp := "5341240"
	e.VerdictAppId = &verdictApp
	with, err := e.Variables()
	require.NoError(t, err)
	require.Equal(t, append(without, "ENVOY_VERDICT_APP_ID=5341240"), with)
}
