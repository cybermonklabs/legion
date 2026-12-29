package aws_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

type execRun struct {
	children              map[string]pulumitest.Registration
	service, policy, task string
	container             string
}

func execChildren(t *testing.T, component string, enabled bool) execRun {
	t.Helper()
	switch component {
	case "nats":
		args := minimalNatsArgs()
		args.EcsExec = enabled
		_, children := runNats(t, args)
		return execRun{children, "example-nats-service", "example-nats-task-ecs-exec", "example-nats-task", "nats"}
	case "listener":
		args := minimalListenerArgs()
		args.EcsExec = enabled
		return execRun{runListenerWithRandom(t, args), "example-listener-service", "example-listener-task-ecs-exec",
			"example-listener-task", rendering.ListenerContainerName}
	default:
		args := minimalDispatchArgs()
		args.EcsExec = enabled
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err)
		return execRun{children, "dispatch-service", "dispatch-task-ecs-exec-session", "dispatch-task", "dispatch"}
	}
}

func (r execRun) mainContainer(t *testing.T) map[string]any {
	t.Helper()
	for _, c := range containerDefinitions(t, r.children, r.task) {
		if c["name"] == r.container {
			return c
		}
	}
	require.Failf(t, "no main container", "%s has no container %s", r.task, r.container)
	return nil
}

func TestEcsExec(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component+"/disabled", func(t *testing.T) {
			run := execChildren(t, component, false)
			service := inputsOf(t, run.children, run.service)
			require.Equal(t, false, service["enableExecuteCommand"])
			require.NotContains(t, service, "forceNewDeployment")
			require.NotContains(t, service, "triggers")
			require.NotContains(t, run.children, run.policy)
			for name, child := range run.children {
				if child.Type == rolePolicyType {
					require.False(t, strings.Contains(strings.ToLower(child.Inputs["policy"].StringValue()), "ssmmessages:"), name)
				}
			}
			require.Equal(t, map[string]any{"envoy-infra.ecs-exec": "off"}, run.mainContainer(t)["dockerLabels"])
			for _, c := range containerDefinitions(t, run.children, run.task) {
				if c["name"] != run.container {
					require.NotContains(t, c, "dockerLabels", "only the main container carries the label")
				}
			}
		})
		t.Run(component+"/enabled", func(t *testing.T) {
			run := execChildren(t, component, true)
			service := inputsOf(t, run.children, run.service)
			require.Equal(t, true, service["enableExecuteCommand"])
			require.NotContains(t, service, "forceNewDeployment")
			require.NotContains(t, service, "triggers")
			require.Equal(t, ecsExecPolicy, inputsOf(t, run.children, run.policy)["policy"])
			require.NotContains(t, run.mainContainer(t), "dockerLabels")
		})
	}
}
