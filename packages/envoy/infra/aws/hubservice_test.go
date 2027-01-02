package aws_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/roleservice/server"
)

const hubServiceNATS = "nats://example-nats.internal.example:4222"

type hubServiceRow struct {
	typ, name, program, tokenSetting string
	args                             any
	settle                           time.Duration
	natsURLs                         func(environ []string) ([]string, error)
}

func hubServices() map[string]hubServiceRow {
	return map[string]hubServiceRow{
		"role service": {
			typ: "envoy-infra:aws:RoleService", name: "roles", program: "envoy-role-service", tokenSetting: "NATS_SERVICE_TOKEN_FILE",
			args: envoyaws.RoleServiceArgs{
				Image: exampleDispatchImage, NatsUrls: pulumi.ToStringArray([]string{hubServiceNATS}), NatsAudience: "fixture-nats-login",
				ClusterArn: pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"), SubnetIds: pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}),
				SecurityGroupId: pulumi.String("sg-example"), NamePrefix: "trial-", IamPath: "/envoy/",
			},
			natsURLs: func(environ []string) ([]string, error) {
				values, err := server.ReadSettings(environ)
				return values.NATSURLs, err
			},
		},
		"fan-out": {
			typ: "envoy-infra:aws:Fanout", name: "copies", program: "envoy-fanout", tokenSetting: "ENVOY_FANOUT_NATS_TOKEN_FILE", settle: 30 * time.Second,
			args: envoyaws.FanoutArgs{
				Image: exampleDispatchImage, NatsUrls: pulumi.ToStringArray([]string{hubServiceNATS}), NatsAudience: "fixture-nats-login",
				ClusterArn: pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"), SubnetIds: pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}),
				SecurityGroupId: pulumi.String("sg-example"), NamePrefix: "trial-", IamPath: "/envoy/",
				InstructionsFrom: pulumi.StringRef("2030-01-31T09:00:00Z"), QuietCopies: pulumi.IntRef(2),
			},
			natsURLs: func(environ []string) ([]string, error) {
				values, err := service.ReadSettings(environ)
				return values.LogURLs, err
			},
		},
		"read service": {
			typ: "envoy-infra:aws:ReadService", name: "reads", program: "envoy-catchup", tokenSetting: "ENVOY_CATCHUP_NATS_TOKEN_FILE", settle: 45 * time.Second,
			args: envoyaws.ReadServiceArgs{
				Image: exampleDispatchImage, NatsUrls: pulumi.ToStringArray([]string{hubServiceNATS}), NatsAudience: "fixture-nats-login",
				ClusterArn: pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"), SubnetIds: pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}),
				SecurityGroupId: pulumi.String("sg-example"), NamePrefix: "trial-", IamPath: "/envoy/",
				ProgramRecords:          `{"everyone":{"follow":["notifications.>"]}}`,
				GitHubRepositoryRenames: "acme/old=acme/new", SourceCheck: true,
			},
			natsURLs: func(environ []string) ([]string, error) {
				values, err := catchup.ReadSettings(environ)
				return values.NATSURLs, err
			},
		},
	}
}

func TestAServiceOfTheHubSignsInAsItsOwnTaskRole(t *testing.T) {
	for what, row := range hubServices() {
		t.Run(what, func(t *testing.T) {
			m, resp, err := construct(t, row.typ, row.name, inputs(t, row.args, fromUpstream), false)
			require.NoError(t, err)
			children := childrenOf(t, m)
			task := children[row.name+"-task"]
			var containers []listenerTaskContainer
			require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
			program, writer := containers[0], containers[1]
			require.Equal(t, []string{"/usr/local/bin/" + row.program}, program.EntryPoint)

			file := program.env(t)[row.tokenSetting]
			token := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(token, []byte("a-token"), 0o600))
			var environ []string
			for name, value := range program.env(t) {
				environ = append(environ, name+"="+strings.ReplaceAll(value, file, token))
			}
			urls, err := row.natsURLs(environ)
			require.NoError(t, err, "the program takes the environment it gets")
			require.Equal(t, []string{hubServiceNATS}, urls)

			require.Equal(t, []string{"--audience", "fixture-nats-login", "--file", file}, writer.Command[:4])
			require.True(t, writer.Essential)
			require.Equal(t, path.Dir(file), program.MountPoints[0].ContainerPath)
			require.Equal(t, path.Dir(file), writer.MountPoints[0].ContainerPath)
			require.Equal(t, writer.MountPoints[0].SourceVolume, program.MountPoints[0].SourceVolume)
			require.Empty(t, program.Secrets)

			role := children[row.name+"-task-role"]
			require.Equal(t, "trial-"+row.name+"-task-role", role.Inputs["name"].StringValue(), "an operator writes the role into the auth service's settings before it exists")
			require.Equal(t, "/envoy/", role.Inputs["path"].StringValue())
			require.Equal(t, "arn:example:role/"+row.name+"-task-role", resp.State.Get("taskRoleArn").AsString())
			var trust struct{ Statement []map[string]any }
			require.NoError(t, json.Unmarshal([]byte(role.Inputs["assumeRolePolicy"].StringValue()), &trust))
			require.Len(t, trust.Statement, 1)
			require.Equal(t, map[string]any{"Service": "ecs-tasks.amazonaws.com"}, trust.Statement[0]["Principal"], "the auth service takes the role for this one program")

			mint := children[row.name+"-task-mint-role-tokens"]
			require.Equal(t, task.RPC.GetPropertyDependencies()["taskRoleArn"].GetUrns(), mint.RPC.GetPropertyDependencies()["role"].GetUrns())
			require.Contains(t, mint.Inputs["policy"].StringValue(), `"sts:IdentityTokenAudience": ["fixture-nats-login"]`)
			requireWaitsFor(t, children, row.name+"-task", row.name+"-task-mint-role-tokens")
			require.Contains(t, inputsOf(t, children, row.name+"-no-running-task")["alarmActions"], resp.State.Get("alarmTopicArn").AsString())
		})
	}
}

