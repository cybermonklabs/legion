package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const webhookListenerType = "envoy-infra:aws:WebhookListener"

type WebhookListenerArgs struct {
	MachineID string                  `pulumi:"machineId"`
	NatsUrls  pulumi.StringArrayInput `pulumi:"natsUrls"`
	Image     string                  `pulumi:"image"`
	Region    string                  `pulumi:"region,optional"`

	ApiTokenSecretArn       pulumi.StringInput    `pulumi:"apiTokenSecretArn,optional"`
	ApiTokenSecretVersionId pulumi.StringInput    `pulumi:"apiTokenSecretVersionId,optional"`
	SeedSecretArn           pulumi.StringPtrInput `pulumi:"seedSecretArn,optional"`
	BucketsSeedSecretArn    pulumi.StringPtrInput `pulumi:"bucketsSeedSecretArn,optional"`
	BucketsTaskRoleArn      pulumi.StringInput    `pulumi:"bucketsTaskRoleArn,optional"`
	NatsAudience            string                `pulumi:"natsAudience,optional"`
	AgentSecretsUrl         string                `pulumi:"agentSecretsUrl,optional"`
	AgentSecretsAwsAudience string                `pulumi:"agentSecretsAwsAudience,optional"`
	PublicUrl               string                `pulumi:"publicUrl,optional"`
	ProofOrigins            []string              `pulumi:"proofOrigins,optional"`
	Webhooks                []string              `pulumi:"webhooks"`
	GitHubWebhookSecretArn  pulumi.StringPtrInput `pulumi:"githubWebhookSecretArn,optional"`
	SlackSigningSecretArn   pulumi.StringPtrInput `pulumi:"slackSigningSecretArn,optional"`
	ReviewerAppId           *string               `pulumi:"reviewerAppId,optional"`
	VerdictAppId            *string               `pulumi:"verdictAppId,optional"`
	MergeWindowAppId        *string               `pulumi:"mergeWindowAppId,optional"`
	MergeBotAppId           *string               `pulumi:"mergeBotAppId,optional"`
	WebhookBodyBudget       *int                  `pulumi:"webhookBodyBudget,optional"`
	GitHubRepositoryRenames string                `pulumi:"githubRepositoryRenames,optional"`
	CILane                  bool                  `pulumi:"ciLane,optional"`
	CIVerify                bool                  `pulumi:"ciVerify,optional"`
	GitHubCICopies          bool                  `pulumi:"githubCICopies,optional"`
	GitHubBodies            bool                  `pulumi:"githubBodies,optional"`
	GitHubRepositoryCache   bool                  `pulumi:"githubRepositoryCache,optional"`
	GitHubMergeStateForm    bool                  `pulumi:"githubMergeStateForm,optional"`

	ClusterArn             pulumi.StringInput   `pulumi:"clusterArn,optional"`
	ExecutionRoleArn       pulumi.StringInput   `pulumi:"executionRoleArn,optional"`
	ExecutionRoleName      pulumi.StringInput   `pulumi:"executionRoleName,optional"`
	TaskRoleArn            pulumi.StringInput   `pulumi:"taskRoleArn,optional"`
	PermissionsBoundaryArn pulumi.StringInput   `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string               `pulumi:"iamPath,optional"`
	NamePrefix             string               `pulumi:"namePrefix,optional"`
	VpcId                  pulumi.StringInput   `pulumi:"vpcId,optional"`
	SubnetIds              []pulumi.StringInput `pulumi:"subnetIds,optional"`
	SecurityGroupId        pulumi.StringInput   `pulumi:"securityGroupId,optional"`
	Clients                []TaskClientArgs     `pulumi:"clients,optional"`
	IngressCidrBlocks      []string             `pulumi:"ingressCidrBlocks,optional"`
	IngressFromVpcCidr     bool                 `pulumi:"ingressFromVpcCidr,optional"`
	TargetGroupArn         pulumi.StringInput   `pulumi:"targetGroupArn,optional"`

	CloudMapNamespaceId        pulumi.StringInput `pulumi:"cloudMapNamespaceId,optional"`
	CloudMapNamespaceName      pulumi.StringInput `pulumi:"cloudMapNamespaceName,optional"`
	CloudMapServiceName        string             `pulumi:"cloudMapServiceName,optional"`
	CloudMapServiceLogicalName string             `pulumi:"cloudMapServiceLogicalName,optional"`

	Family           string `pulumi:"family,optional"`
	LogGroupName     string `pulumi:"logGroupName,optional"`
	LogRetentionDays *int   `pulumi:"logRetentionDays,optional"`
	Cpu              string `pulumi:"cpu,optional"`
	Memory           string `pulumi:"memory,optional"`
	PlatformVersion  string `pulumi:"platformVersion,optional"`
	EcsExec          bool   `pulumi:"ecsExec,optional"`

	ListenHost               string   `pulumi:"listenHost,optional"`
	NatsReplicas             *int     `pulumi:"natsReplicas,optional"`
	AllowedHosts             []string `pulumi:"allowedHosts,optional"`
	Socks5Proxy              string   `pulumi:"socks5Proxy,optional"`
	StreamMaxBytes           *int     `pulumi:"streamMaxBytes,optional"`
	NotificationsRetention   string   `pulumi:"notificationsRetention,optional"`
	NotificationsAllowMsgTtl bool     `pulumi:"notificationsAllowMsgTtl,optional"`
	StreamsOperatorMade      bool     `pulumi:"streamsOperatorMade,optional"`
	ConsumerNames            string   `pulumi:"consumerNames,optional"`
	MentionTrigger           *string  `pulumi:"mentionTrigger,optional"`
	SenderMessagesPerMinute  *int     `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst       *int     `pulumi:"senderMessageBurst,optional"`

	OidcIssuer        string                  `pulumi:"oidcIssuer,optional"`
	OidcAudience      string                  `pulumi:"oidcAudience,optional"`
	OidcAccounts      []string                `pulumi:"oidcAccounts,optional"`
	AwsOidcIssuer     pulumi.StringInput      `pulumi:"awsOidcIssuer,optional"`
	AwsOidcAudience   string                  `pulumi:"awsOidcAudience,optional"`
	AwsOidcRoles      pulumi.StringArrayInput `pulumi:"awsOidcRoles,optional"`
	DispatchPrincipal pulumi.StringInput      `pulumi:"dispatchPrincipal,optional"`

	AlarmTopicArn        pulumi.StringInput `pulumi:"alarmTopicArn,optional"`
	AlarmTopicEncryption string             `pulumi:"alarmTopicEncryption,optional"`
	Administrators       []string           `pulumi:"administrators,optional"`
	BaseTags             map[string]string  `pulumi:"baseTags,optional"`

	MetricNamespace       string             `pulumi:"metricNamespace,optional"`
	NatsServiceArn        pulumi.StringInput `pulumi:"natsServiceArn,optional"`
	NatsTaskDefinitionArn pulumi.StringInput `pulumi:"natsTaskDefinitionArn,optional"`
	Adopt                 bool               `pulumi:"adopt,optional"`
}

