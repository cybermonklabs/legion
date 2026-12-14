package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// requireMountsDeclared checks every task definition among children: each mountPoint of each of its
// containers names a volume the task definition declares, or ECS refuses to register it.
func requireMountsDeclared(t *testing.T, children map[string]pulumitest.Registration) int {
	t.Helper()
	checked := 0
	for name, c := range children {
		if c.Type != "aws:ecs/taskDefinition:TaskDefinition" {
			continue
		}
		declared := map[string]bool{}
		if v, ok := c.Inputs["volumes"]; ok {
			for _, volume := range v.ArrayValue() {
				declared[volume.ObjectValue()["name"].StringValue()] = true
			}
		}
		var containers []struct {
			Name        string `json:"name"`
			MountPoints []struct {
				SourceVolume string `json:"sourceVolume"`
			} `json:"mountPoints"`
		}
		require.NoError(t, json.Unmarshal([]byte(c.Inputs["containerDefinitions"].StringValue()), &containers), name)
		for _, container := range containers {
			for _, mount := range container.MountPoints {
				require.True(t, declared[mount.SourceVolume],
					"%s: container %s mounts volume %q, which the task definition does not declare", name, container.Name, mount.SourceVolume)
			}
		}
		checked++
	}
	return checked
}

// For each component that runs the tailnet sidecar, on each of its ways in and networks, every
// container's mount names a volume its task definition declares.
func TestEveryMountNamesADeclaredVolume(t *testing.T) {
	type run func(t *testing.T) (map[string]pulumitest.Registration, error)
	for _, row := range []struct {
		name string
		run  run
	}{
		{"Dispatch on a tailnet, own network", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, minimalDispatchArgs())
		}},
		{"Dispatch behind a listener, named VPC", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, listenerDispatchArgs())
		}},
		{"SecretsBroker on a tailnet, own network", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, minimalBrokerArgs())
		}},
		{"SecretsBroker behind its certificate, own network", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, certificateBrokerArgs())
		}},
		{"SecretsBroker behind its certificate, named VPC", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			args := certificateBrokerArgs()
			args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
			return runDefaultBroker(t, args)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := row.run(t)
			require.NoError(t, err)
			require.NotZero(t, requireMountsDeclared(t, children), "no task definition registered")
		})
	}
}
