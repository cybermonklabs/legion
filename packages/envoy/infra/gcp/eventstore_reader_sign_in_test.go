package gcp_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const eventStoreReaderTokenPath = "/var/run/secrets/envoy/nats-token"

// Before the reader starts, its pod signs in to NATS as the reader does, with envoy-infra nats-sign-in from
// envoyImage: the reader's URLs, its user and its own projected token. A pod whose login NATS refuses thus never
// starts the reader, and Pulumi's wait for the Deployment fails, whether or not any durable of the reader's
// exists. The rendered command exits 0 where NATS admits the login; the same command with a token that NATS does
// not admit is the control, and there it exits 1.
func TestEventStoreReaderPodSignsInBeforeTheReaderStarts(t *testing.T) {
	t.Parallel()
	template := podTemplateOf(t, runDefaultEventStore(t), deploymentType, "event-store-reader")
	spec := template["spec"].(map[string]any)
	reader := podContainer(t, template, "reader")
	env := containerEnv(t, reader)
	inits, _ := spec["initContainers"].([]any)
	require.Len(t, inits, 1, "the pod signs in once, before the reader starts")
	check := inits[0].(map[string]any)
	require.Equal(t, "nats-sign-in", check["name"])
	require.Equal(t, eventStoreEnvoyImg, check["image"])
	require.Equal(t, []any{"/usr/local/bin/envoy-infra"}, check["command"])
	require.Equal(t, []any{"nats-sign-in", "--nats", env[eventstore.ReaderNATSURLsEnv], "--user", env[eventstore.ReaderNATSUserEnv], "--token-file", eventStoreReaderTokenPath},
		check["args"], "the check signs in with the reader's URLs and user")
	require.Equal(t, []any{map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true}}, check["volumeMounts"])
	require.Contains(t, reader["volumeMounts"], check["volumeMounts"].([]any)[0], "the check reads the reader's own projected token")
	require.NotContains(t, check, "env", "the check is handed no password")
	require.NotContains(t, check["securityContext"], "runAsUser", "the check runs as the pod's user, which owns the projected token")

	var process struct {
		Command []string `json:"command"`
		Args    []string `json:"args"`
	}
	raw, err := json.Marshal(check)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &process))
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "cmd", "envoy-infra")})
	require.Equal(t, filepath.Base(binary), filepath.Base(process.Command[0]))

	const token = "example-header.example-payload.example_signature-0"
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ClickHouseUser, Password: token})
	signIn := func(t *testing.T, given string) (string, error) {
		t.Helper()
		args := slices.Clone(process.Args)
		at := slices.Index(args, eventStoreServerURL)
		require.NotEqual(t, -1, at, "the check dials the reader's NATS URL")
		args[at] = hub.URL()
		file := slices.Index(args, eventStoreReaderTokenPath)
		require.NotEqual(t, -1, file, "the check reads the projected token")
		args[file] = filepath.Join(t.TempDir(), "nats-token")
		require.NoError(t, os.WriteFile(args[file], []byte(given), 0o600))
		cmd := exec.CommandContext(testwait.Context(t), binary, args...)
		cmd.Env = []string{}
		out, err := cmd.CombinedOutput()
		require.NotContains(t, string(out), given, "the check printed the token")
		return string(out), err
	}
	out, err := signIn(t, token)
	require.NoError(t, err, "NATS admits the reader's login: %s", out)
	out, err = signIn(t, "example-header.example-payload.refused_signature-1")
	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), "a login NATS refuses fails the check: %v %s", err, out)
	require.Equal(t, 1, exit.ExitCode(), out)
	require.Contains(t, out, "NATS did not admit the user clickhouse")
}