type WebhookListener struct {
	pulumi.ResourceState
	ServiceArn            pulumi.StringOutput      `pulumi:"serviceArn"`
	ServiceName           pulumi.StringOutput      `pulumi:"serviceName"`
	LogGroupName          pulumi.StringOutput      `pulumi:"logGroupName"`
	TaskDefinitionArn     pulumi.StringOutput      `pulumi:"taskDefinitionArn"`
	InternalUrl           pulumi.StringOutput      `pulumi:"internalUrl"`
	VpcId                 pulumi.StringOutput      `pulumi:"vpcId"`
	SubnetIds             pulumi.StringArrayOutput `pulumi:"subnetIds"`
	SecurityGroupId       pulumi.StringOutput      `pulumi:"securityGroupId"`
	ClusterArn            pulumi.StringOutput      `pulumi:"clusterArn"`
	CloudMapNamespaceId   pulumi.StringOutput      `pulumi:"cloudMapNamespaceId"`
	CloudMapNamespaceName pulumi.StringOutput      `pulumi:"cloudMapNamespaceName"`
	ExecutionRoleArn      pulumi.StringOutput      `pulumi:"executionRoleArn"`
	TaskRoleArn           pulumi.StringOutput      `pulumi:"taskRoleArn"`
	ApiTokenSecretArn     pulumi.StringOutput      `pulumi:"apiTokenSecretArn"`
	AlarmTopicArn         pulumi.StringOutput      `pulumi:"alarmTopicArn"`
}

