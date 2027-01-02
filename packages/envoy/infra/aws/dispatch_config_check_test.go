package aws_test

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/testexec"
)

const dispatchNatsSecret = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/dispatch/nats-seed-a1b2c3"

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestDispatchKeepsMigratingWithAndWithoutAnALB(t *testing.T) {
	t.Parallel()
	const migrationBudget = 30 * time.Minute
	const ecsMaxStartPeriod = 300 * time.Second
	const albDefaultProbeTimeoutSeconds = 5.0

	for _, row := range []struct {
		name string
		args func() *envoyaws.DispatchArgs
		alb  bool
	}{
		{"ALB", listenerDispatchArgs, true},
		{"tailnet", minimalDispatchArgs, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := runDefaultDispatch(t, row.args())
			require.NoError(t, err)
			containers := containerDefinitions(t, children, "dispatch-task")
			require.NotEmpty(t, containers)
			require.Equal(t, "dispatch", containers[0]["name"])
			health := containers[0]["healthCheck"].(map[string]any)
			require.NotEmpty(t, health["command"], "ECS needs a container health check command")
			assert.Equal(t, min(migrationBudget, ecsMaxStartPeriod).Seconds(), health["startPeriod"],
				"the container start period should cover as much of the migration as ECS permits")
			probeRecoverySeconds := health["interval"].(float64) + 2*health["timeout"].(float64)

			service := children["dispatch-service"]
			if row.alb {
				assert.True(t, service.Inputs["loadBalancers"].IsArray())
				group := inputsOf(t, children, "dispatch-target-group")
				targetHealth := group["healthCheck"].(map[string]any)
				assert.Equal(t, true, targetHealth["enabled"])
				timeout, ok := targetHealth["timeout"].(float64)
				if !ok {
					timeout = albDefaultProbeTimeoutSeconds
				}
				targetRecoverySeconds := targetHealth["interval"].(float64)*targetHealth["healthyThreshold"].(float64) + timeout
				probeRecoverySeconds = max(probeRecoverySeconds, targetRecoverySeconds)
			} else {
				assert.True(t, service.Inputs["loadBalancers"].IsNull())
				assert.NotContains(t, children, "dispatch-target-group")
			}

			grace := service.Inputs["healthCheckGracePeriodSeconds"]
			require.True(t, grace.IsNumber(), "the ECS scheduler needs a startup grace period")
			assert.GreaterOrEqual(t, grace.NumberValue(), migrationBudget.Seconds()+probeRecoverySeconds,
				"ECS must let the migration finish and give its probes time to recover")
			assert.True(t, service.Inputs["waitForSteadyState"].BoolValue())
			for _, raw := range []string{service.RPC.GetCustomTimeouts().GetCreate(), service.RPC.GetCustomTimeouts().GetUpdate()} {
				wait, err := time.ParseDuration(raw)
				require.NoError(t, err)
				assert.Greater(t, wait.Seconds(), grace.NumberValue(), "Pulumi must keep waiting through the ECS startup grace period")
			}
		})
	}
}

func TestDispatchRendersProjectOwnerFallbackOnlyWhenSet(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"", "operator@example.com", "Operator@example.com", "operator"} {
		t.Run(owner, func(t *testing.T) {
			in := inputs(t, *minimalDispatchArgs(), fromUpstream)
			if owner != "" {
				in["projectOwnerFallback"] = property.New(owner)
			}
			m, _, err := constructDispatchFrom(t, "dispatch", in)
			if owner == "operator" || owner == "Operator@example.com" {
				require.ErrorContains(t, err, "projectOwnerFallback")
				return
			}
			require.NoError(t, err)
			env, _ := dispatchContainerOf(t, childrenOf(t, m))
			if owner == "" {
				require.NotContains(t, env, "DISPATCH_PROJECT_OWNER_FALLBACK")
			} else {
				require.Equal(t, owner, env["DISPATCH_PROJECT_OWNER_FALLBACK"])
			}
		})
	}
}