func TestANewTaskOfTheHubCountsOnceItHasStayedReady(t *testing.T) {
	for what, row := range hubServices() {
		t.Run(what, func(t *testing.T) {
			var ready atomic.Bool
			program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/readyz" && !ready.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			t.Cleanup(program.Close)
			m, _, err := construct(t, row.typ, row.name, inputs(t, row.args, fromUpstream), false)
			require.NoError(t, err)
			check := containerDefinitions(t, childrenOf(t, m), row.name+"-task")[0]["healthCheck"].(map[string]any)["command"].([]any)
			require.Equal(t, "CMD-SHELL", check[0])
			dir := t.TempDir()
			command := regexp.MustCompile(`http://127\.0\.0\.1:\d+`).ReplaceAllString(check[1].(string), program.URL)
			command = strings.ReplaceAll(command, "/tmp/", dir+"/")
			healthy := func() bool { return exec.CommandContext(t.Context(), "/bin/sh", "-c", command).Run() == nil }
			readyFor := func(d time.Duration) {
				since := strconv.FormatInt(time.Now().Add(-d).Unix(), 10)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ready-since"), []byte(since), 0o600))
			}

			require.False(t, healthy(), "a task that has never been ready holds the deployment back")
			ready.Store(true)
			require.Equal(t, row.settle == 0, healthy(), "the first ready answer")
			if row.settle > 0 {
				readyFor(row.settle - 5*time.Second)
				require.False(t, healthy(), "ready for too short a time")
				readyFor(row.settle)
				ready.Store(false)
				require.False(t, healthy())
				ready.Store(true)
				require.False(t, healthy(), "the time starts again once the task was not ready")
				readyFor(row.settle)
				require.True(t, healthy())
			}
			ready.Store(false)
			require.True(t, healthy(), "a task that served stays while the hub is away")
			program.Close()
			require.False(t, healthy(), "a process that answers nothing is replaced")
		})
	}
}

func TestAServiceOfTheHubRefusesInputsItCannotRunWith(t *testing.T) {
	for what, row := range hubServices() {
		for field, value := range map[string]property.Value{
			"image": property.New("example.registry/envoy:latest"), "natsAudience": property.New("fixture login"), "namePrefix": property.New(strings.Repeat("a", 38)),
			"natsUrls": property.New([]property.Value{property.New("nats://login:planted-password@example-nats.internal.example:4222")}),
		} {
			t.Run(what+"/"+field, func(t *testing.T) {
				in := inputs(t, row.args, fromUpstream)
				in[field] = value
				_, _, err := construct(t, row.typ, "a-component-name-of-thirty", in, false)
				require.ErrorContains(t, err, field)
				require.NotContains(t, err.Error(), "planted-password")
			})
		}
	}
}