func NewWebhookListener(ctx *pulumi.Context, name string, args *WebhookListenerArgs, opts ...pulumi.ResourceOption) (*WebhookListener, error) {
	if err := refuseSeededName(webhookListenerType, name); err != nil {
		return nil, err
	}
	s, err := args.resolve(name)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", webhookListenerType, name, err)
	}
	if err := providers.Require(ctx.Context(), webhookListenerType, "aws", opts...); err != nil {
		return nil, err
	}
	if args.BucketsTaskRoleArn != nil {
		if err := providers.Require(ctx.Context(), webhookListenerType, "command", opts...); err != nil {
			return nil, err
		}
	}
	if args.ApiTokenSecretArn == nil {
		if err := providers.Require(ctx.Context(), webhookListenerType, "random", opts...); err != nil {
			return nil, err
		}
	}
	checked := *args
	refuseSeedInputs(&checked, webhookListenerType+" "+name)
	args = &checked

	comp := &WebhookListener{}
	if err := ctx.RegisterComponentResource(webhookListenerType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, args.Adopt)
	invoke := pulumi.Parent(comp)
	roles := roleSettings{boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix}
	tags := serviceTags(args.BaseTags, name)
	given := func(field string, in pulumi.StringPtrInput) pulumi.StringOutput {
		return in.ToStringPtrOutput().ApplyT(func(v *string) (string, error) {
			if v == nil || *v == "" {
				return "", fmt.Errorf("%s %s: %s resolved to no value", webhookListenerType, name, field)
			}
			return *v, nil
		}).(pulumi.StringOutput)
	}

	network, err := resolveTaskNetwork(ctx, name, args.VpcId, args.SubnetIds, tags, child, invoke)
	if err != nil {
		return nil, err
	}
	var taskGroup pulumi.StringOutput
	var groupRules []pulumi.Resource
	if args.SecurityGroupId != nil {
		taskGroup = args.SecurityGroupId.ToStringOutput()
	} else {
		taskGroup, groupRules, err = newTaskSecurityGroup(ctx, name, "The listener task of "+name, network.vpcId, taskIngress{
			ports: []int{rendering.ListenerPort}, vpcCidr: network.ingressVpcCidr(ctx, invoke, args.IngressFromVpcCidr),
			cidrBlocks: args.IngressCidrBlocks, clients: args.Clients,
		}, tags, child)
		if err != nil {
			return nil, err
		}
	}

	logGroup, err := newLogGroup(ctx, name+"-log-group", s.logGroupName, s.logRetentionDays, tags, child)
	if err != nil {
		return nil, err
	}

	ns, err := resolveNamespace(ctx, name, args.CloudMapNamespaceId, args.CloudMapNamespaceName, network.vpcId, tags, child)
	if err != nil {
		return nil, err
	}
	cloudMap, err := servicediscovery.NewService(ctx, s.cloudMapLogicalName, &servicediscovery.ServiceArgs{
		Name:        pulumi.String(s.cloudMapServiceName),
		NamespaceId: ns.id,
		DnsConfig: servicediscovery.ServiceDnsConfigArgs{
			NamespaceId:   ns.id,
			RoutingPolicy: pulumi.String("MULTIVALUE"),
			DnsRecords: servicediscovery.ServiceDnsConfigDnsRecordArray{
				servicediscovery.ServiceDnsConfigDnsRecordArgs{Type: pulumi.String("A"), Ttl: pulumi.Int(10)},
			},
		},
		Tags: tags,
	}, child...)
	if err != nil {
		return nil, err
	}

	var tokenArn, tokenVersion pulumi.StringOutput
	if args.ApiTokenSecretArn != nil {
		tokenArn, tokenVersion = args.ApiTokenSecretArn.ToStringOutput(), args.ApiTokenSecretVersionId.ToStringOutput()
	} else {
		token, err := newAPIToken(ctx, name, tags, child)
		if err != nil {
			return nil, err
		}
		tokenArn, tokenVersion = token.secretArn, token.versionId
	}

	var policies []pulumi.Resource
	var executionRole, executionRoleName pulumi.StringOutput
	if args.ExecutionRoleArn != nil {
		executionRole, executionRoleName = args.ExecutionRoleArn.ToStringOutput(), args.ExecutionRoleName.ToStringOutput()
	} else {
		role, waits, err := newTaskRole(ctx, name+"-execution-role", roles, []string{ecsTaskExecutionPolicy}, tags, child)
		if err != nil {
			return nil, err
		}
		executionRole, executionRoleName, policies = role.Arn, role.Name, append(policies, waits...)
	}
	readPolicy := func(suffix string, arn pulumi.StringOutput) error {
		policy, err := newInlinePolicy(ctx, name+suffix, executionRoleName,
			arn.ApplyT(rendering.SecretReadPolicy).(pulumi.StringOutput), child)
		if err != nil {
			return err
		}
		policies = append(policies, policy)
		return nil
	}
	if err := readPolicy("-execution-api-token-read", tokenArn); err != nil {
		return nil, err
	}
	seedArn := pulumi.String("").ToStringOutput()
	if args.SeedSecretArn != nil {
		seedArn = given("seedSecretArn", args.SeedSecretArn)
		if err := readPolicy("-execution-nats-nkey-seed-read", seedArn); err != nil {
			return nil, err
		}
	}

	arns, webhookArns := args.webhookSecretArns(), pulumi.StringMap{}
	for _, w := range rendering.Webhooks {
		if slices.Contains(args.Webhooks, w.Name) {
			arn := given(w.SecretInput, arns[w.Name])
			webhookArns[w.Name] = arn
			if args.ExecutionRoleArn == nil {
				if err := readPolicy("-execution-"+webhookReadSuffix[w.Name]+"-read", arn); err != nil {
					return nil, err
				}
			}
		}
	}

	tokens := args.roleTokens()

	var taskRole pulumi.StringOutput
	if args.TaskRoleArn != nil {
		taskRole = args.TaskRoleArn.ToStringOutput()
	} else {
		role, waits, err := newTaskRole(ctx, name+"-task-role", roles, nil, tags, child)
		if err != nil {
			return nil, err
		}
		taskRole, policies = role.Arn, append(policies, waits...)
		if args.EcsExec {
			exec, err := newInlinePolicy(ctx, name+"-task-ecs-exec", role.Name, pulumi.String(ecsExecPolicy), child)
			if err != nil {
				return nil, err
			}
			policies = append(policies, exec)
		}
		if len(tokens) > 0 {
			audiences := make([]string, 0, len(tokens))
			for _, token := range tokens {
				audiences = append(audiences, token.audience)
			}
			policy, err := newInlinePolicy(ctx, name+"-task-mint-role-tokens", role.Name,
				pulumi.String(awsRoleTokenPolicy(audiences...)), child)
			if err != nil {
				return nil, err
			}
			policies = append(policies, policy)
		}
	}

	region := resolveRegion(ctx, args.Region, invoke)
	definitions := pulumi.All(
		args.NatsUrls.ToStringArrayOutput(),
		logGroup.Name,
		tokenArn,
		webhookArns.ToStringMapOutput(),
		seedArn,
		region,
		cmp.Or[pulumi.StringInput](args.AwsOidcIssuer, pulumi.String("")).ToStringOutput(),
		cmp.Or[pulumi.StringArrayInput](args.AwsOidcRoles, pulumi.StringArray{}).ToStringArrayOutput(),
		cmp.Or[pulumi.StringInput](args.DispatchPrincipal, pulumi.String("")).ToStringOutput(),
	).ApplyT(func(v []any) (string, error) {
		natsUrls, logGroupName, tokenArn, webhookSecretArns, seed, region := v[0].([]string), v[1].(string), v[2].(string),
			v[3].(map[string]string), v[4].(string), v[5].(string)
		env := args.environment(natsUrls)
		env.AwsOidcIssuer, env.AwsOidcAudience = v[6].(string), args.AwsOidcAudience
		env.AwsOidcRoles, env.DispatchPrincipal = v[7].([]string), v[8].(string)
		c := rendering.ListenerContainer{
			Image:             args.Image,
			Env:               env,
			WebhookSecretArns: webhookSecretArns,
			ApiTokenSecretArn: tokenArn,
			LogGroup:          logGroupName,
			Region:            region,
			EcsExec:           args.EcsExec,
		}
		if args.SeedSecretArn != nil {
			c.SeedSecretArn = &seed
		}
		for _, token := range tokens {
			c.Sidecars = append(c.Sidecars, token.sidecar(c.Image, c.Region, c.LogGroup))
			c.MountPoints = append(c.MountPoints, mountAt(token.name, token.dir, true))
		}
		definitions, err := rendering.ListenerContainerDefinitions(c)
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", webhookListenerType, name, err)
		}
		return definitions, nil
	}).(pulumi.StringOutput)
	taskArgs := fargateTask{
		family: s.family, cpu: s.cpu, memory: s.memory,
		executionRoleArn: executionRole, taskRoleArn: taskRole,
		containerDefinitions: definitions, tags: tags,
	}.args()
	if len(tokens) > 0 {
		volumes := make(ecs.TaskDefinitionVolumeArray, 0, len(tokens))
		for _, token := range tokens {
			volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(token.name)})
		}
		taskArgs.Volumes = volumes
	}
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs,
		append(slices.Clip(child), pulumi.DependsOn(policies), dependsOnInput(tokenVersion))...)
	if err != nil {
		return nil, err
	}

	cluster, err := resolveCluster(ctx, name, args.ClusterArn, tags, child)
	if err != nil {
		return nil, err
	}

	serviceArgs := &ecs.ServiceArgs{
		Cluster:                         cluster,
		TaskDefinition:                  task.Arn,
		DesiredCount:                    pulumi.Int(1),
		LaunchType:                      pulumi.String("FARGATE"),
		AvailabilityZoneRebalancing:     pulumi.String("DISABLED"),
		DeploymentMaximumPercent:        pulumi.Int(200),
		DeploymentMinimumHealthyPercent: pulumi.Int(100),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{
			Enable:   pulumi.Bool(true),
			Rollback: pulumi.Bool(true),
		},
		WaitForSteadyState:   pulumi.Bool(true),
		EnableExecuteCommand: pulumi.Bool(args.EcsExec),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets:        pulumi.StringArray(network.subnets),
			SecurityGroups: pulumi.StringArray{taskGroup},
			AssignPublicIp: pulumi.Bool(false),
		},
		ServiceRegistries: ecs.ServiceServiceRegistriesArgs{RegistryArn: cloudMap.Arn},
		Tags:              tags,
	}
	if args.TargetGroupArn != nil {
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(rendering.ListenerStartPeriod)
		serviceArgs.LoadBalancers = ecs.ServiceLoadBalancerArray{
			ecs.ServiceLoadBalancerArgs{
				TargetGroupArn: args.TargetGroupArn,
				ContainerName:  pulumi.String(rendering.ListenerContainerName),
				ContainerPort:  pulumi.Int(rendering.ListenerPort),
			},
		}
	}
	if args.PlatformVersion != "" {
		serviceArgs.PlatformVersion = pulumi.String(args.PlatformVersion)
	}
	serviceOpts := append(slices.Clip(child), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))
	if waits := append(slices.Clip(network.egress()), groupRules...); len(waits) > 0 {
		serviceOpts = append(serviceOpts, pulumi.DependsOn(waits))
	}
	if args.NatsServiceArn != nil {
		serviceOpts = append(serviceOpts, dependsOnInput(args.NatsServiceArn))
	}
	if args.BucketsTaskRoleArn != nil {
		place := onceTaskPlace{
			cluster: cluster, securityGroup: taskGroup, region: region,
			subnets: pulumi.StringArray(network.subnets).ToStringArrayOutput(),
			waits:   append(slices.Clip(network.egress()), groupRules...),
		}
		job, err := newListenerBucketProvisioning(ctx, name, s.family, args, place, logGroup, executionRole,
			tags, slices.Clip(policies), child...)
		if err != nil {
			return nil, err
		}
		serviceOpts = append(serviceOpts, pulumi.DependsOn([]pulumi.Resource{job}))
	}
	service, err := ecs.NewService(ctx, name+"-service", serviceArgs, serviceOpts...)
	if err != nil {
		return nil, err
	}

	topic := alarmTopicSettings{name: name, tags: tags}
	if s.encryptAlarmTopic {
		caller := awssdk.GetCallerIdentityOutput(ctx, awssdk.GetCallerIdentityOutputArgs{}, invoke)
		topic.key = &alarmTopicKey{ids: callerIDs(caller, region, args.Administrators), protect: true}
	}
	alarmTopic, err := resolveAlarmTopic(ctx, args.AlarmTopicArn, topic, child)
	if err != nil {
		return nil, err
	}
	for _, signal := range rendering.ListenerLogSignals {
		for _, filter := range signal.MetricFilters(name, s.metricNamespace) {
			if err := newMetricFilter(ctx, filter, logGroup.Name, child); err != nil {
				return nil, err
			}
		}
		if _, err := cloudwatch.NewMetricAlarm(ctx, signal.AlarmName(name), &cloudwatch.MetricAlarmArgs{
			AlarmDescription:   pulumi.String(signal.Description(s.logGroupName)),
			Namespace:          pulumi.String(s.metricNamespace),
			MetricName:         pulumi.String(signal.MetricName()),
			Statistic:          pulumi.String("Sum"),
			Period:             pulumi.Int(core.ListenerLogAlarmWindow / time.Second),
			EvaluationPeriods:  pulumi.Int(1),
			Threshold:          pulumi.Float64(core.ListenerLogAlarmOccurrences),
			ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"),
			TreatMissingData:   pulumi.String("notBreaching"),
			AlarmActions:       pulumi.Array{alarmTopic},
			OkActions:          pulumi.Array{alarmTopic},
			Tags:               tags,
		}, child...); err != nil {
			return nil, err
		}
	}

	comp.ServiceArn = service.ID().ToStringOutput()
	comp.ServiceName = service.Name
	comp.LogGroupName = logGroup.Name
	comp.TaskDefinitionArn = task.Arn
	comp.InternalUrl = pulumi.Sprintf("http://%s.%s:%d", cloudMap.Name, ns.name, rendering.ListenerPort)
	comp.VpcId, comp.SubnetIds = network.exported()
	comp.SecurityGroupId = taskGroup
	comp.ClusterArn = cluster
	comp.CloudMapNamespaceId, comp.CloudMapNamespaceName = ns.id, ns.name
	comp.ExecutionRoleArn, comp.TaskRoleArn = executionRole, taskRole
	comp.ApiTokenSecretArn = tokenArn
	comp.AlarmTopicArn = alarmTopic
	return comp, nil
}