func TestDispatchInjectsItsOwnNATSSeedThroughECS(t *testing.T) {
	t.Parallel()
	in := inputs(t, *minimalDispatchArgs(), fromUpstream)
	in["natsSeedSecretArn"] = fromUpstream(dispatchNatsSecret)
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	env, _ := dispatchContainerOf(t, children)
	dispatchNatsSeedSetting(t, children, env)
	for _, task := range children {
		if task.Type == "aws:ecs/taskDefinition:TaskDefinition" && task.Name != "dispatch-task" {
			assert.NotContains(t, task.Inputs["containerDefinitions"].StringValue(), dispatchNatsSecret, task.Name)
		}
	}
	role := children["dispatch-execution-role"]
	parent := resource.URN(role.RPC.GetParent())
	roleURN := resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), tokens.Type(role.Type), role.Name)
	policy := children["dispatch-execution-secrets-read"]
	assert.Equal(t, []string{string(roleURN)}, policy.RPC.GetPropertyDependencies()["role"].GetUrns())
	assert.Equal(t, []string{string(roleURN)}, children["dispatch-task"].RPC.GetPropertyDependencies()["executionRoleArn"].GetUrns())
	requireWaitsFor(t, children, "dispatch-task", "dispatch-execution-secrets-read")
	type secretReadPolicy struct {
		Statement []struct {
			Action   []string
			Effect   string
			Resource []string
		}
	}
	recorded := readOracleValues(t, "oracle/dispatch.registrations.json")
	recordedPolicy := recorded.get(t, policy.Name).(map[string]any)["inputs"].(map[string]any)["policy"].(string)
	var prior, document secretReadPolicy
	require.NoError(t, json.Unmarshal([]byte(recordedPolicy), &prior))
	require.Len(t, prior.Statement, 1)
	require.NotEmpty(t, prior.Statement[0].Action)
	require.NoError(t, json.Unmarshal([]byte(policy.Inputs["policy"].StringValue()), &document))
	require.Len(t, document.Statement, 1)
	assert.ElementsMatch(t, prior.Statement[0].Action, document.Statement[0].Action)
	assert.Equal(t, prior.Statement[0].Effect, document.Statement[0].Effect)
	assert.Contains(t, document.Statement[0].Resource, dispatchNatsSecret)
	for _, arn := range document.Statement[0].Resource {
		assert.NotContains(t, arn, "*")
		assert.NotContains(t, arn, "?")
	}
	for _, c := range children {
		if c.Type == "aws:iam/rolePolicy:RolePolicy" && c.Name != "dispatch-execution-secrets-read" {
			assert.NotContains(t, c.Inputs["policy"].StringValue(), dispatchNatsSecret, c.Name)
		}
	}
}

func dispatchNatsSeedSetting(t *testing.T, children map[string]pulumitest.Registration, env map[string]string) string {
	t.Helper()
	var matches []string
	names := map[string]int{}
	for _, container := range containerDefinitions(t, children, "dispatch-task") {
		if container["name"] != "dispatch" {
			continue
		}
		for _, entry := range container["secrets"].([]any) {
			secret := entry.(map[string]any)
			name := secret["name"].(string)
			names[name]++
			if secret["valueFrom"] == dispatchNatsSecret {
				matches = append(matches, name)
			}
		}
	}
	require.Len(t, matches, 1, "the Dispatch container must inject its NATS seed ARN exactly once")
	name := matches[0]
	require.NotEmpty(t, name, "the seed needs an environment setting name")
	require.Equal(t, 1, names[name], "%s must come from a single secret", name)
	_, plaintext := env[name]
	require.False(t, plaintext, "%s is also set in the plaintext environment", name)
	return name
}

