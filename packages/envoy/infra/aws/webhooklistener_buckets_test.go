package aws_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testexec"
)

const (
	bucketCreateCommandType = "command:local:Command"
	bucketCreateName        = "example-listener-buckets-create"
	bucketTaskName          = "example-listener-buckets-task"
	bucketRoleURN           = "urn:pulumi:s::p::aws:iam/role:Role::buckets-role"
	bucketRoleArn           = "arn:aws:iam::000000000000:role/envoy/example-listener-buckets"
	bucketAudience          = "fixture-nats-login"
	bucketTokenFile         = "/var/run/secrets/envoy-buckets/token"
	bucketNATSCluster       = "example-nats-cluster"
	bucketNATSService       = "arn:aws:ecs:example-region-1:000000000000:service/" + bucketNATSCluster + "/example-nats"
	bucketNATSTask          = "arn:aws:ecs:example-region-1:000000000000:task-definition/example-nats:4"
	bucketOldNATSTask       = "arn:aws:ecs:example-region-1:000000000000:task-definition/example-nats:3"
	bucketNATSTaskURN       = resource.URN("urn:pulumi:s::p::envoy-infra:aws:NatsService$aws:ecs/taskDefinition:TaskDefinition::nats-task")
)

func bucketTaskInputs(t *testing.T) map[string]property.Value {
	t.Helper()
	in := listenerInputs(t, fromUpstream)
	in["bucketsTaskRoleArn"] = property.New(bucketRoleArn).WithDependencies([]resource.URN{bucketRoleURN})
	in["natsServiceArn"] = property.New(bucketNATSService).WithDependencies([]resource.URN{natsService})
	in["natsTaskDefinitionArn"] = property.New(bucketNATSTask).WithDependencies([]resource.URN{bucketNATSTaskURN})
	delete(in, "seedSecretArn")
	in["natsAudience"] = property.New(bucketAudience)
	return in
}

func constructListenerWithBucketTask(t *testing.T, natsURLs ...string) *pulumitest.Mocks {
	t.Helper()
	in := bucketTaskInputs(t)
	if len(natsURLs) > 0 {
		urls := make([]property.Value, len(natsURLs))
		for i, url := range natsURLs {
			urls[i] = property.New(url)
		}
		in["natsUrls"] = property.New(property.NewArray(urls))
		delete(in, "natsReplicas")
	}
	m, err := constructWithCommandProvider(t, in)
	require.NoError(t, err)
	return m
}

func constructWithCommandProvider(t *testing.T, in map[string]property.Value) (*pulumitest.Mocks, error) {
	t.Helper()
	m := newMocks()
	_, err := pulumitest.Construct(t, m, webhookListenerType, "example-listener", in, false, map[tokens.Package]p.ProviderReference{
		"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
		"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
	})
	return m, err
}

type bucketTaskContainer struct {
	Name, Image string
	Essential   bool
	EntryPoint  []string
	Command     []string
	Secrets     []struct{ Name, ValueFrom string }
	MountPoints []struct {
		SourceVolume, ContainerPath string
		ReadOnly                    bool
	}
}

func bucketCreateGrant(t *testing.T) (publish, subscribe []string) {
	t.Helper()
	legacy, subscribe := buckets.Grant()
	for _, subject := range legacy {
		if !strings.Contains(subject, "RESTORE") {
			publish = append(publish, subject)
		}
	}
	require.Less(t, len(publish), len(legacy), "the bucket task's grant holds no RESTORE and no restore-chunk upload")
	return publish, subscribe
}

