package aws

import (
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/appautoscaling"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

func (b *dispatchBuild) newAppService(part string, role *DispatchServiceRole, logs *cloudwatch.LogGroup,
	volumes ecs.TaskDefinitionVolumeArray, taskWaits, serviceWaits []pulumi.Resource, rule *lb.ListenerRule,
) (*ecs.Service, error) {
	s := b.s
	primary := part == ""
	logical := func(resource string) string { return s.logical(part + resource) }
	tagSuffix := strings.TrimSuffix("-"+part, "-")
	task, err := b.fargateDefinition(part+"task", fargateTask{
		family: s.physical(strings.TrimSuffix(part, "-")), cpu: strconv.Itoa(role.CPU), memory: strconv.Itoa(role.Memory),
		executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.roles.task.Arn,
		containerDefinitions: b.containerDefinitions(logs, role.Environment, primary, false), tags: b.tags(tagSuffix),
	}, volumes, taskWaits, b.keptPolicies())
	if err != nil {
		return nil, err
	}
	groups := pulumi.StringArray{b.taskGroup}
	if b.mergeWindow != nil {
		groups = append(groups, b.mergeWindow.clientGroup)
	}
	args := &ecs.ServiceArgs{
		Cluster: b.cluster, TaskDefinition: task.Arn,
		DesiredCount:                    pulumi.Int(role.DesiredCount),
		DeploymentMinimumHealthyPercent: pulumi.Int(role.DeploymentMinimumHealthyPercent),
		DeploymentMaximumPercent:        pulumi.Int(role.DeploymentMaximumPercent),
		LaunchType:                      pulumi.String("FARGATE"),
		EnableExecuteCommand:            pulumi.Bool(b.args.EcsExec),
		WaitForSteadyState:              pulumi.Bool(true),
		HealthCheckGracePeriodSeconds:   pulumi.Int(core.DispatchStartupBudgetSeconds + dispatchProbeRecoverySeconds),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{
			Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true),
		},
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: groups, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: b.tags(tagSuffix),
	}
	if rule != nil {
		args.LoadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: b.targetGroup.arn, ContainerName: pulumi.String(s.name), ContainerPort: pulumi.Int(dispatchPort),
		}}
		serviceWaits = append(serviceWaits, rule)
	}
	if primary && b.args.Tailnet != nil {
		args.AvailabilityZoneRebalancing = pulumi.String("DISABLED")
	}
	opts := []pulumi.ResourceOption{pulumi.DependsOn(serviceWaits), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "45m", Update: "45m"})}
	if role.Autoscaler != nil || len(b.args.Roles) == 0 {
		opts = append(opts, pulumi.IgnoreChanges([]string{"desiredCount"}))
	}
	service, err := ecs.NewService(b.ctx, logical("service"), args, withOpts(b.child, opts...)...)
	if err != nil {
		return nil, err
	}
	if role.Autoscaler != nil {
		if err := b.newAppAutoscaler(part, service, role.Autoscaler); err != nil {
			return nil, err
		}
	}
	if primary {
		start := pulumi.All(b.cluster, service.Name, b.region).ApplyT(func(v []any) string {
			return startIfStoppedScript(v[0].(string), v[1].(string), v[2].(string), []string{s.physical("restore"), s.physical("backup")}, role.DesiredCount)
		}).(pulumi.StringOutput)
		if _, err := local.NewCommand(b.ctx, logical("start-if-stopped"), &local.CommandArgs{
			Create: start, Update: start, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}), Triggers: pulumi.Array{task.Arn},
		}, b.child...); err != nil {
			return nil, err
		}
	}
	roll := pulumi.All(b.cluster, service.Name, b.region, b.credentialsVersion.VersionId).ApplyT(func(v []any) string {
		return rollOnNewLoginScript(v[0].(string), v[1].(string), v[2].(string), v[3].(string))
	}).(pulumi.StringOutput)
	if _, err := local.NewCommand(b.ctx, logical("roll-on-new-login"), &local.CommandArgs{
		Create: pulumi.String("true"), Update: roll, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}),
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{service, b.bootstrap}))...); err != nil {
		return nil, err
	}
	return service, nil
}

func (b *dispatchBuild) newAppAutoscaler(part string, service *ecs.Service, settings *DispatchAutoscalerArgs) error {
	const namespace = "ecs"
	const dimension = "ecs:service:DesiredCount"
	cluster := b.cluster.ApplyT(func(arn string) string {
		return arn[strings.LastIndexByte(arn, '/')+1:]
	}).(pulumi.StringOutput)
	resource := pulumi.Sprintf("service/%s/%s", cluster, service.Name)
	target, err := appautoscaling.NewTarget(b.ctx, b.s.logical(part+"scaling-target"), &appautoscaling.TargetArgs{
		ServiceNamespace: pulumi.String(namespace), ScalableDimension: pulumi.String(dimension), ResourceId: resource,
		MinCapacity: pulumi.Int(settings.MinReplicas), MaxCapacity: pulumi.Int(settings.MaxReplicas),
	}, b.child...)
	if err != nil {
		return err
	}
	_, err = appautoscaling.NewPolicy(b.ctx, b.s.logical(part+"cpu-scaling"), &appautoscaling.PolicyArgs{
		ServiceNamespace: target.ServiceNamespace, ScalableDimension: target.ScalableDimension, ResourceId: target.ResourceId,
		PolicyType: pulumi.String("TargetTrackingScaling"),
		TargetTrackingScalingPolicyConfiguration: appautoscaling.PolicyTargetTrackingScalingPolicyConfigurationArgs{
			TargetValue: pulumi.Float64(float64(settings.TargetCpuUtilization)),
			PredefinedMetricSpecification: appautoscaling.PolicyTargetTrackingScalingPolicyConfigurationPredefinedMetricSpecificationArgs{
				PredefinedMetricType: pulumi.String("ECSServiceAverageCPUUtilization"),
			},
		},
	}, b.child...)
	return err
}
