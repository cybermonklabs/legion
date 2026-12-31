package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

const exampleMergeWindowImage = "example.registry/envoy-merge-window@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func TestDispatchConstructsPrivateMergeWindowWorker(t *testing.T) {
	args := seedDispatchArgs()
	args.NamePrefix = "smoke-"
	args.GithubAppClientId = "Iv1.0123456789abcdef"
	args.GithubAppPemSecretArn = pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:example/github-app")
	args.MergeWindowImage = exampleMergeWindowImage
	args.AppSettings = &envoyaws.DispatchApplicationArgs{MergeWindowRepos: []string{"example/merge-window-smoke"}}
	m, _, err := constructDispatch(t, "dispatch", args)
	require.NoError(t, err)
	children := childrenOf(t, m)

	service := inputsOf(t, children, "dispatch-merge-window-service")
	appService := inputsOf(t, children, "dispatch-service")
	workerGroup, clientGroup := "dispatch-merge-window-sg_id", "dispatch-merge-window-client-sg_id"
	const workerURN = "urn:pulumi:stack::project::envoy-infra:aws:Dispatch$aws:ecs/service:Service::dispatch-merge-window-service"
	const discoveryURN = "urn:pulumi:stack::project::envoy-infra:aws:Dispatch$aws:servicediscovery/service:Service::dispatch-merge-window-discovery"

	t.Run("app tasks alone can connect", func(t *testing.T) {
		require.Equal(t, "FARGATE", service["launchType"])
		require.Equal(t, "1.4.0", service["platformVersion"])
		require.Equal(t, appService["cluster"], service["cluster"])
		require.Empty(t, service["loadBalancers"])
		require.Equal(t, map[string]any{
			"assignPublicIp": false, "subnets": []any{"subnet-a", "subnet-b"}, "securityGroups": []any{workerGroup},
		}, service["networkConfiguration"])
		appNetwork := appService["networkConfiguration"].(map[string]any)
		require.ElementsMatch(t, []any{"dispatch-task-sg_id", clientGroup}, appNetwork["securityGroups"])
		group := inputsOf(t, children, "dispatch-merge-window-sg")
		require.Equal(t, "vpc-example", group["vpcId"])
		require.Empty(t, group["ingress"])
		require.Empty(t, group["egress"])

		var workerRules []map[string]any
		for _, r := range children {
			if r.Type == "aws:ec2/securityGroupRule:SecurityGroupRule" && r.Inputs["securityGroupId"].StringValue() == workerGroup {
				workerRules = append(workerRules, r.Inputs.Mappable())
			}
		}
		require.ElementsMatch(t, []map[string]any{
			{"type": "ingress", "securityGroupId": workerGroup, "sourceSecurityGroupId": clientGroup, "protocol": "tcp", "fromPort": float64(8780), "toPort": float64(8780)},
			{"type": "egress", "securityGroupId": workerGroup, "cidrBlocks": []any{"0.0.0.0/0"}, "protocol": "tcp", "fromPort": float64(443), "toPort": float64(443)},
		}, workerRules)
		require.Equal(t, map[string]any{
			"type": "egress", "securityGroupId": clientGroup, "sourceSecurityGroupId": workerGroup, "protocol": "tcp", "fromPort": float64(8780), "toPort": float64(8780),
		}, inputsOf(t, children, "dispatch-task-egress-merge-window"))
	})

	t.Run("the app waits for the worker at the registered address", func(t *testing.T) {
		require.Equal(t, true, service["waitForSteadyState"])
		require.Contains(t, children["dispatch-service"].RPC.GetDependencies(), workerURN)
		require.NotContains(t, children["dispatch-merge-window-service"].RPC.GetDependencies(),
			"urn:pulumi:stack::project::envoy-infra:aws:Dispatch$aws:ecs/service:Service::dispatch-service")
		require.Contains(t, children["dispatch-merge-window-service"].RPC.GetPropertyDependencies()["serviceRegistries"].GetUrns(), discoveryURN)
		ns := inputsOf(t, children, "dispatch-merge-window-namespace")
		require.Equal(t, "aws:servicediscovery/privateDnsNamespace:PrivateDnsNamespace", children["dispatch-merge-window-namespace"].Type)
		require.Equal(t, "vpc-example", ns["vpc"])
		discovery := inputsOf(t, children, "dispatch-merge-window-discovery")
		require.Equal(t, "dispatch-merge-window-namespace_id", discovery["namespaceId"])
		require.Equal(t, "dispatch-merge-window-namespace_id", discovery["dnsConfig"].(map[string]any)["namespaceId"])
		env, _ := dispatchContainerOf(t, children)
		require.Equal(t, "http://merge-window.smoke-dispatch-merge-window.internal:8780", env["DISPATCH_MERGE_WINDOW_WORKER_URL"])
		require.Equal(t, "example/merge-window-smoke", env["DISPATCH_MERGE_WINDOW_REPOS"])
	})

	t.Run("the existing image has a writable cache and no GitHub credentials", func(t *testing.T) {
		task := inputsOf(t, children, "dispatch-merge-window-task")
		require.Empty(t, service["volumeConfiguration"])
		require.EqualValues(t, 22, task["ephemeralStorage"].(map[string]any)["sizeInGib"])
		require.Equal(t, []any{map[string]any{"name": "git"}}, task["volumes"])
		require.Empty(t, task["taskRoleArn"])
		require.NotEqual(t, inputsOf(t, children, "dispatch-task")["executionRoleArn"], task["executionRoleArn"])
		for _, r := range children {
			if r.Type == "aws:iam/rolePolicy:RolePolicy" {
				require.NotEqual(t, "dispatch-merge-window-execution-role_id", r.Inputs["role"].StringValue(), r.Name)
			}
		}
		containers := containerDefinitions(t, children, "dispatch-merge-window-task")
		require.Len(t, containers, 2)
		init, worker := containers[0], containers[1]
		require.Equal(t, exampleMergeWindowImage, init["image"])
		require.Equal(t, false, init["essential"])
		require.Equal(t, "0:0", init["user"])
		require.Equal(t, true, init["readonlyRootFilesystem"])
		require.Empty(t, init["portMappings"])
		require.Empty(t, init["secrets"])
		require.Equal(t, worker["mountPoints"], init["mountPoints"])
		require.Equal(t, []any{map[string]any{"containerName": init["name"], "condition": "SUCCESS"}}, worker["dependsOn"])
		require.Equal(t, exampleMergeWindowImage, worker["image"])
		require.Empty(t, worker["entryPoint"])
		require.Equal(t, "10001:10001", worker["user"])
		require.Equal(t, true, worker["readonlyRootFilesystem"])
		require.Empty(t, worker["secrets"])
		require.ElementsMatch(t, []any{
			map[string]any{"name": "MERGE_WINDOW_LISTEN", "value": ":8780"},
			map[string]any{"name": "MERGE_WINDOW_GIT_DIR", "value": "/var/lib/merge-window"},
		}, worker["environment"])
		require.Equal(t, []any{map[string]any{"sourceVolume": "git", "containerPath": "/var/lib/merge-window", "readOnly": false}}, worker["mountPoints"])
		require.Equal(t, []any{map[string]any{"containerPort": float64(8780), "protocol": "tcp"}}, worker["portMappings"])
		health := worker["healthCheck"].(map[string]any)["command"].([]any)
		require.Contains(t, health[len(health)-1], "/livez")
		require.Contains(t, health[len(health)-1], "mktemp")
	})
}
