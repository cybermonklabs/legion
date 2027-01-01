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

	"github.com/cybermonklabs/legion/packages/envoy/infra/buckets"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

const (
	bucketCreateCommandType = "command:local:Command"
	bucketCreateName        = "example-listener-buckets-create"
	bucketTaskName          = "example-listener-buckets-task"
	bucketSecretURN         = "urn:pulumi:s::p::aws:secretsmanager/secret:Secret::buckets-seed"
	bucketSeedArn           = listenerSecretArn + "buckets-seed-a1B2c3"
	bucketNATSCluster       = "example-nats-cluster"
	bucketNATSService       = "arn:aws:ecs:example-region-1:000000000000:service/" + bucketNATSCluster + "/example-nats"
	bucketNATSTask          = "arn:aws:ecs:example-region-1:000000000000:task-definition/example-nats:4"
	bucketOldNATSTask       = "arn:aws:ecs:example-region-1:000000000000:task-definition/example-nats:3"
	bucketNATSTaskURN       = resource.URN("urn:pulumi:s::p::envoy-infra:aws:NatsService$aws:ecs/taskDefinition:TaskDefinition::nats-task")
)

func constructListenerWithBucketTask(t *testing.T, tokenMode bool, natsURLs ...string) *pulumitest.Mocks {
	t.Helper()
	in := listenerInputs(t, fromUpstream)
	in["bucketsSeedSecretArn"] = property.New(bucketSeedArn).WithDependencies([]resource.URN{resource.URN(bucketSecretURN)})
	in["natsServiceArn"] = property.New(bucketNATSService).WithDependencies([]resource.URN{natsService})
	in["natsTaskDefinitionArn"] = property.New(bucketNATSTask).WithDependencies([]resource.URN{bucketNATSTaskURN})
	if tokenMode {
		delete(in, "seedSecretArn")
		in["natsAudience"] = property.New("fixture-nats-login")
	}
	if len(natsURLs) > 0 {
		urls := make([]property.Value, len(natsURLs))
		for i, url := range natsURLs {
			urls[i] = property.New(url)
		}
		in["natsUrls"] = property.New(property.NewArray(urls))
		delete(in, "natsReplicas")
	}
	m := newMocks()
	_, err := pulumitest.Construct(t, m, webhookListenerType, "example-listener", in, false, map[tokens.Package]p.ProviderReference{
		"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
		"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
	})
	require.NoError(t, err)
	return m
}

func TestWebhookListenerConstructWaitsForBucketTask(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "cmd", "envoy-infra")})
	operatorSeed, operator := testnats.User(t)
	readerSeed, reader := testnats.User(t)
	publish, subscribe := buckets.Grant()
	full := &core.Rules{Allow: []string{">"}}
	conf, err := (core.Authorization{Users: []core.User{
		{Name: "bucket-operator", NKey: operator, Publish: &core.Rules{Allow: publish}, Subscribe: &core.Rules{Allow: subscribe}},
		{Name: "test-inspector", NKey: reader, Publish: full, Subscribe: full},
	}}).Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, conf, []string{"-js"}, false)
	m := constructListenerWithBucketTask(t, true, uri, "nats://unused.example:4222")
	children := listenerRegistrationChildren(t, m)
	requireWaitsFor(t, children, "example-listener-service", bucketCreateName)
	requireWaitsFor(t, children, bucketCreateName, bucketTaskName)
	require.Contains(t, children[bucketCreateName].RPC.GetDependencies(), string(natsService))
	require.Contains(t, children[bucketCreateName].RPC.GetPropertyDependencies()["create"].GetUrns(), string(bucketNATSTaskURN))
	task := m.Named(t, taskDefinitionType, bucketTaskName)
	require.Contains(t, task.RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), bucketSecretURN)
	var containers []struct {
		Image      string
		EntryPoint []string
		Command    []string
		Secrets    []struct{ Name, ValueFrom string }
	}
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	require.Equal(t, exampleListenerArgs().Image, containers[0].Image)
	require.NotEmpty(t, containers[0].EntryPoint)
	require.Equal(t, filepath.Base(binary), filepath.Base(containers[0].EntryPoint[0]))
	require.Len(t, containers[0].Secrets, 1)
	require.Equal(t, bucketSeedArn, containers[0].Secrets[0].ValueFrom)
	require.Equal(t, "NATS_NKEY_SEED", containers[0].Secrets[0].Name)
	require.False(t, task.Inputs["taskRoleArn"].HasValue(), "only the listener task can mint role tokens")
	listenerTask := children["example-listener-task"]
	require.NotContains(t, listenerTask.Inputs["containerDefinitions"].StringValue(), bucketSeedArn)
	listener := listenerTaskContainers(t, m)["envoy-listener"]
	require.NotEmpty(t, listener.env(t)["NATS_SERVICE_TOKEN_FILE"])
	for _, secret := range listener.Secrets {
		require.NotEqual(t, "NATS_NKEY_SEED", secret.Name)
	}
	cmd := exec.CommandContext(testwait.Context(t), binary, append(containers[0].EntryPoint[1:], containers[0].Command...)...)
	cmd.Env = []string{containers[0].Secrets[0].Name + "=" + operatorSeed}
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)

	conn, err := testnats.ConnectSeed(t, uri, readerSeed)
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	copied := bus.CopiedBuckets()
	require.NotEmpty(t, copied)
	for _, bucket := range copied {
		info, err := js.StreamInfo("KV_" + bucket)
		require.NoError(t, err, "the task must create %s", bucket)
		require.Equal(t, 1, info.Config.Replicas, bucket)
	}
}

