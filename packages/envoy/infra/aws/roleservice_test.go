package aws_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/roleservice/server"
)

const roleServiceType = "envoy-infra:aws:RoleService"

func roleServiceArgs() *envoyaws.RoleServiceArgs {
	return &envoyaws.RoleServiceArgs{
		Image: exampleDispatchImage, NatsUrls: pulumi.ToStringArray([]string{"nats://example-nats.internal.example:4222"}), NatsAudience: "fixture-nats-login",
		ClusterArn: pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"), SubnetIds: pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}),
		SecurityGroupId: pulumi.String("sg-example"), NamePrefix: "trial-", IamPath: "/envoy/",
		PermissionsBoundaryArn:  pulumi.String("arn:aws:iam::000000000000:policy/example-boundary"),
		SenderMessagesPerMinute: pulumi.IntRef(30), SenderMessageBurst: pulumi.IntRef(5),
	}
}

func TestRoleServiceSignsInAsItsOwnTaskRole(t *testing.T) {
	m, resp, err := construct(t, roleServiceType, "roles", inputs(t, *roleServiceArgs(), fromUpstream), false)
	require.NoError(t, err)
	children := childrenOf(t, m)
	task := children["roles-task"]
	var containers []listenerTaskContainer
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
	service, writer := containers[0], containers[1]

	var environ []string
	for name, value := range service.env(t) {
		environ = append(environ, name+"="+value)
	}
	values, err := server.ReadSettings(environ)
	require.NoError(t, err, "envoy-role-service takes the environment it gets")
	require.Equal(t, []string{"nats://example-nats.internal.example:4222"}, values.NATSURLs)
	require.Equal(t, ratelimit.Limit{Every: 2 * time.Second, Burst: 5}, values.Limit)
	_, port, err := net.SplitHostPort(values.Listen)
	require.NoError(t, err)
	require.Contains(t, containerDefinitions(t, children, "roles-task")[0]["healthCheck"].(map[string]any)["command"].([]any)[1], "127.0.0.1:"+port+";")
	require.Equal(t, []string{"/usr/local/bin/envoy-role-service"}, service.EntryPoint)

	file := service.env(t)["NATS_SERVICE_TOKEN_FILE"]
	require.Equal(t, []string{"--audience", "fixture-nats-login", "--file", file}, writer.Command[:4])
	require.True(t, writer.Essential)
	require.Equal(t, path.Dir(file), service.MountPoints[0].ContainerPath)
	require.Equal(t, path.Dir(file), writer.MountPoints[0].ContainerPath)
	require.Equal(t, writer.MountPoints[0].SourceVolume, service.MountPoints[0].SourceVolume)
	require.True(t, service.MountPoints[0].ReadOnly, "the service does not write its own token")
	require.Empty(t, service.Secrets)

	role := children["roles-task-role"]
	require.Equal(t, "trial-roles-task-role", role.Inputs["name"].StringValue(), "an operator writes the role into the auth service's settings before it exists")
	require.Equal(t, "/envoy/", role.Inputs["path"].StringValue())
	for _, made := range []string{"roles-task-role", "roles-execution-role"} {
		require.Equal(t, "arn:aws:iam::000000000000:policy/example-boundary", children[made].Inputs["permissionsBoundary"].StringValue())
	}
	require.Equal(t, "arn:example:role/roles-task-role", resp.State.Get("taskRoleArn").AsString())
	require.Equal(t, task.RPC.GetPropertyDependencies()["taskRoleArn"].GetUrns(), children["roles-task-mint-role-tokens"].RPC.GetPropertyDependencies()["role"].GetUrns())
	require.Contains(t, children["roles-task-mint-role-tokens"].Inputs["policy"].StringValue(), `"sts:IdentityTokenAudience": ["fixture-nats-login"]`)
	requireWaitsFor(t, children, "roles-task", "roles-task-mint-role-tokens")
	require.Contains(t, inputsOf(t, children, "roles-no-running-task")["alarmActions"], resp.State.Get("alarmTopicArn").AsString())
}

func TestRoleServiceHealthAsksForReadinessOnlyUntilTheFirstAnswer(t *testing.T) {
	var ready atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" && !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(hub.Close)
	m, _, err := construct(t, roleServiceType, "roles", inputs(t, *roleServiceArgs(), fromUpstream), false)
	require.NoError(t, err)
	check := containerDefinitions(t, childrenOf(t, m), "roles-task")[0]["healthCheck"].(map[string]any)["command"].([]any)
	require.Equal(t, "CMD-SHELL", check[0])
	command := strings.NewReplacer("http://127.0.0.1:9040", hub.URL, "/tmp/has-served", filepath.Join(t.TempDir(), "has-served")).Replace(check[1].(string))
	healthy := func() bool { return exec.CommandContext(t.Context(), "/bin/sh", "-c", command).Run() == nil }

	require.False(t, healthy(), "a task that has never been ready holds the deployment back")
	ready.Store(true)
	require.True(t, healthy())
	ready.Store(false)
	require.True(t, healthy(), "a task that served stays while the hub is away")
	hub.Close()
	require.False(t, healthy(), "a process that answers nothing is replaced")
}

func TestRoleServiceRefusesInputsItCannotRunWith(t *testing.T) {
	for _, row := range []struct {
		field string
		value property.Value
	}{
		{"image", property.New("example.registry/envoy:latest")},
		{"natsAudience", property.New("fixture login")},
		{"namePrefix", property.New(strings.Repeat("a", 38))},
		{"namePrefix", property.New("trial.")},
		{"natsUrls", property.New([]property.Value{})},
		{"natsUrls", property.New([]property.Value{property.New("nats://example-user:example-word@example-nats.internal.example:4222")})},
		{"senderMessageBurst", property.New(0.0)},
	} {
		t.Run(row.field, func(t *testing.T) {
			in := inputs(t, *roleServiceArgs(), fromUpstream)
			in[row.field] = row.value
			_, _, err := construct(t, roleServiceType, "a-component-name-of-thirty", in, false)
			require.ErrorContains(t, err, row.field)
		})
	}
}