func TestTheReadServiceStartsOnceItsProgramRecordsAreAFile(t *testing.T) {
	const records = `{"everyone": {"follow": ["notifications.>"]}, "programs": [], "note": "100% of it's \\ \"$HOME\""}`
	in := inputs(t, hubServices()["read service"].args, fromUpstream)
	in["programRecords"] = property.New(records)
	m, _, err := construct(t, "envoy-infra:aws:ReadService", "reads", in, false)
	require.NoError(t, err)
	children := childrenOf(t, m)
	var containers []listenerTaskContainer
	require.NoError(t, json.Unmarshal([]byte(children["reads-task"].Inputs["containerDefinitions"].StringValue()), &containers))
	program, writer := containers[0], containers[2]
	require.False(t, writer.Essential, "ECS takes the condition SUCCESS for a container that may end")
	require.Contains(t, containerDefinitions(t, children, "reads-task")[0]["dependsOn"], map[string]any{"containerName": writer.Name, "condition": "SUCCESS"})
	file := program.env(t)["ENVOY_CATCHUP_PROGRAM_RECORDS_FILE"]
	require.Equal(t, path.Dir(file), program.MountPoints[1].ContainerPath)
	require.True(t, program.MountPoints[1].ReadOnly)
	require.Equal(t, path.Dir(file), writer.MountPoints[0].ContainerPath)
	require.Equal(t, program.MountPoints[1].SourceVolume, writer.MountPoints[0].SourceVolume)
	require.Contains(t, inputsOf(t, children, "reads-task")["volumes"], map[string]any{"name": writer.MountPoints[0].SourceVolume})

	written := filepath.Join(t.TempDir(), "records.json")
	words := append(slices.Clone(writer.EntryPoint), strings.ReplaceAll(writer.Command[0], file, written))
	run := exec.CommandContext(t.Context(), words[0], words[1:]...)
	for name, value := range writer.env(t) {
		run.Env = append(run.Env, name+"="+value)
	}
	said, err := run.CombinedOutput()
	require.NoError(t, err, "%s", said)
	got, err := os.ReadFile(written)
	require.NoError(t, err)
	require.Equal(t, records, string(got))
	info, err := os.Stat(written)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm(), "root writes it, and the program reads it as another user")

	for _, refused := range []string{"", "null", "[]", "{"} {
		in["programRecords"] = property.New(refused)
		_, _, err := construct(t, "envoy-infra:aws:ReadService", "reads", in, false)
		require.ErrorContains(t, err, "programRecords", refused)
	}
}

func TestTheReadServiceHasRoomForTheOldMailItHolds(t *testing.T) {
	task := func(t *testing.T, gib *property.Value) (map[string]string, map[string]any, error) {
		in := inputs(t, hubServices()["read service"].args, fromUpstream)
		if gib != nil {
			in["oldMailGib"] = *gib
		}
		m, _, err := construct(t, "envoy-infra:aws:ReadService", "reads", in, false)
		if err != nil {
			return nil, nil, err
		}
		children := childrenOf(t, m)
		var containers []listenerTaskContainer
		require.NoError(t, json.Unmarshal([]byte(children["reads-task"].Inputs["containerDefinitions"].StringValue()), &containers))
		return containers[0].env(t), inputsOf(t, children, "reads-task"), nil
	}
	env, size, err := task(t, nil)
	require.NoError(t, err)
	require.NotContains(t, env, "ENVOY_CATCHUP_OLD_MAIL_GIB")
	require.Equal(t, "768MiB", env["GOMEMLIMIT"])
	require.Equal(t, "2048", size["memory"])
	for gib, want := range map[float64]struct{ memory, goMemory string }{2: {"4096", "3GiB"}, 6: {"8192", "7GiB"}} {
		value := property.New(gib)
		env, size, err = task(t, &value)
		require.NoError(t, err)
		require.Equal(t, strconv.Itoa(int(gib)), env["ENVOY_CATCHUP_OLD_MAIL_GIB"])
		require.Equal(t, want.goMemory, env["GOMEMLIMIT"])
		require.Equal(t, want.memory, size["memory"])
	}
	for _, gib := range []float64{1, 7} {
		value := property.New(gib)
		_, _, err := task(t, &value)
		require.ErrorContains(t, err, "oldMailGib")
	}
}

func TestAnUpdateOfFanoutStartsOneReplicaMoreThanItHas(t *testing.T) {
	for _, replicas := range []int{1, 2, 3, 7, 8} {
		in := inputs(t, hubServices()["fan-out"].args, fromUpstream)
		in["replicas"] = property.New(float64(replicas))
		m, _, err := construct(t, "envoy-infra:aws:Fanout", "copies", in, false)
		require.NoError(t, err)
		ecs := m.One(t, ecsServiceType).Inputs
		require.EqualValues(t, replicas, ecs["desiredCount"].NumberValue())
		require.EqualValues(t, 100, ecs["deploymentMinimumHealthyPercent"].NumberValue())
		require.Equal(t, replicas+1, replicas*int(ecs["deploymentMaximumPercent"].NumberValue())/100)
	}
}