func TestDispatchSignsInToNATSAsItsTaskRole(t *testing.T) {
	t.Parallel()
	in := inputs(t, *minimalDispatchArgs(), fromUpstream)
	in["natsAudience"] = property.New("fixture-nats-login")
	m, out, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	var containers []listenerTaskContainer
	require.NoError(t, json.Unmarshal([]byte(children["dispatch-task"].Inputs["containerDefinitions"].StringValue()), &containers))
	named := map[string]listenerTaskContainer{}
	for _, c := range containers {
		named[c.Name] = c
	}
	dispatch, writer := named["dispatch"], named["dispatch-nats-token"]
	seeded, _, err := constructDispatchFrom(t, "dispatch", inputs(t, *minimalDispatchArgs(), fromUpstream))
	require.NoError(t, err)
	grace := func(made map[string]pulumitest.Registration) float64 {
		return made["dispatch-service"].Inputs["healthCheckGracePeriodSeconds"].NumberValue()
	}
	require.InDelta(t, grace(childrenOf(t, seeded))+rendering.RoleTokenWaitSeconds, grace(children), 0, "ECS lets the start wait for its token")
	require.Equal(t, children["dispatch-task"].Inputs["taskRoleArn"].StringValue(), out.State.Get("taskRoleArn").AsString(), "the role that BROKER_NATS_SERVICES names")

	file := dispatch.env(t)["NATS_SERVICE_TOKEN_FILE"]
	require.Equal(t, []string{"envoy-infra", "aws-role-token", "--audience", "fixture-nats-login", "--file", file}, slices.Concat(writer.EntryPoint, writer.Command[:4]))
	require.Equal(t, dispatch.Image, writer.Image)
	require.True(t, writer.Essential, "Dispatch reads the file for each login, so ECS replaces the task when the writer stops")
	require.Len(t, dispatch.MountPoints, 1)
	require.True(t, dispatch.MountPoints[0].ReadOnly)
	require.Len(t, writer.MountPoints, 1)
	require.False(t, writer.MountPoints[0].ReadOnly)
	require.Equal(t, path.Dir(file), dispatch.MountPoints[0].ContainerPath)
	require.Equal(t, path.Dir(file), writer.MountPoints[0].ContainerPath)
	require.Equal(t, writer.MountPoints[0].SourceVolume, dispatch.MountPoints[0].SourceVolume)
	require.Contains(t, inputsOf(t, children, "dispatch-task")["volumes"], map[string]any{"name": writer.MountPoints[0].SourceVolume})
	for _, secret := range dispatch.Secrets {
		require.NotContains(t, secret.Name, "NATS")
	}

	policy := inputsOf(t, children, "dispatch-task-mint-role-tokens")
	require.Equal(t, children["dispatch-task"].RPC.GetPropertyDependencies()["taskRoleArn"].GetUrns(),
		children["dispatch-task-mint-role-tokens"].RPC.GetPropertyDependencies()["role"].GetUrns())
	require.Contains(t, policy["policy"], `"sts:IdentityTokenAudience": ["fixture-nats-login"]`)
	requireWaitsFor(t, children, "dispatch-task", "dispatch-task-mint-role-tokens")

	dir := t.TempDir()
	program, token := filepath.Join(dir, "envoy-dispatch"), filepath.Join(dir, "token")
	require.NoError(t, testexec.WriteFile(program, []byte("#!/bin/sh\ncat \"$TOKEN\"\n"), 0o755))
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\necho from the writer > \"$TOKEN\"\n"), 0o755))
	command := strings.NewReplacer("/usr/local/bin/envoy-dispatch", program, file, token)
	var start []string
	for _, word := range slices.Concat(dispatch.EntryPoint, dispatch.Command) {
		start = append(start, command.Replace(word))
	}
	run := exec.CommandContext(t.Context(), start[0], start[1:]...)
	run.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "TOKEN=" + token}
	said, err := run.CombinedOutput()
	require.NoError(t, err, "%s", said)
	require.Equal(t, "from the writer\n", string(said), "the writer's file came while the start waited")
}

func TestDispatchRefusesANATSAudienceItCannotUse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, field string
		edit        func(*envoyaws.DispatchArgs)
	}{
		{"beside a seed", "natsSeedSecretArn", func(a *envoyaws.DispatchArgs) { a.NatsSeedSecretArn = pulumi.String(dispatchNatsSecret) }},
		{"with a space", "natsAudience", func(a *envoyaws.DispatchArgs) { a.NatsAudience = "fixture login" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.NatsAudience = "fixture-nats-login"
			require.NoError(t, envoyaws.ResolveDispatch("dispatch", args))
			row.edit(args)
			requireInputError(t, envoyaws.ResolveDispatch("dispatch", args), row.field)
		})
	}
}

func TestDispatchRefusesALoginInAnAddressBesideItsRole(t *testing.T) {
	t.Parallel()
	const withLogin = "nats://legacy:fixture-password@hub.internal.example:4222"
	for _, field := range []string{"natsUrl", "nativeNatsUrls"} {
		t.Run(field, func(t *testing.T) {
			in := inputs(t, *minimalDispatchArgs(), fromUpstream)
			in[field] = fromUpstream(withLogin)
			if field == "nativeNatsUrls" {
				in[field] = property.New([]property.Value{property.New(withLogin)})
			}
			_, _, err := constructDispatchFrom(t, "dispatch", in)
			require.NoError(t, err, "a Dispatch without natsAudience signs in with the address's login")
			in["natsAudience"] = property.New("fixture-nats-login")
			_, _, err = constructDispatchFrom(t, "dispatch", in)
			require.ErrorContains(t, err, field)
			require.ErrorContains(t, err, "without URL credentials")
			require.NotContains(t, err.Error(), "fixture-password")
		})
	}
	in := inputs(t, *minimalDispatchArgs(), fromUpstream)
	in["natsAudience"] = property.New("fixture-nats-login")
	in["natsUrl"] = fromUpstream("nats://legacy:123/fixture-password@hub.internal.example:4222")
	_, _, err := constructDispatchFrom(t, "dispatch", in)
	require.ErrorContains(t, err, "natsUrl must name a NATS server without URL credentials", "a password that holds a slash")
	require.NotContains(t, err.Error(), "fixture-password")
}