var webhookReadSuffix = map[string]string{"github": "github-webhook", "slack": "slack-signing"}

type listenerSettings struct {
	cloudMapServiceName, cloudMapLogicalName, family, logGroupName string
	cpu, memory, metricNamespace                                   string
	logRetentionDays                                               int
	encryptAlarmTopic                                              bool
}

func (args *WebhookListenerArgs) resolve(name string) (listenerSettings, error) {
	encryptAlarmTopic, err := args.validate()
	if err != nil {
		return listenerSettings{}, err
	}
	if err := checkRoleNames(name, madeRoles(args.ExecutionRoleArn == nil, args.TaskRoleArn == nil), args.NamePrefix); err != nil {
		return listenerSettings{}, err
	}
	if err := checkCloudMapNames(name, args.CloudMapServiceName != "", args.CloudMapNamespaceId == nil); err != nil {
		return listenerSettings{}, err
	}
	defaultLogGroup := "/ecs/" + name
	if args.LogGroupName == "" && len(defaultLogGroup) > rendering.MaxListenerLogGroupName {
		return listenerSettings{}, core.InputErrorf("logGroupName", "the log group /ecs/<name> the component's name gives is %d characters, over the %d-character bound each alarm's description fits CloudWatch's %d with: set logGroupName, or shorten the component's name from %d characters to %d",
			len(defaultLogGroup), rendering.MaxListenerLogGroupName, rendering.MaxAlarmDescription, len(name), rendering.MaxListenerLogGroupName-len("/ecs/"))
	}
	return listenerSettings{
		cloudMapServiceName: cmp.Or(args.CloudMapServiceName, name),
		cloudMapLogicalName: cmp.Or(args.CloudMapServiceLogicalName, name+"-cloudmap"),
		family:              cmp.Or(args.Family, name),
		logGroupName:        cmp.Or(args.LogGroupName, defaultLogGroup),
		cpu:                 cmp.Or(args.Cpu, "1024"),
		memory:              cmp.Or(args.Memory, "2048"),
		metricNamespace:     cmp.Or(args.MetricNamespace, "Envoy/"+name),
		logRetentionDays:    orInt(args.LogRetentionDays, defaultLogRetentionDays),
		encryptAlarmTopic:   encryptAlarmTopic,
	}, nil
}

