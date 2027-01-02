package aws

import (
	"cmp"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const fanoutType = "envoy-infra:aws:Fanout"

// FanoutArgs names the hub whose log fan-out copies, and the cluster and the network it runs in. Cpu and
// Memory are in the units of an ECS task.
type FanoutArgs struct {
	Image            string                  `pulumi:"image"`
	NatsUrls         pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsAudience     string                  `pulumi:"natsAudience"`
	InstructionsFrom *string                 `pulumi:"instructionsFrom,optional"`
	QuietCopies      *int                    `pulumi:"quietCopies,optional"`
	Replicas         *int                    `pulumi:"replicas,optional"`
	Cpu              string                  `pulumi:"cpu,optional"`
	Memory           string                  `pulumi:"memory,optional"`
	ClusterArn       pulumi.StringInput      `pulumi:"clusterArn"`
	SubnetIds        pulumi.StringArrayInput `pulumi:"subnetIds"`
	SecurityGroupId  pulumi.StringInput      `pulumi:"securityGroupId"`
	Region           string                  `pulumi:"region,optional"`
	AlarmTopicArn    pulumi.StringInput      `pulumi:"alarmTopicArn,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

// Fanout exposes the service, and the task role that the auth service must know for both of its logins.
type Fanout struct {
	pulumi.ResourceState
	ServiceArn        pulumi.StringOutput `pulumi:"serviceArn"`
	ServiceName       pulumi.StringOutput `pulumi:"serviceName"`
	TaskDefinitionArn pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	TaskRoleArn       pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName      pulumi.StringOutput `pulumi:"logGroupName"`
	AlarmTopicArn     pulumi.StringOutput `pulumi:"alarmTopicArn"`
}

func (args FanoutArgs) service() (hubService, error) {
	workload, err := core.FanoutConfig{
		Image: args.Image, Replicas: args.Replicas, InstructionsFrom: args.InstructionsFrom, QuietCopies: args.QuietCopies,
	}.Workload()
	if err != nil {
		return hubService{}, err
	}
	return hubService{
		what: "Fan-out", container: "fanout", program: "envoy-fanout",
		image: args.Image, audience: args.NatsAudience, cpu: cmp.Or(args.Cpu, "2048"), memory: cmp.Or(args.Memory, "8192"),
		tasks: workload.Replicas, healthPort: workload.HealthPort,
		settleSeconds: workload.SettleSeconds, stopSeconds: workload.GraceSeconds,
		natsUrls: args.NatsUrls,
		environment: func(natsURLs []string, tokenFile string) ([]core.Object, error) {
			settings, err := workload.Env(natsURLs, nil, tokenFile)
			return environmentOf(settings), err
		},
		clusterArn: args.ClusterArn, securityGroupId: args.SecurityGroupId, subnetIds: args.SubnetIds,
		alarmTopicArn: args.AlarmTopicArn, boundary: args.PermissionsBoundaryArn,
		region: args.Region, iamPath: args.IamPath, namePrefix: args.NamePrefix, baseTags: args.BaseTags, logRetentionDays: args.LogRetentionDays,
	}, nil
}

// NewFanout runs envoy-fanout on Fargate. Both of its logins present the token of its one task role.
func NewFanout(ctx *pulumi.Context, name string, args *FanoutArgs, opts ...pulumi.ResourceOption) (*Fanout, error) {
	comp := &Fanout{}
	made, err := newHubService(ctx, fanoutType, name, comp, args, FanoutArgs.service, opts)
	if err != nil {
		return nil, err
	}
	comp.ServiceArn, comp.ServiceName, comp.TaskDefinitionArn = made.serviceArn, made.serviceName, made.taskDefinitionArn
	comp.TaskRoleArn, comp.LogGroupName, comp.AlarmTopicArn = made.taskRoleArn, made.logGroupName, made.alarmTopicArn
	return comp, nil
}
