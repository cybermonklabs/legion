package aws_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func execChildren(t *testing.T, component string, enabled bool) (map[string]pulumitest.Registration, string, string) {
	t.Helper()
	set := func(args any) {
		if enabled {
			field := reflect.ValueOf(args).Elem().FieldByName("EcsExec")
			require.True(t, field.IsValid(), "ecsExec override is available")
			field.SetBool(true)
		}
	}
	switch component {
	case "nats":
		args := minimalNatsArgs()
		set(args)
		_, children := runNats(t, args)
		return children, "example-nats-service", "example-nats-task-ecs-exec"
	case "listener":
		args := minimalListenerArgs()
		set(args)
		return runListenerWithRandom(t, args), "example-listener-service", "example-listener-task-ecs-exec"
	default:
		args := minimalDispatchArgs()
		set(args)
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err)
		return children, "dispatch-service", "dispatch-task-ecs-exec-session"
	}
}

func TestEcsExecIsOffByDefault(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			children, service, policy := execChildren(t, component, false)
			require.Equal(t, false, inputsOf(t, children, service)["enableExecuteCommand"])
			require.NotContains(t, children, policy)
			for name, child := range children {
				if child.Type == rolePolicyType {
					require.False(t, strings.Contains(strings.ToLower(child.Inputs["policy"].StringValue()), "ssmmessages:"), name)
				}
			}
		})
	}
}

func TestEcsExecTrueKeepsTodaysService(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch"} {
		t.Run(component, func(t *testing.T) {
			children, service, policy := execChildren(t, component, true)
			require.Equal(t, true, inputsOf(t, children, service)["enableExecuteCommand"])
			require.Contains(t, inputsOf(t, children, policy)["policy"], "ssmmessages:CreateControlChannel")
		})
	}
}