func TestWebhookListenerBucketTaskWaitsForHealthyNATSDeployment(t *testing.T) {
	t.Parallel()
	m := constructListenerWithBucketTask(t, false)
	command := m.Named(t, bucketCreateCommandType, bucketCreateName)
	script := command.Inputs["create"].StringValue()
	require.Equal(t, script, command.Inputs["update"].StringValue())
	for _, tc := range []struct {
		name, taskExit, diagnostic string
		waits                      string
		exit                       int
		launch                     bool
	}{
		{name: "stale healthy deployment then new healthy deployment", taskExit: "0", launch: true},
		{name: "last NATS poll returns healthy after the deadline", taskExit: "0", launch: true},
		{name: "accepted launch loses its reply", taskExit: "0", launch: true},
		{name: "ECS refused the launch", exit: 1, diagnostic: "AccessDeniedException"},
		{name: "task status read loses its reply", taskExit: "0", launch: true, waits: "read\nread\n"},
		{name: "task status read is denied", exit: 254, diagnostic: "AccessDeniedException", launch: true, waits: "read\n"},
		{name: "task stays running for the first read", taskExit: "0", launch: true, waits: "read\nread\n"},
		{name: "bucket command failed after readiness", taskExit: "1", exit: 1, launch: true},
		{name: "bucket task returned no exit code", taskExit: "None", exit: 1, launch: true},
		{name: "ECS read failed", exit: 70, diagnostic: "connection to ECS failed"},
		{name: "NATS did not become healthy", exit: 1, diagnostic: bucketNATSTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, testexec.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
case "$1 $2" in
  'ecs describe-services')
    [ "$4 $6 $8" = "$NATS_CLUSTER $NATS_SERVICE example-region-1" ] || exit 98
    if [ "$MODE" = "ECS read failed" ]; then
      echo "connection to ECS failed" >&2
      exit 70
    fi
    if [ -f "$STATE/stale-primary-read" ]; then
      printf 'ecs-svc/new\t%s\n' "$NATS_DEFINITION"
    else
      : > "$STATE/stale-primary-read"
      printf 'ecs-svc/old\t%s\n' "$PREVIOUS_DEFINITION"
    fi ;;
  'ecs list-tasks')
    [ "$4" = "$NATS_CLUSTER" ] || exit 98
    case "$6" in
      ecs-svc/new) printf 'arn:example:task/nats-new\n' ;;
      ecs-svc/old) printf 'arn:example:task/nats-old\n' ;;
      *) exit 98 ;;
    esac ;;
  'ecs describe-tasks')
    if [ "$6" = arn:example:task/created ]; then
      first_read=no
      if [ ! -f "$STATE/waits" ]; then first_read=yes; fi
      printf 'read\n' >> "$STATE/waits"
      if [ "$MODE" = "task status read is denied" ]; then
        echo 'An error occurred (AccessDeniedException) when calling DescribeTasks' >&2
        exit 254
      fi
      if [ "$first_read" = yes ]; then
        case "$MODE" in
          'task status read loses its reply') echo 'Failed to connect to proxy URL' >&2; exit 255 ;;
          'task stays running for the first read') printf 'RUNNING\tNone\n'; exit 0 ;;
        esac
      fi
      if [ -f "$STATE/nats-ready-at-launch" ]; then printf 'STOPPED\t%s\n' "$TASK_EXIT"; else printf 'STOPPED\t1\n'; fi
    elif [ "$6" = arn:example:task/nats-old ] && [ "$4" = "$NATS_CLUSTER" ]; then
      printf 'ecs-svc/old\tRUNNING\tRUNNING\tHEALTHY\n'
    elif [ "$6" = arn:example:task/nats-new ] && [ "$4" = "$NATS_CLUSTER" ]; then
      if [ -f "$STATE/nats-ready" ]; then health=HEALTHY; else health=UNKNOWN; fi
      printf 'ecs-svc/new\tRUNNING\tRUNNING\t%s\n' "$health"
      if [ "$health" = HEALTHY ]; then : > "$STATE/nats-healthy-result"; fi
      : > "$STATE/nats-described"
    else
      exit 98
    fi ;;
  'ecs run-task')
    printf 'attempt\n' >> "$STATE/launch-attempts"
    if [ "$MODE" = "ECS refused the launch" ]; then
      echo "An error occurred (AccessDeniedException) when calling RunTask" >&2
      exit 254
    fi
    if [ "$MODE" = "accepted launch loses its reply" ]; then
      token=
      previous=
      for arg do
        if [ "$previous" = --client-token ]; then token=$arg; break; fi
        previous=$arg
      done
      if [ -f "$STATE/launch-token" ]; then
        if [ -z "$token" ] || [ "$token" != "$(cat "$STATE/launch-token")" ]; then
          echo "RunTask would create a second task with a different token" >&2
          exit 2
        fi
        printf 'arn:example:task/created\n'
        exit 0
      fi
      printf '%s\n' "$token" > "$STATE/launch-token"
    fi
    printf 'launched\n' >> "$STATE/launches"
    if [ -f "$STATE/nats-ready" ]; then : > "$STATE/nats-ready-at-launch"; fi
    if [ "$MODE" = "accepted launch loses its reply" ]; then
      echo 'Failed to connect to proxy URL' >&2
      exit 255
    fi
    printf 'arn:example:task/created\n' ;;
  *) exit 99 ;;
