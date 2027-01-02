package aws

import (
	"strconv"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	roleServiceType = "envoy-infra:aws:RoleService"
	roleServicePort = 9040
)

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

func (args RoleServiceArgs) service() (hubService, error) {
	if _, _, err := core.CheckSenderLimit("", args.SenderMessagesPerMinute, args.SenderMessageBurst); err != nil {
		return hubService{}, err
	}
	return hubService{
		what: "The role service", container: "role-service", program: "envoy-role-service",
		image: args.Image, audience: args.NatsAudience, cpu: "256", memory: "512", tasks: 1, healthPort: roleServicePort,
		natsUrls: args.NatsUrls,
		environment: func(natsURLs []string, tokenFile string) ([]core.Object, error) {
			env := []core.Object{
				environment(core.EnvNATSURLs, strings.Join(natsURLs, ",")),
				environment(natsurl.AllowRemoteEnvVar, "1"),
				environment(core.EnvNATSServiceTokenFile, tokenFile),
				environment("ENVOY_ROLE_LISTEN_ADDR", ":"+strconv.Itoa(roleServicePort)),
			}
			if args.SenderMessagesPerMinute != nil {
				env = append(env, environment(bus.SenderMessagesPerMinuteEnvVar, strconv.Itoa(*args.SenderMessagesPerMinute)))
			}
			if args.SenderMessageBurst != nil {
				env = append(env, environment(bus.SenderMessageBurstEnvVar, strconv.Itoa(*args.SenderMessageBurst)))
			}
			return env, nil
		},
		clusterArn: args.ClusterArn, securityGroupId: args.SecurityGroupId, subnetIds: args.SubnetIds,
		alarmTopicArn: args.AlarmTopicArn, boundary: args.PermissionsBoundaryArn,
		region: args.Region, iamPath: args.IamPath, namePrefix: args.NamePrefix, baseTags: args.BaseTags, logRetentionDays: args.LogRetentionDays,
	}, nil
}

// NewRoleService runs envoy-role-service on Fargate. It signs in to the hub's auth service as its task role.
func NewRoleService(ctx *pulumi.Context, name string, args *RoleServiceArgs, opts ...pulumi.ResourceOption) (*RoleService, error) {
	comp := &RoleService{}
	made, err := newHubService(ctx, roleServiceType, name, comp, args, RoleServiceArgs.service, opts)
	if err != nil {
		return nil, err
	}
	comp.ServiceArn, comp.ServiceName, comp.TaskDefinitionArn = made.serviceArn, made.serviceName, made.taskDefinitionArn
	comp.TaskRoleArn, comp.LogGroupName, comp.AlarmTopicArn = made.taskRoleArn, made.logGroupName, made.alarmTopicArn
	return comp, nil
}