func TestWebhookListenerConstructWaitsForBucketTask(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "cmd", "envoy-infra")})
	token := "example-header.example-payload.example_signature-0"
	publish, subscribe := bucketCreateGrant(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ServiceUser, Password: token,
		Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: publish}, Subscribe: testnats.GrantRules{Allow: subscribe}}})
	m := constructListenerWithBucketTask(t, hub.URL(), "nats://unused.example:4222")
	children := listenerRegistrationChildren(t, m)
	requireWaitsFor(t, children, "example-listener-service", bucketCreateName)
	requireWaitsFor(t, children, bucketCreateName, bucketTaskName)
	require.Contains(t, children[bucketCreateName].RPC.GetDependencies(), string(natsService))
	require.Contains(t, children[bucketCreateName].RPC.GetPropertyDependencies()["create"].GetUrns(), string(bucketNATSTaskURN))
	task := m.Named(t, taskDefinitionType, bucketTaskName)
	require.Equal(t, bucketRoleArn, task.Inputs["taskRoleArn"].StringValue(), "the task signs in as the role that the broker lists as buckets")
	require.Contains(t, task.RPC.GetPropertyDependencies()["taskRoleArn"].GetUrns(), bucketRoleURN)
	require.Equal(t, []any{map[string]any{"name": "buckets-role-token"}}, inputsOf(t, children, bucketTaskName)["volumes"])
	var containers []bucketTaskContainer
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 2)
	main, sidecar := containers[0], containers[1]
	require.Equal(t, "envoy-buckets", main.Name)
	require.Equal(t, exampleListenerArgs().Image, main.Image)
	require.Empty(t, main.Secrets, "the task reads no seed")
	require.Equal(t, []string{"/bin/sh", "-c"}, main.EntryPoint)
	require.Len(t, main.Command, 1)
	require.Contains(t, main.Command[0], " --token-file "+bucketTokenFile)
	require.Len(t, main.MountPoints, 1)
	require.Equal(t, "buckets-role-token", main.MountPoints[0].SourceVolume)
	require.True(t, main.MountPoints[0].ReadOnly)
	require.Equal(t, "buckets-role-token", sidecar.Name)
	require.False(t, sidecar.Essential, "the task ends when the bucket command ends")
	require.Equal(t, []string{"envoy-infra", "aws-role-token"}, sidecar.EntryPoint)
	require.Equal(t, []string{"--audience", bucketAudience, "--file", bucketTokenFile, "--owner", "envoy"}, sidecar.Command)
	require.Empty(t, sidecar.Secrets)
	require.NotContains(t, task.Inputs["containerDefinitions"].StringValue(), "NATS_NKEY_SEED")
	listener := listenerTaskContainers(t, m)["envoy-listener"]
	require.NotEmpty(t, listener.env(t)["NATS_SERVICE_TOKEN_FILE"])
	for _, secret := range listener.Secrets {
		require.NotEqual(t, "NATS_NKEY_SEED", secret.Name)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	script := strings.NewReplacer(bucketTokenFile, file, "/usr/local/bin/envoy-infra", binary).Replace(main.Command[0])
	require.NotEqual(t, main.Command[0], script, "the rig runs the task's own command on a file and a binary of its own")
	run := func(script string) ([]byte, error) {
		cmd := exec.CommandContext(testwait.Context(t), main.EntryPoint[0], append(main.EntryPoint[1:], script)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		return cmd.CombinedOutput()
	}
	start := strings.Index(script, "\nexec ")
	require.Positive(t, start)
	output, err := run("set -eu" + script[start:])
	require.Error(t, err, "control: the command without the wait starts before the sidecar writes the token, and fails: %s", output)

	written := time.AfterFunc(3*time.Second, func() {
		staged := filepath.Join(dir, "token.new")
		if err := os.WriteFile(staged, []byte(token), 0o600); err != nil {
			t.Errorf("write the token: %v", err)
			return
		}
		if err := os.Rename(staged, file); err != nil {
			t.Errorf("publish the token: %v", err)
		}
	})
	defer written.Stop()
	output, err = run(script)
	require.NoError(t, err, "the task's command waits for the sidecar's token: %s", output)

	conn, err := natsgo.Connect(hub.AdminURL)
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
	m := constructListenerWithBucketTask(t)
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
			in := bucketTaskInputs(t)
			delete(in, field)
			m, _, err := construct(t, webhookListenerType, "example-listener", in, true)
			require.ErrorContains(t, err, field)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestWebhookListenerBucketTaskNeedsARoleTokenForItsOwnRole(t *testing.T) {
	t.Parallel()
	resolved := func(v string) property.Value {
		return property.New(v).WithDependencies([]resource.URN{bucketRoleURN})
	}
	for _, tc := range []struct {
		name, input, want string
		registers         bool
		edit              func(map[string]property.Value)
	}{
		{"the removed seed", "bucketsSeedSecretArn", "buckets/-/*=<role ARN>", false, func(in map[string]property.Value) {
			in["bucketsSeedSecretArn"] = property.New(listenerSecretArn + "buckets-seed-a1B2c3")
		}},
		{"a seeded listener", "bucketsTaskRoleArn", "needs natsAudience", false, func(in map[string]property.Value) {
			delete(in, "natsAudience")
			in["seedSecretArn"] = property.New(listenerSecretArn + "nats-seed")
		}},
		{"a user's ARN", "bucketsTaskRoleArn", "the ARN of an IAM role", false, func(in map[string]property.Value) {
			in["bucketsTaskRoleArn"] = property.New("arn:aws:iam::000000000000:user/example-listener-buckets")
		}},
		{"the listener's own role", "bucketsTaskRoleArn", "must differ from taskRoleArn", false, func(in map[string]property.Value) {
			in["taskRoleArn"] = property.New(bucketRoleArn)
			in["bucketsTaskRoleArn"] = property.New(bucketRoleArn)
		}},
		{"the listener's role on another path in capitals", "bucketsTaskRoleArn", "must differ from taskRoleArn", false, func(in map[string]property.Value) {
			in["taskRoleArn"] = property.New(bucketRoleArn)
			in["bucketsTaskRoleArn"] = property.New("arn:aws:iam::000000000000:role/other/EXAMPLE-LISTENER-BUCKETS")
		}},
		{"a user's ARN once it resolves", "bucketsTaskRoleArn", "the ARN of an IAM role", true, func(in map[string]property.Value) {
			in["bucketsTaskRoleArn"] = resolved("arn:aws:iam::000000000000:user/example-listener-buckets")
		}},
		{"the listener's own role once it resolves", "bucketsTaskRoleArn", "must differ from taskRoleArn", true, func(in map[string]property.Value) {
			in["taskRoleArn"] = resolved(bucketRoleArn)
			in["bucketsTaskRoleArn"] = resolved(bucketRoleArn)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := bucketTaskInputs(t)
			tc.edit(in)
			m, err := constructWithCommandProvider(t, in)
			require.ErrorContains(t, err, tc.input)
			require.ErrorContains(t, err, tc.want)
			if !tc.registers {
				require.Empty(t, m.Registrations())
				return
			}
			require.ErrorContains(t, err, webhookListenerType+" example-listener: "+tc.input)
			require.False(t, slices.ContainsFunc(m.Registrations(), func(r pulumitest.Registration) bool { return r.Name == bucketTaskName }),
				"the bucket task is not defined with a role the broker cannot list as buckets")
		})
	}
}