func TestDispatchRefusesASeedOrWildcardInsteadOfASecretARN(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"raw seed", testSeed},
		{"wildcard", dispatchNatsSecret + "*"},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := inputs(t, *minimalDispatchArgs(), fromUpstream)
			in["natsSeedSecretArn"] = fromUpstream(row.value)
			_, _, err := constructDispatchFrom(t, "dispatch", in)
			require.ErrorContains(t, err, "natsSeedSecretArn")
			require.NotContains(t, err.Error(), row.value)
		})
	}
}

func TestEnvoyDispatchConfigCheckAcceptsTheRenderedECSEnvironment(t *testing.T) {
	t.Parallel()
	legacy := minimalDispatchArgs()
	legacy.NatsUrl = pulumi.String("nats://legacy:example,credential@example-nats.internal.example:4222")
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", "..", "cmd", "dispatch")})
	for _, row := range []struct {
		name   string
		args   *envoyaws.DispatchArgs
		origin string
	}{
		{"tailnet", minimalDispatchArgs(), "https://dispatch.example-tailnet.ts.net"},
		{"legacy credential URL", legacy, "https://dispatch.example-tailnet.ts.net"},
		{"ALB with integrations", seedDispatchArgs(), "https://dispatch.internal.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := inputs(t, *row.args, fromUpstream)
			if row.args.Listener != nil {
				row.args.WebDist, row.args.OwnReplyInbox = "/srv/dispatch-web", true
				row.args.NativeNatsUrls = []string{"nats://one.example:4222"}
				row.args.EventStore = exampleDispatchEventStore()
				in = inputs(t, *row.args, fromUpstream)
				in["projectOwnerFallback"] = property.New("operator@example.com")
				in["natsSeedSecretArn"] = fromUpstream(dispatchNatsSecret)
			}
			m, _, err := constructDispatchFrom(t, "dispatch", in)
			require.NoError(t, err)
			children := childrenOf(t, m)
			env, secrets := dispatchContainerOf(t, children)
			require.NotEmpty(t, env)
			require.Contains(t, secrets, "DATABASE_URL")
			home := t.TempDir()
			values := map[string]string{"XDG_CONFIG_HOME": home}
			for name, value := range env {
				if name == "HOME" {
					value = home
				}
				values[name] = value
			}
			for name := range secrets {
				value := "example-secret-value"
				switch name {
				case "DATABASE_URL":
					value = "postgres://dispatch:example@127.0.0.1/dispatch?sslmode=disable"
				case "DISPATCH_APP_PEM_B64":
					_, value = githubtest.Key(t)
				}
				values[name] = value
			}
			check := func(extra ...string) (string, string, error) {
				cmd := exec.CommandContext(t.Context(), binary, "config", "check")
				cmd.Dir = home
				cmd.Env = make([]string, 0, len(values)+len(extra))
				for name, value := range values {
					cmd.Env = append(cmd.Env, name+"="+value)
				}
				cmd.Env = append(cmd.Env, extra...)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				return stdout.String(), stderr.String(), err
			}
			var exit *exec.ExitError
			if row.args.Listener != nil {
				seedSetting := dispatchNatsSeedSetting(t, children, env)
				values[seedSetting] = "not-a-valid-nkey-seed"
				_, stderr, err := check()
				require.ErrorAs(t, err, &exit, "config check must reject a malformed seed in %s", seedSetting)
				require.Equal(t, 1, exit.ExitCode(), stderr)
				require.Equal(t, seedSetting+": invalid\n", stderr)
				values[seedSetting] = testSeed
			}

			const unknown = "DISPATCH_UNKNOWN_ECS_SETTING_TEST"
			_, stderr, err := check(unknown + "=test")
			require.ErrorAs(t, err, &exit)
			require.Equal(t, 1, exit.ExitCode(), stderr)
			require.Contains(t, stderr, unknown+": unknown\n")
			t.Logf("unknown-setting control reports %s: unknown and exits %d", unknown, exit.ExitCode())

			stdout, stderr, err := check()
			assert.NoError(t, err, "%s%s", stdout, stderr)
			assert.Empty(t, stderr)
			assert.Equal(t, row.origin, env["DISPATCH_SERVER_URL"])
			hub, err := url.Parse(env["NATS_URLS"])
			require.NoError(t, err)
			assert.Equal(t, "example-nats.internal.example:4222", hub.Host)
			if row.args == legacy {
				require.NotNil(t, hub.User)
				assert.Equal(t, "legacy", hub.User.Username())
				password, _ := hub.User.Password()
				assert.Equal(t, "example,credential", password)
			}
		})
	}
}
