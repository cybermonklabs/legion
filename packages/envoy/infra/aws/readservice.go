package aws

import (
	"strconv"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/ghrename"
)

const (
	readServiceType     = "envoy-infra:aws:ReadService"
	readServiceReplicas = 2
	readServicePort     = 8080
	readServiceSettle   = 45
	readServiceStop     = 20
	readServiceCPU      = "1024"

	readServiceLeastOldMail, readServiceMostOldMail = 2, 6
)

// ReadServiceArgs names the hub whose sessions the read service serves, and the cluster and the network it runs in.
type ReadServiceArgs struct {
	Image                   string                  `pulumi:"image"`
	NatsUrls                pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsAudience            string                  `pulumi:"natsAudience"`
	ProgramRecords          string                  `pulumi:"programRecords"`
	GitHubRepositoryRenames string                  `pulumi:"githubRepositoryRenames,optional"`
	SourceCheck             bool                    `pulumi:"sourceCheck,optional"`
	OldMailGib              *int                    `pulumi:"oldMailGib,optional"`
	Replicas                *int                    `pulumi:"replicas,optional"`
	ClusterArn              pulumi.StringInput      `pulumi:"clusterArn"`
	SubnetIds               pulumi.StringArrayInput `pulumi:"subnetIds"`
	SecurityGroupId         pulumi.StringInput      `pulumi:"securityGroupId"`
	Region                  string                  `pulumi:"region,optional"`
	AlarmTopicArn           pulumi.StringInput      `pulumi:"alarmTopicArn,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

// ReadService exposes the service, and the task role that the auth service must know for both of its logins.
type ReadService struct {
	pulumi.ResourceState
	ServiceArn        pulumi.StringOutput `pulumi:"serviceArn"`
	ServiceName       pulumi.StringOutput `pulumi:"serviceName"`
	TaskDefinitionArn pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	TaskRoleArn       pulumi.StringOutput `pulumi:"taskRoleArn"`
	LogGroupName      pulumi.StringOutput `pulumi:"logGroupName"`
	AlarmTopicArn     pulumi.StringOutput `pulumi:"alarmTopicArn"`
}

func (args ReadServiceArgs) service() (hubService, error) {
	replicas := orInt(args.Replicas, readServiceReplicas)
	if replicas < 1 {
		return hubService{}, core.InputErrorf("replicas", "replicas %d must be at least 1", replicas)
	}
	if _, err := ghrename.Parse(args.GitHubRepositoryRenames); err != nil {
		return hubService{}, core.InputErrorf("githubRepositoryRenames", "githubRepositoryRenames: %w", err)
	}
	if err := checkProgramRecords(args.ProgramRecords); err != nil {
		return hubService{}, err
	}
	memory, goMemory := "2048", "768MiB"
	if gib := args.OldMailGib; gib != nil {
		if *gib < readServiceLeastOldMail || *gib > readServiceMostOldMail {
			return hubService{}, core.InputErrorf("oldMailGib", "oldMailGib %d must be between %d and %d", *gib, readServiceLeastOldMail, readServiceMostOldMail)
		}
		memory, goMemory = strconv.Itoa((*gib+2)*1024), strconv.Itoa(*gib+1)+"GiB"
	}
	return hubService{
		what: "The read service", container: "read-service", program: "envoy-catchup",
		image: args.Image, audience: args.NatsAudience, cpu: readServiceCPU, memory: memory,
		tasks: replicas, healthPort: readServicePort, settleSeconds: readServiceSettle, stopSeconds: readServiceStop,
		natsUrls: args.NatsUrls, programRecords: args.ProgramRecords,
		environment: func(natsURLs []string, tokenFile string) ([]core.Object, error) {
			env := []core.Object{
				environment("ENVOY_CATCHUP_NATS_URLS", strings.Join(natsURLs, ",")),
				environment("ENVOY_CATCHUP_NATS_TOKEN_FILE", tokenFile),
				environment("ENVOY_CATCHUP_HEALTH_PORT", strconv.Itoa(readServicePort)),
				environment("ENVOY_CATCHUP_PROGRAM_RECORDS_FILE", programRecordsFile),
				environment("GOMEMLIMIT", goMemory),
			}
			if args.GitHubRepositoryRenames != "" {
				env = append(env, environment("ENVOY_GITHUB_REPOSITORY_RENAMES", args.GitHubRepositoryRenames))
			}
			if args.SourceCheck {
				env = append(env, environment("ENVOY_CATCHUP_SOURCE_CHECK", "true"))
			}
			if args.OldMailGib != nil {
				env = append(env, environment("ENVOY_CATCHUP_OLD_MAIL_GIB", strconv.Itoa(*args.OldMailGib)))
			}
			return env, nil
		},
		clusterArn: args.ClusterArn, securityGroupId: args.SecurityGroupId, subnetIds: args.SubnetIds,
		alarmTopicArn: args.AlarmTopicArn, boundary: args.PermissionsBoundaryArn,
		region: args.Region, iamPath: args.IamPath, namePrefix: args.NamePrefix, baseTags: args.BaseTags, logRetentionDays: args.LogRetentionDays,
	}, nil
}

// NewReadService runs envoy-catchup on Fargate. Both of its logins present the token of its one task role.
func NewReadService(ctx *pulumi.Context, name string, args *ReadServiceArgs, opts ...pulumi.ResourceOption) (*ReadService, error) {
	comp := &ReadService{}
	made, err := newHubService(ctx, readServiceType, name, comp, args, ReadServiceArgs.service, opts)
	if err != nil {
		return nil, err
	}
	comp.ServiceArn, comp.ServiceName, comp.TaskDefinitionArn = made.serviceArn, made.serviceName, made.taskDefinitionArn
	comp.TaskRoleArn, comp.LogGroupName, comp.AlarmTopicArn = made.taskRoleArn, made.logGroupName, made.alarmTopicArn
	return comp, nil
}
