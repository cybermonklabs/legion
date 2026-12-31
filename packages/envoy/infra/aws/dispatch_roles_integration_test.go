package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

// Read the role inputs through JSON so this test compiles on the release without those inputs.
func TestDispatchFixedRolesRenderAOneTaskRollAndRetainTheService(t *testing.T) {
	args := minimalDispatchArgs()
	loadBalanced := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	args.Listener, args.Tailnet = loadBalanced.Listener, nil
	args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), subnetList("subnet-a", "subnet-b")
	legacy, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	original := legacy["dispatch-service"]
	require.Equal(t, "aws:ecs/service:Service", original.Type)
	require.Equal(t, 1.0, original.Inputs["desiredCount"].NumberValue())

	require.NoError(t, json.Unmarshal([]byte(`{"roles":[
		{"name":"web","roles":["api","rooms"],"replicas":2},
		{"name":"worker","roles":["worker"],"replicas":1}
	]}`), args))
	configured, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	serving := configured["dispatch-service"]
	require.Equal(t, original.RPC.GetType(), serving.RPC.GetType())
	require.Equal(t, original.RPC.GetName(), serving.RPC.GetName())
	require.Equal(t, original.RPC.GetParent(), serving.RPC.GetParent())
	require.Equal(t, 2.0, serving.Inputs["desiredCount"].NumberValue())
	require.Equal(t, 100.0, serving.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
	require.Equal(t, 150.0, serving.Inputs["deploymentMaximumPercent"].NumberValue())
	require.NotContains(t, serving.RPC.GetIgnoreChanges(), "desiredCount")

	workers := 0
	for name, r := range configured {
		if r.Type != "aws:ecs/service:Service" || name == "dispatch-service" {
			continue
		}
		workers++
		require.Equal(t, 1.0, r.Inputs["desiredCount"].NumberValue())
		require.NotContains(t, r.RPC.GetIgnoreChanges(), "desiredCount")
		if balancers, present := r.Inputs["loadBalancers"]; present && !balancers.IsNull() {
			require.Empty(t, balancers.ArrayValue(), "only API tasks receive load balancer traffic")
		}
	}
	require.Equal(t, 1, workers)
}

func TestDispatchTailnetWorkerScalesWithoutTheStateLease(t *testing.T) {
	args := minimalDispatchArgs()
	args.ClusterArn = pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example")
	require.NoError(t, json.Unmarshal([]byte(`{"connectionBudget":606,"roles":[
		{"name":"web","roles":["api","rooms"],"replicas":1,"poolSizes":{"shared":16}},
		{"name":"worker","roles":["worker"],"autoscaler":{"minReplicas":2,"maxReplicas":3,"targetCpuUtilization":60}}
	]}`), args))
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	primary := children["dispatch-service"]
	require.Equal(t, 1.0, primary.Inputs["desiredCount"].NumberValue())
	require.Equal(t, 0.0, primary.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
	require.Equal(t, 100.0, primary.Inputs["deploymentMaximumPercent"].NumberValue())
	require.Contains(t, children["dispatch-task"].Inputs["containerDefinitions"].StringValue(), "tsnet-state")

	migration := renderedContainerOf(t, children, "dispatch-migrate-task", "dispatch").env()
	require.Equal(t, "api,rooms", migration["DISPATCH_ROLES"])
	require.Equal(t, "16", migration["DISPATCH_POOL_SIZE_SHARED"])
	require.Equal(t, "46", migration["DISPATCH_CONNECTION_BUDGET"])
	require.Equal(t, "1", migration["DISPATCH_CONNECTION_PROCESSES"])

	var workers, workerTasks, targets, policies int
	for _, registration := range children {
		switch registration.Type {
		case "aws:ecs/service:Service":
			if registration.Name == "dispatch-service" {
				continue
			}
			workers++
			require.Equal(t, 2.0, registration.Inputs["desiredCount"].NumberValue())
			require.Equal(t, 150.0, registration.Inputs["deploymentMaximumPercent"].NumberValue())
			require.Contains(t, registration.RPC.GetIgnoreChanges(), "desiredCount")
		case "aws:ecs/taskDefinition:TaskDefinition":
			definitions := registration.Inputs["containerDefinitions"].StringValue()
			var containers []renderedContainer
			require.NoError(t, json.Unmarshal([]byte(definitions), &containers))
			for _, container := range containers {
				if container.env()["DISPATCH_ROLES"] == "worker" {
					workerTasks++
					require.NotContains(t, definitions, "tsnet-state")
				}
			}
		case "aws:appautoscaling/target:Target":
			targets++
			require.Equal(t, "ecs:service:DesiredCount", registration.Inputs["scalableDimension"].StringValue())
			require.Equal(t, 2.0, registration.Inputs["minCapacity"].NumberValue())
			require.Equal(t, 3.0, registration.Inputs["maxCapacity"].NumberValue())
		case "aws:appautoscaling/policy:Policy":
			policies++
			require.Equal(t, "TargetTrackingScaling", registration.Inputs["policyType"].StringValue())
			config := registration.Inputs["targetTrackingScalingPolicyConfiguration"].ObjectValue()
			require.Equal(t, 60.0, config["targetValue"].NumberValue())
			metric := config["predefinedMetricSpecification"].ObjectValue()
			require.Equal(t, "ECSServiceAverageCPUUtilization", metric["predefinedMetricType"].StringValue())
		}
	}
	require.Equal(t, 1, workers)
	require.Equal(t, 1, workerTasks)
	require.Equal(t, 1, targets)
	require.Equal(t, 1, policies)
}
