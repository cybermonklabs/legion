package aws

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	bucketsContainer   = "envoy-buckets"
	bucketsTokenVolume = "buckets-role-token"
	bucketsTokenDir    = "/var/run/secrets/envoy-buckets"
)

func newListenerBucketProvisioning(ctx *pulumi.Context, name, family string, args *WebhookListenerArgs, place onceTaskPlace,
	logs *cloudwatch.LogGroup, executionRole, listenerRole pulumi.StringOutput, tags pulumi.StringMap,
	policies []pulumi.Resource, opts ...pulumi.ResourceOption,
) (*local.Command, error) {
	role := pulumi.All(args.BucketsTaskRoleArn, listenerRole).ApplyT(func(v []any) (string, error) {
		role := v[0].(string)
		if _, err := roleNameFromArn("bucketsTaskRoleArn", role); err != nil {
			return "", fmt.Errorf("%s %s: %w", webhookListenerType, name, err)
		}
		if err := checkBucketsTaskRole(v[1].(string), role); err != nil {
			return "", fmt.Errorf("%s %s: %w", webhookListenerType, name, err)
		}
		return role, nil
	}).(pulumi.StringOutput)
	definitions := pulumi.All(args.NatsUrls.ToStringArrayOutput(), logs.Name, place.region).ApplyT(func(v []any) (string, error) {
		urls, logGroup, region := v[0].([]string), v[1].(string), v[2].(string)
		listener := args.environment(urls)
		if _, err := listener.Variables(); err != nil {
			return "", err
		}
		return bucketsDefinitions(args.Image, args.NatsAudience, urls[0], listener.NatsReplicas, logGroup, region), nil
	}).(pulumi.StringOutput)
	taskArgs := fargateTask{
		family: family + "-buckets", cpu: "256", memory: "512", executionRoleArn: executionRole, taskRoleArn: role,
		containerDefinitions: definitions, tags: tags,
	}.args()
	taskArgs.Volumes = ecs.TaskDefinitionVolumeArray{ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(bucketsTokenVolume)}}
	task, err := ecs.NewTaskDefinition(ctx, name+"-buckets-task", taskArgs, append(slices.Clip(opts), pulumi.DependsOn(policies))...)
	if err != nil {
		return nil, err
	}
	script := pulumi.All(place.cluster, task.Arn, place.securityGroup, logs.Name, place.subnets, place.region,
		args.NatsServiceArn, args.NatsTaskDefinitionArn).ApplyT(func(v []any) (string, error) {
		wait, err := bucketNATSWaitScript(v[6].(string), v[7].(string))
		if err != nil {
			return "", err
		}
		run := runOnceScript(onceTask{
			cluster: v[0].(string), taskDefinitionArn: v[1].(string), securityGroup: v[2].(string),
			logGroup: v[3].(string), subnets: v[4].([]string), region: v[5].(string),
			containerName: bucketsContainer, exitContainer: bucketsContainer, otherContainers: []string{bucketsTokenVolume},
			waitMinutes: int(core.BucketProvisioningTimeout / time.Minute),
		})
		return wait + run, nil
	}).(pulumi.StringOutput)
	timeout := (core.NATSDeploymentWait + core.BucketProvisioningTimeout + 5*time.Minute).String()
	opts = append(slices.Clip(opts), pulumi.DependsOn(place.waits),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: timeout, Update: timeout}))
	return local.NewCommand(ctx, name+"-buckets-create", &local.CommandArgs{
		Create: script, Update: script, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}),
		Triggers: pulumi.Array{task.Arn, args.NatsServiceArn, args.NatsTaskDefinitionArn},
	}, opts...)
}

func checkBucketsTaskRole(listener, buckets string) error {
	if sameRole(listener, buckets) {
		return core.InputErrorf("bucketsTaskRoleArn", "bucketsTaskRoleArn must differ from taskRoleArn: both sign in to NATS as the user service, the auth service gives each role one service, and the listener and the bucket task are two. IAM names a role by its account and its name, whatever the path or the letter case")
	}
	return nil
}

