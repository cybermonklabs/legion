package aws_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// execRun is one component's run with ecsExec set: its children, its service's, Exec policy's and
// task definition's logical names, and its main container's name.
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

// mainContainer is the run's main container definition.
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

func TestEcsExecIsOffByDefault(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			run := execChildren(t, component, false)
			require.Equal(t, false, inputsOf(t, run.children, run.service)["enableExecuteCommand"])
			require.NotContains(t, run.children, run.policy)
			for name, child := range run.children {
				if child.Type == rolePolicyType {
					require.False(t, strings.Contains(strings.ToLower(child.Inputs["policy"].StringValue()), "ssmmessages:"), name)
				}
			}
		})
	}
}

// With Exec off the service forces no deployment: a forced one stays in the service's state, so
// every later update that is not tags-only would start a new deployment. Control: set
// forceNewDeployment again where Exec is off.
func TestEcsExecOffSetsNoForcedDeployment(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			run := execChildren(t, component, false)
			service := inputsOf(t, run.children, run.service)
			require.NotContains(t, service, "forceNewDeployment")
			require.NotContains(t, service, "triggers")
		})
	}
}

// With Exec off the main container carries envoy-infra.ecs-exec=off, so a change of the Exec setting
// registers one new task definition revision, and ECS rolls the tasks once, starting each new task
// under the new setting. With Exec on there is no label: the task definition stays as before.
func TestEcsExecOffLabelsTheMainContainer(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			off := execChildren(t, component, false)
			require.Equal(t, map[string]any{"envoy-infra.ecs-exec": "off"}, off.mainContainer(t)["dockerLabels"])
			on := execChildren(t, component, true)
			require.NotContains(t, on.mainContainer(t), "dockerLabels")
			for _, c := range containerDefinitions(t, off.children, off.task) {
				if c["name"] != off.container {
					require.NotContains(t, c, "dockerLabels", "only the main container carries the label")
				}
			}
		})
	}
}

func TestEcsExecTrueKeepsTodaysService(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			run := execChildren(t, component, true)
			require.Equal(t, true, inputsOf(t, run.children, run.service)["enableExecuteCommand"])
			require.NotContains(t, inputsOf(t, run.children, run.service), "forceNewDeployment")
			require.NotContains(t, inputsOf(t, run.children, run.service), "triggers")
			require.Equal(t, ecsExecPolicy, inputsOf(t, run.children, run.policy)["policy"])
		})
	}
}
