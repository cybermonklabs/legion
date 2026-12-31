package aws_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	bucketCreateCommandType = "command:local:Command"
	bucketCreateName        = "example-listener-buckets-create"
	bucketTaskName          = "example-listener-buckets-task"
	bucketSecretURN         = "urn:pulumi:s::p::aws:secretsmanager/secret:Secret::buckets-seed"
	bucketSeedArn           = listenerSecretArn + "buckets-seed-a1B2c3"
)

func TestWebhookListenerConstructWaitsForBucketTask(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	in["bucketsSeedSecretArn"] = property.New(bucketSeedArn).WithDependencies([]resource.URN{resource.URN(bucketSecretURN)})
	m := newMocks()
	_, err := pulumitest.Construct(t, m, webhookListenerType, "example-listener", in, false, map[tokens.Package]p.ProviderReference{
		"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
		"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
	})
	require.NoError(t, err)
	children := listenerRegistrationChildren(t, m)
	requireWaitsFor(t, children, "example-listener-service", bucketCreateName)
	requireWaitsFor(t, children, bucketCreateName, bucketTaskName)
	require.Contains(t, children[bucketCreateName].RPC.GetDependencies(), string(natsService))
	task := m.Named(t, taskDefinitionType, bucketTaskName)
	require.Contains(t, task.RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), bucketSecretURN)
	var containers []struct {
		Name       string
		Image      string
		EntryPoint []string
		Command    []string
		Secrets    []struct{ Name, ValueFrom string }
	}
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	require.Equal(t, exampleListenerArgs().Image, containers[0].Image)
	require.Equal(t, []string{"/usr/local/bin/envoy-infra"}, containers[0].EntryPoint)
	require.Equal(t, []string{"buckets", "create", "--nats", "nats://example-bus.example-namespace.internal.example:4222", "--replicas", "1"}, containers[0].Command)
	require.Len(t, containers[0].Secrets, 1)
	require.Equal(t, "NATS_NKEY_SEED", containers[0].Secrets[0].Name)
	require.Equal(t, bucketSeedArn, containers[0].Secrets[0].ValueFrom)

	command := m.Named(t, bucketCreateCommandType, bucketCreateName)
	script := command.Inputs["create"].StringValue()
	for _, status := range []string{"0", "1", "None"} {
		t.Run(status, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
case "$1 $2" in
  'ecs run-task') printf '%s\n' arn:example:task/created ;;
  'ecs wait') [ "$3 $7" = 'tasks-stopped arn:example:task/created' ] ;;
  'ecs describe-tasks') [ "$6" = 'arn:example:task/created' ] && printf '%s\n' "$FAKE_TASK_EXIT" ;;
  *) exit 99 ;;
esac
`), 0700))
			cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_TASK_EXIT="+status)
			out, err := cmd.CombinedOutput()
			if status == "0" {
				require.NoError(t, err, "%s", out)
				return
			}
			var exit *exec.ExitError
			require.True(t, errors.As(err, &exit), "command should fail for ECS exit %s: %v, %s", status, err, out)
			require.Contains(t, string(out), containers[0].Name+" exited "+status)
		})
	}
}

func TestWebhookListenerConstructRequiresNATSServiceForBucketProvisioning(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	delete(in, "natsServiceArn")
	in["bucketsSeedSecretArn"] = property.New(bucketSeedArn)
	m, _, err := construct(t, webhookListenerType, "example-listener", in, true)
	require.ErrorContains(t, err, "natsServiceArn")
	require.Empty(t, m.Registrations())
}