func (args *WebhookListenerArgs) validate() (bool, error) {
	if err := seededPlainInput(*args); err != nil {
		return false, err
	}
	if !imageByDigest.MatchString(args.Image) {
		return false, core.InputErrorf("image", "image must be pinned as <name>@sha256:<64 lowercase hex digits>")
	}
	if args.NatsUrls == nil {
		return false, core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if len(args.AllowedHosts) != 0 {
		return false, core.InputErrorf("allowedHosts", "allowedHosts applies only to an open listener, and aws:WebhookListener always requires a credential")
	}
	if err := args.checkRoleTokens(); err != nil {
		return false, err
	}
	if args.BucketsSeedSecretArn != nil {
		return false, core.InputErrorf("bucketsSeedSecretArn", "bucketsSeedSecretArn was removed: the bucket task signs in to NATS through the auth service's callout as the buckets service with an AWS role token, and reads no seed. Unset it, give bucketsTaskRoleArn with natsAudience, and list the role in the broker's BROKER_NATS_SERVICES as buckets/-/*=<role ARN>")
	}
	if args.BucketsTaskRoleArn != nil {
		if args.NatsAudience == "" {
			return false, core.InputErrorf("bucketsTaskRoleArn", "bucketsTaskRoleArn needs natsAudience: the bucket task requests its role token for the listener's NATS audience")
		}
		if args.NatsServiceArn == nil {
			return false, core.InputErrorf("natsServiceArn", "natsServiceArn is required with bucketsTaskRoleArn to locate the ECS service to wait for")
		}
		if args.NatsTaskDefinitionArn == nil {
			return false, core.InputErrorf("natsTaskDefinitionArn", "natsTaskDefinitionArn is required with bucketsTaskRoleArn to wait for the NATS task definition being deployed")
		}
	}
	if role, ok := args.BucketsTaskRoleArn.(pulumi.String); ok {
		if _, err := roleNameFromArn("bucketsTaskRoleArn", string(role)); err != nil {
			return false, err
		}
		if task, ok := args.TaskRoleArn.(pulumi.String); ok && task == role {
			return false, core.InputErrorf("bucketsTaskRoleArn", "bucketsTaskRoleArn must differ from taskRoleArn: both sign in to NATS as the user service, the auth service gives each role one service, and the listener and the bucket task are two")
		}
	}
	if n := len(args.LogGroupName); n > rendering.MaxListenerLogGroupName {
		return false, core.InputErrorf("logGroupName", "logGroupName is %d characters, over the %d-character bound: each alarm's description "+
			"names the log group, and CloudWatch takes at most %d characters for one",
			n, rendering.MaxListenerLogGroupName, rendering.MaxAlarmDescription)
	}
	if args.Webhooks == nil {
		return false, core.InputErrorf("webhooks", "webhooks is required: give [] for a listener with no webhook")
	}
	arns := args.webhookSecretArns()
	inputs := make([]rendering.OwnedInput, len(rendering.Webhooks))
	for i, w := range rendering.Webhooks {
		given := arns[w.Name] != nil
		inputs[i] = rendering.OwnedInput{Owner: rendering.WebhookOwner(args.Webhooks, w.Name), Field: w.SecretInput, Given: given, Set: given}
	}
	if err := rendering.CheckOwnedInputs(inputs); err != nil {
		return false, err
	}
	if err := args.environment(nil).Check(); err != nil {
		return false, err
	}
	awsAudience := strings.TrimSpace(args.AwsOidcAudience)
	switch {
	case args.AwsOidcIssuer == nil && (args.AwsOidcAudience != "" || args.AwsOidcRoles != nil):
		return false, core.InputErrorf("awsOidcIssuer", "awsOidcIssuer is required for AWS role authentication")
	case args.AwsOidcIssuer != nil && awsAudience == "":
		return false, core.InputErrorf("awsOidcAudience", "awsOidcAudience is required with awsOidcIssuer")
	case args.AwsOidcIssuer != nil && args.AwsOidcRoles == nil:
		return false, core.InputErrorf("awsOidcRoles", "awsOidcRoles must list at least one IAM role with awsOidcIssuer")
	}
	if err := rendering.CheckListenerLogGroup(args.LogGroupName); err != nil {
		return false, core.InputErrorf("logGroupName", "logGroupName: %w", err)
	}
	if len(args.Webhooks) > 0 && args.TargetGroupArn == nil {
		return false, core.InputErrorf("targetGroupArn", "targetGroupArn is required while webhooks lists one: a webhook's sender reaches the listener only through your load balancer's target group")
	}
	if len(args.SubnetIds) == 0 && args.VpcId != nil {
		return false, core.InputErrorf("vpcId", "vpcId is given without subnetIds, the subnets the task runs in: give subnetIds, with or without vpcId, or neither for the component's own network")
	}
	if len(args.SubnetIds) == 0 && args.SecurityGroupId != nil {
		return false, core.InputErrorf("subnetIds", "subnetIds names no subnet: the service has nowhere to place its task in the network securityGroupId is in")
	}
	if err := validateTaskIngress(len(args.SubnetIds), args.SecurityGroupId, args.Clients, args.IngressCidrBlocks, args.IngressFromVpcCidr); err != nil {
		return false, err
	}
	if len(args.SubnetIds) == 0 && args.TargetGroupArn != nil {
		return false, core.InputErrorf("subnetIds", "subnetIds names no subnet: targetGroupArn's target group takes tasks only in its own VPC, so the listener runs in your subnets of that VPC, not a network it makes")
	}
	for _, pair := range [][2]struct {
		input string
		given bool
	}{
		{{"apiTokenSecretArn", args.ApiTokenSecretArn != nil}, {"apiTokenSecretVersionId", args.ApiTokenSecretVersionId != nil}},
		{{"executionRoleArn", args.ExecutionRoleArn != nil}, {"executionRoleName", args.ExecutionRoleName != nil}},
		{{"cloudMapNamespaceId", args.CloudMapNamespaceId != nil}, {"cloudMapNamespaceName", args.CloudMapNamespaceName != nil}},
	} {
		if err := checkBothOrNeither(pair[0].input, pair[0].given, pair[1].input, pair[1].given); err != nil {
			return false, err
		}
	}
	encryptAlarmTopic, err := alarmTopicEncryption(args.AlarmTopicEncryption, args.AlarmTopicArn != nil)
	if err != nil {
		return false, err
	}
	if args.Administrators != nil && !encryptAlarmTopic {
		return false, core.InputErrorf("administrators", "administrators configures a key, but alarmTopicArn or alarmTopicEncryption none makes no key: unset administrators, or leave the component to make its alarm topic and key")
	}
	for i, principal := range args.Administrators {
		if !strings.HasPrefix(principal, "arn:") {
			return false, core.InputErrorf(fmt.Sprintf("administrators[%d]", i), "administrators[%d] must be a principal ARN pattern", i)
		}
	}
	if err := checkRoleSettings(args.ExecutionRoleArn == nil || args.TaskRoleArn == nil, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return false, err
	}
	return encryptAlarmTopic, refuseServiceTag(args.BaseTags)
}

const defaultListenHost = "0.0.0.0"

func (args *WebhookListenerArgs) webhookSecretArns() map[string]pulumi.StringPtrInput {
	return map[string]pulumi.StringPtrInput{"github": args.GitHubWebhookSecretArn, "slack": args.SlackSigningSecretArn}
}

func (args *WebhookListenerArgs) environment(natsUrls []string) rendering.ListenerEnv {
	return rendering.ListenerEnv{
		MachineID:               args.MachineID,
		NatsUrls:                natsUrls,
		ListenHost:              cmp.Or(args.ListenHost, defaultListenHost),
		NatsReplicas:            orInt(args.NatsReplicas, 1),
		Webhooks:                args.Webhooks,
		ReviewerAppId:           args.ReviewerAppId,
		VerdictAppId:            args.VerdictAppId,
		MentionTrigger:          args.MentionTrigger,
		SenderMessagesPerMinute: args.SenderMessagesPerMinute,
		SenderMessageBurst:      args.SenderMessageBurst,
		OidcIssuer:              args.OidcIssuer,
		OidcAudience:            args.OidcAudience,
		OidcAccounts:            args.OidcAccounts,
		Settings: core.ListenerConfig{
			SOCKS5Proxy:    args.Socks5Proxy,
			StreamMaxBytes: orInt(args.StreamMaxBytes, 0), NotificationsRetention: args.NotificationsRetention,
			NotificationsAllowMsgTTL: args.NotificationsAllowMsgTtl, StreamsOperatorMade: args.StreamsOperatorMade,
			ConsumerNames: args.ConsumerNames, AgentSecretsURL: args.AgentSecretsUrl, PublicURL: args.PublicUrl,
			ProofOrigins:                 args.ProofOrigins,
			NATSServiceTokenFile:         listenerTokenFile(args.NatsAudience, listenerNatsTokenDir),
			AgentSecretsAccountTokenFile: listenerTokenFile(args.AgentSecretsAwsAudience, listenerBrokerTokenDir),
		},
		WebhookSettings: core.ListenerWebhooks{
			MergeWindowAppID: args.MergeWindowAppId, MergeBotAppID: args.MergeBotAppId,
			BodyBudget: args.WebhookBodyBudget, GitHubRepositoryRenames: args.GitHubRepositoryRenames,
			CILane: args.CILane, CIVerify: args.CIVerify, GitHubCICopies: args.GitHubCICopies,
			GitHubBodies: args.GitHubBodies, GitHubRepositoryCache: args.GitHubRepositoryCache,
			GitHubMergeStateForm: args.GitHubMergeStateForm,
		},
	}
}

func dependsOnInput(in pulumi.StringInput) pulumi.ResourceOption {
	return pulumi.DependsOnInputs(in.ToStringOutput().ApplyT(func(string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}