func bucketsDefinitions(image, audience, natsURL string, replicas int, logGroup, region string) string {
	token := bucketsTokenDir + "/token"
	words := []string{core.EnvoyInfraExecutable}
	for _, arg := range append(core.CopiedBucketCreateArgs(natsURL, replicas), "--token-file", token) {
		words = append(words, core.ShellQuote(arg))
	}
	script := "set -eu\nfor attempt in $(seq 1 60); do [ -s " + token + ` ] && break; [ "$attempt" -lt 60 ] || { echo 'Buckets role-token file did not appear' >&2; exit 1; }; sleep 2; done` +
		"\nexec " + strings.Join(words, " ")
	return core.PyJSON([]core.Object{{
		{Key: "name", Value: bucketsContainer},
		{Key: "image", Value: image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "command", Value: []string{script}},
		{Key: "mountPoints", Value: []core.Object{mountAt(bucketsTokenVolume, bucketsTokenDir, true)}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, bucketsContainer)},
	}, awsRoleTokenSidecar(image, region, logGroup, bucketsTokenVolume, bucketsTokenDir, audience)}, core.PyJSONOptions{EnsureASCII: true})
}

func bucketNATSWaitScript(service, definition string) (string, error) {
	ecsService, err := arn.Parse(service)
	parts := strings.Split(ecsService.Resource, "/")
	if err != nil || ecsService.Service != "ecs" || len(parts) != 3 || parts[0] != "service" || parts[1] == "" || parts[2] == "" {
		return "", core.InputErrorf("natsServiceArn", "bucket provisioning requires the ECS service ARN with its cluster name")
	}
	taskDef, err := arn.Parse(definition)
	if err != nil || taskDef.Service != "ecs" || taskDef.Partition != ecsService.Partition ||
		taskDef.Region != ecsService.Region || taskDef.AccountID != ecsService.AccountID ||
		!strings.HasPrefix(taskDef.Resource, "task-definition/") {
		return "", core.InputErrorf("natsTaskDefinitionArn", "bucket provisioning requires the NATS task definition ARN in the ECS service's account and region")
	}

	return fmt.Sprintf(`set -euo pipefail
nats_cluster=%s
nats_service=%s
nats_revision=%s
nats_region=%s
nats_deadline=$(( SECONDS + %d ))
nats_ready=false
while (( SECONDS < nats_deadline )); do
  nats_primary=$(aws ecs describe-services --cluster "$nats_cluster" --services "$nats_service" --region "$nats_region" \
    --query "services[0].deployments[?status=='PRIMARY'] | [0].[id,taskDefinition]" --output text)
  read -r nats_deployment nats_definition <<< "$nats_primary"
  if [[ "$nats_definition" == "$nats_revision" ]]; then
    nats_task=$(aws ecs list-tasks --cluster "$nats_cluster" --started-by "$nats_deployment" --region "$nats_region" \
      --query 'taskArns[0]' --output text)
    if [[ -n "$nats_task" && "$nats_task" != None ]]; then
      nats_status=$(aws ecs describe-tasks --cluster "$nats_cluster" --tasks "$nats_task" --region "$nats_region" \
        --query 'tasks[0].[startedBy,lastStatus,desiredStatus,healthStatus]' --output text)
      if [[ "$nats_status" == "$nats_deployment"$'\tRUNNING\tRUNNING\tHEALTHY' ]]; then
        nats_ready=true
        break
      fi
    fi
  fi
  sleep 15
done
if [[ "$nats_ready" != true ]]; then
  echo "NATS service $nats_service did not report a healthy task for $nats_revision before bucket provisioning timed out" >&2
  exit 1
fi
`, core.ShellQuote(parts[1]), core.ShellQuote(service), core.ShellQuote(definition), core.ShellQuote(ecsService.Region),
		int(core.NATSDeploymentWait/time.Second)), nil
}
