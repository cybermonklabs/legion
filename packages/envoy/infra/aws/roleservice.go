package aws

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	roleServiceType      = "envoy-infra:aws:RoleService"
	roleServiceContainer = "role-service"
	roleServiceToken     = "role-service-nats-token"
	roleServiceTokenDir  = "/var/run/secrets/envoy-nats"
	roleServiceTaskRole  = "-task-role"
	roleServiceExecution = "-execution-role"
	roleServicePort      = "9040"
)

const roleServiceHealth = `u=http://127.0.0.1:` + roleServicePort + `; if [ -e /tmp/has-served ]; then curl -sf "$u/healthz"; else curl -sf "$u/readyz" && touch /tmp/has-served; fi || exit 1`

var ecsFamily = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// RoleServiceArgs names the hub that the role service signs in to, and the cluster and the network it runs in.
type RoleServiceArgs struct {
	Image           string                  `pulumi:"image"`
	NatsUrls        pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsAudience    string                  `pulumi:"natsAudience"`
	ClusterArn      pulumi.StringInput      `pulumi:"clusterArn"`
	SubnetIds       pulumi.StringArrayInput `pulumi:"subnetIds"`
	SecurityGroupId pulumi.StringInput      `pulumi:"securityGroupId"`
	Region          string                  `pulumi:"region,optional"`
	AlarmTopicArn   pulumi.StringInput      `pulumi:"alarmTopicArn,optional"`

	SenderMessagesPerMinute *int `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int `pulumi:"senderMessageBurst,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

// RoleService exposes the service, and the task role that the auth service must know.
type RoleService struct {
	pulumi.ResourceState
	ServiceArn        pulumi.StringOutput `pulumi:"serviceArn"`
	ServiceName       pulumi.StringOutput `pulumi:"serviceName"`
	TaskDefinitionArn pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	TaskRoleArn       pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName      pulumi.StringOutput `pulumi:"logGroupName"`
	AlarmTopicArn     pulumi.StringOutput `pulumi:"alarmTopicArn"`
}

func (args *RoleServiceArgs) validate(name string) error {
	if err := seededPlainInput(*args); err != nil {
		return err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return core.InputErrorf("image", "image must be pinned by digest, in the form <repository>@sha256:<64 hex>")
	}
	if err := checkListenerAudience("natsAudience", args.NatsAudience); err != nil {
		return err
	}
	for _, input := range []struct {
		name string
		set  bool
	}{
		{"natsUrls", args.NatsUrls != nil}, {"clusterArn", args.ClusterArn != nil},
		{"subnetIds", args.SubnetIds != nil}, {"securityGroupId", args.SecurityGroupId != nil},
	} {
		if !input.set {
			return core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return err
	}
	if longest := args.NamePrefix + name + roleServiceExecution; len(longest) > iamRoleNameMax {
		return core.InputErrorf("namePrefix", "the role name %q is longer than the %d characters that IAM takes: shorten namePrefix or the component's name", longest, iamRoleNameMax)
	}
	if family := args.NamePrefix + name; !ecsFamily.MatchString(family) {
		return core.InputErrorf("namePrefix", "namePrefix and the component's name give %q, which ECS does not take as the name of a task: use letters, digits, - and _ alone", family)
	}
	if _, _, err := core.CheckSenderLimit("", args.SenderMessagesPerMinute, args.SenderMessageBurst); err != nil {
		return err
	}
	return refuseServiceTag(args.BaseTags)
}

// NewRoleService runs envoy-role-service on Fargate. It signs in to the hub's auth service as its task role.
func NewRoleService(ctx *pulumi.Context, name string, args *RoleServiceArgs, opts ...pulumi.ResourceOption) (*RoleService, error) {
	if err := refuseSeededName(roleServiceType, name); err != nil {
		return nil, err
	}
	if err := args.validate(name); err != nil {
		return nil, fmt.Errorf("%s %s: %w", roleServiceType, name, err)
	}
	if err := providers.Require(ctx.Context(), roleServiceType, "aws", opts...); err != nil {
		return nil, err
	}
	checked := *args
	refuseSeedInputs(&checked, roleServiceType+" "+name)
	args = &checked

	comp := &RoleService{}
	if err := ctx.RegisterComponentResource(roleServiceType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, false)
	tags, physical := serviceTags(args.BaseTags, name), args.NamePrefix+name

	role := func(suffix string) (*iam.Role, error) {
		return newNamedRole(ctx, name+suffix, namedRole{
			physical: physical + suffix, path: args.IamPath, service: "ecs-tasks.amazonaws.com", tags: tags, boundary: args.PermissionsBoundaryArn,
		}, child)
	}
	execution, err := role(roleServiceExecution)
	if err != nil {
		return nil, err
	}
	attachment, err := attachTaskExecutionPolicy(ctx, name+"-execution-policy", execution, child)
	if err != nil {
		return nil, err
	}
	taskRole, err := role(roleServiceTaskRole)
	if err != nil {
		return nil, err
	}
	mint, err := newInlinePolicy(ctx, name+"-task-mint-role-tokens", taskRole.Name, pulumi.String(awsRoleTokenPolicy(args.NatsAudience)), child)
	if err != nil {
		return nil, err
	}
	logs, err := newLogGroup(ctx, name+"-log-group", "/ecs/"+physical, orInt(args.LogRetentionDays, defaultLogRetentionDays), tags, child)
	if err != nil {
		return nil, err
	}

	taskArgs := fargateTask{
		family: physical, cpu: "256", memory: "512", executionRoleArn: execution.Arn, taskRoleArn: taskRole.Arn, tags: tags,
		containerDefinitions: pulumi.All(args.NatsUrls.ToStringArrayOutput(), logs.Name, resolveRegion(ctx, args.Region, pulumi.Parent(comp))).
			ApplyT(func(v []any) (string, error) {
				return roleServiceDefinitions(args, v[0].([]string), v[1].(string), v[2].(string))
			}).(pulumi.StringOutput),
	}.args()
	taskArgs.Volumes = scratchVolumes(roleServiceToken)
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs, withOpts(child, pulumi.DependsOn([]pulumi.Resource{attachment, mint}))...)
	if err != nil {
		return nil, err
	}
	service, err := ecs.NewService(ctx, name+"-service", &ecs.ServiceArgs{
		Cluster: args.ClusterArn, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(1), LaunchType: pulumi.String("FARGATE"),
		AvailabilityZoneRebalancing: pulumi.String("DISABLED"),
		DeploymentMaximumPercent:    pulumi.Int(200), DeploymentMinimumHealthyPercent: pulumi.Int(100),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		WaitForSteadyState:       pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: args.SubnetIds, SecurityGroups: pulumi.StringArray{args.SecurityGroupId}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: tags,
	}, withOpts(child, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
	if err != nil {
		return nil, err
	}

	topic, err := resolveAlarmTopic(ctx, args.AlarmTopicArn, alarmTopicSettings{name: name, tags: tags}, child)
	if err != nil {
		return nil, err
	}
	alarm := noRunningTaskAlarm(physical+"-no-running-task", logs.Name.ApplyT(func(group string) *string {
		description := runningTaskAlarmDescription("The role service", group, false)
		return &description
	}).(pulumi.StringPtrOutput), args.ClusterArn.ToStringOutput(), service.Name)
	alarm.AlarmActions, alarm.OkActions, alarm.Tags = pulumi.Array{topic}, pulumi.Array{topic}, tags
	if _, err := cloudwatch.NewMetricAlarm(ctx, name+"-no-running-task", alarm, child...); err != nil {
		return nil, err
	}

	comp.ServiceArn, comp.ServiceName, comp.TaskDefinitionArn = service.ID().ToStringOutput(), service.Name, task.Arn
	comp.TaskRoleArn, comp.LogGroupName, comp.AlarmTopicArn = taskRole.Arn, logs.Name, topic
	return comp, nil
}

func roleServiceDefinitions(args *RoleServiceArgs, urls []string, logGroup, region string) (string, error) {
	if len(urls) == 0 {
		return "", core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if err := core.CheckTokenURLs("natsUrls", urls); err != nil {
		return "", err
	}
	env := []core.Object{
		environment(core.EnvNATSURLs, strings.Join(urls, ",")),
		environment("ENVOY_ALLOW_REMOTE_NATS", "1"),
		environment(core.EnvNATSServiceTokenFile, roleServiceTokenDir+"/token"),
		environment("ENVOY_ROLE_LISTEN_ADDR", ":"+roleServicePort),
	}
	if args.SenderMessagesPerMinute != nil {
		env = append(env, environment(bus.SenderMessagesPerMinuteEnvVar, strconv.Itoa(*args.SenderMessagesPerMinute)))
	}
	if args.SenderMessageBurst != nil {
		env = append(env, environment(bus.SenderMessageBurstEnvVar, strconv.Itoa(*args.SenderMessageBurst)))
	}
	service := core.Object{
		{Key: "name", Value: roleServiceContainer},
		{Key: "image", Value: args.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-role-service"}},
		{Key: "environment", Value: env},
		{Key: "mountPoints", Value: []core.Object{mountAt(roleServiceToken, roleServiceTokenDir, true)}},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", roleServiceHealth}},
			{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 300},
		}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, roleServiceContainer)},
	}
	writer := awsRoleTokenWriter(args.Image, region, logGroup, roleServiceToken, roleServiceTokenDir, args.NatsAudience, true)
	return core.PyJSON([]core.Object{service, writer}, core.PyJSONOptions{EnsureASCII: true}), nil
}
