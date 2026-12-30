package aws_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const dispatchRoleArn = "arn:aws:iam::000000000000:role/envoy/example-dispatch-task"

type renderedTask struct {
	inputs     map[string]any
	containers map[string]map[string]any
}

func renderedTaskOf(t *testing.T, children map[string]pulumitest.Registration, task string) renderedTask {
	t.Helper()
	r := renderedTask{inputs: inputsOf(t, children, task), containers: map[string]map[string]any{}}
	for _, c := range containerDefinitions(t, children, task) {
		r.containers[c["name"].(string)] = c
	}
	return r
}

func (r renderedTask) env(name string) map[string]string {
	env := map[string]string{}
	for _, e := range r.containers[name]["environment"].([]any) {
		entry := e.(map[string]any)
		env[entry["name"].(string)] = entry["value"].(string)
	}
	return env
}

func (r renderedTask) volumes() []string {
	var names []string
	volumes, _ := r.inputs["volumes"].([]any)
	for _, v := range volumes {
		names = append(names, v.(map[string]any)["name"].(string))
	}
	return names
}

func mountsOf(container map[string]any) map[string]map[string]any {
	mounts := map[string]map[string]any{}
	list, _ := container["mountPoints"].([]any)
	for _, m := range list {
		mount := m.(map[string]any)
		mounts[mount["sourceVolume"].(string)] = mount
	}
	return mounts
}

func requireTokenFromItsOwnWriter(t *testing.T, r renderedTask, reader, audience string) {
	t.Helper()
	writer, ok := r.containers["nats-token-writer"]
	require.True(t, ok, "the task has its token writer beside %s", reader)
	file := r.env(reader)["NATS_SERVICE_TOKEN_FILE"]
	require.NotEmpty(t, file, "%s reads its token from a file", reader)
	writes := mountsOf(writer)["nats-token"]
	require.NotNil(t, writes, "the writer mounts the task's token volume")
	require.Equal(t, false, writes["readOnly"])
	require.True(t, strings.HasPrefix(file, writes["containerPath"].(string)+"/"), "%s names %s, outside the writer's mount %s", reader, file, writes["containerPath"])
	reads := mountsOf(r.containers[reader])["nats-token"]
	require.NotNil(t, reads, "%s mounts the writer's volume", reader)
	require.Equal(t, writes["containerPath"], reads["containerPath"])
	require.Equal(t, true, reads["readOnly"])
	require.Contains(t, r.volumes(), "nats-token")
	invocation := strings.Join(append(toStrings(writer["entryPoint"]), toStrings(writer["command"])...), " ")
	require.Equal(t, "/usr/local/bin/envoy-identity sts --audience "+audience+" --token-file "+file, invocation,
		"the writer names its own entry point, since the Envoy image's is the listener")
	require.Equal(t, true, writer["essential"], "a dead writer restarts the service's task")
	require.Equal(t, []any{map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"}}, r.containers[reader]["dependsOn"])
	secrets, _ := r.containers[reader]["secrets"].([]any)
	for _, s := range secrets {
		require.NotContains(t, s.(map[string]any)["name"], "NATS", "the definition holds no token")
	}
}

func toStrings(v any) []string {
	var out []string
	for _, e := range v.([]any) {
		out = append(out, e.(string))
	}
	return out
}

func identityPolicyOf(t *testing.T, children map[string]pulumitest.Registration, name string) (role string, statement map[string]any) {
	t.Helper()
	inputs := inputsOf(t, children, name)
	var doc struct {
		Statement []map[string]any
	}
	require.NoError(t, json.Unmarshal([]byte(inputs["policy"].(string)), &doc))
	require.Len(t, doc.Statement, 1)
	return inputs["role"].(string), doc.Statement[0]
}

func requireTheCalloutsAudienceAlone(t *testing.T, statement map[string]any, audience string) {
	t.Helper()
	require.Equal(t, "sts:GetWebIdentityToken", statement["Action"])
	condition := statement["Condition"].(map[string]any)
	require.Equal(t, map[string]any{"sts:IdentityTokenAudience": audience}, condition["ForAllValues:StringEquals"])
	require.Equal(t, map[string]any{"sts:IdentityTokenAudience": "false"}, condition["Null"], "a request naming no audience is refused")
	require.Equal(t, map[string]any{"sts:SigningAlgorithm": "RS256"}, condition["StringEquals"])
	require.Equal(t, map[string]any{"sts:DurationSeconds": "3600"}, condition["NumericLessThanEquals"])
}

func TestDispatchSettings(t *testing.T) {
	for _, row := range []struct {
		name  string
		edit  func(a *envoyaws.DispatchArgs)
		check func(t *testing.T, children map[string]pulumitest.Registration)
	}{
		{
			name: "NATS_SERVICE_TOKEN_FILE names the token its own writer keeps",
			edit: func(a *envoyaws.DispatchArgs) { a.NatsAudience = "envoy-nats" },
			check: func(t *testing.T, children map[string]pulumitest.Registration) {
				r := renderedTaskOf(t, children, "dispatch-task")
				requireTokenFromItsOwnWriter(t, r, "dispatch", "envoy-nats")
				role, statement := identityPolicyOf(t, children, "dispatch-task-sts-identity-token")
				require.Equal(t, "dispatch-task-role_id", role, "the writer's grant is on the task's own role")
				requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
				var trust struct{ Statement []map[string]any }
				require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "dispatch-task-role")["assumeRolePolicy"].(string)), &trust))
				require.Equal(t, map[string]any{"StringEquals": map[string]any{"aws:SourceAccount": oracleAccount}}, trust.Statement[0]["Condition"])
			},
		},
		{
			name: "a task role passed in carries the writer's grant and runs the task",
			edit: func(a *envoyaws.DispatchArgs) {
				a.NatsAudience, a.TaskRoleArn = "envoy-nats", pulumi.String(dispatchRoleArn)
			},
			check: func(t *testing.T, children map[string]pulumitest.Registration) {
				require.NotContains(t, children, "dispatch-task-role", "no role is made beside the one passed in")
				r := renderedTaskOf(t, children, "dispatch-task")
				require.Equal(t, dispatchRoleArn, r.inputs["taskRoleArn"])
				requireTokenFromItsOwnWriter(t, r, "dispatch", "envoy-nats")
				role, _ := identityPolicyOf(t, children, "dispatch-task-sts-identity-token")
				require.Equal(t, "example-dispatch-task", role)
				require.Equal(t, "example-dispatch-task", inputsOf(t, children, "dispatch-task-files-access")["role"],
					"Dispatch's own grants go on the role passed in")
			},
		},
		{
			name: "without natsAudience no writer and no token file",
			edit: func(*envoyaws.DispatchArgs) {},
			check: func(t *testing.T, children map[string]pulumitest.Registration) {
				r := renderedTaskOf(t, children, "dispatch-task")
				require.NotContains(t, r.containers, "nats-token-writer")
				require.NotContains(t, r.env("dispatch"), "NATS_SERVICE_TOKEN_FILE")
				require.NotContains(t, r.volumes(), "nats-token")
				require.NotContains(t, children, "dispatch-task-sts-identity-token")
				require.NotContains(t, children, "dispatch-nats-token-stale")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			row.edit(args)
			children, err := runDefaultDispatch(t, args)
			require.NoError(t, err)
			row.check(t, children)
		})
	}
	t.Run("an audience STS cannot take is refused", func(t *testing.T) {
		args := minimalDispatchArgs()
		args.NatsAudience = "envoy nats"
		_, err := runDefaultDispatch(t, args)
		requireInputError(t, err, "natsAudience")
	})
}