esac
`), 0700))
			bashEnv := filepath.Join(dir, "clock")
			require.NoError(t, os.WriteFile(bashEnv, []byte(`if [ "$MODE" = "last NATS poll returns healthy after the deadline" ]; then
  trap 'if [ -f "$STATE/nats-healthy-result" ] && [ ! -f "$STATE/launches" ]; then SECONDS=$(( SECONDS + 10000 )); fi' DEBUG
fi
sleep() {
  if [ -f "$STATE/nats-described" ] && [ ! -f "$STATE/launches" ]; then
    if [ "$MODE" = "NATS did not become healthy" ]; then
      SECONDS=$(( SECONDS + 10000 ))
    else
      SECONDS=$(( SECONDS + 5400 ))
      : > "$STATE/nats-ready"
    fi
  fi
}
`), 0600))
			cmd := exec.CommandContext(testwait.Context(t), "/bin/bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "BASH_ENV="+bashEnv, "STATE="+dir,
				"MODE="+tc.name, "TASK_EXIT="+tc.taskExit, "NATS_CLUSTER="+bucketNATSCluster, "NATS_SERVICE="+bucketNATSService,
				"NATS_DEFINITION="+bucketNATSTask, "PREVIOUS_DEFINITION="+bucketOldNATSTask)
			out, err := cmd.CombinedOutput()
			if tc.exit == 0 {
				require.NoError(t, err, "the ECS service is registered before its NATS task is healthy: %s", out)
			} else {
				var exit *exec.ExitError
				require.True(t, errors.As(err, &exit), "expected a command failure: %v, %s", err, out)
				require.Equal(t, tc.exit, exit.ExitCode(), "%s", out)
				if tc.diagnostic != "" {
					require.Contains(t, string(out), tc.diagnostic)
				}
			}
			launches, err := os.ReadFile(filepath.Join(dir, "launches"))
			if tc.launch {
				require.NoError(t, err)
				require.Equal(t, "launched\n", string(launches))
				require.FileExists(t, filepath.Join(dir, "nats-ready-at-launch"))
			} else {
				require.ErrorIs(t, err, os.ErrNotExist, "the command launched the bucket task without confirming NATS readiness")
			}
			if tc.name == "accepted launch loses its reply" || tc.name == "ECS refused the launch" {
				attempts, err := os.ReadFile(filepath.Join(dir, "launch-attempts"))
				require.NoError(t, err)
				want := "attempt\n"
				if tc.launch {
					want += "attempt\n"
				}
				require.Equal(t, want, string(attempts))
			}
			if tc.waits != "" {
				waits, err := os.ReadFile(filepath.Join(dir, "waits"))
				require.NoError(t, err)
				require.Equal(t, tc.waits, string(waits))
			}
		})
	}
}

func TestWebhookListenerConstructRequiresNATSServiceForBucketProvisioning(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"natsServiceArn", "natsTaskDefinitionArn"} {
		t.Run(field, func(t *testing.T) {
			in := listenerInputs(t, fromUpstream)
			in["natsServiceArn"] = property.New(bucketNATSService)
			in["natsTaskDefinitionArn"] = property.New(bucketNATSTask)
			in["bucketsSeedSecretArn"] = property.New(bucketSeedArn)
			delete(in, field)
			m, _, err := construct(t, webhookListenerType, "example-listener", in, true)
			require.ErrorContains(t, err, field)
			require.Empty(t, m.Registrations())
		})
	}
}
