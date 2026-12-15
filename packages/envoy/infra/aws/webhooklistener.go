package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

// webhookListenerType is the component's token, registered as a constant for the reason
// natsServiceType gives.
const webhookListenerType = "envoy-infra:aws:WebhookListener"

// WebhookListenerArgs are the inputs of an envoy-infra:aws:WebhookListener. Only what has no safe
// value is required: the image, the machine id, the NATS URLs, the webhooks it serves, and each
// listed webhook's inputs. Every other input names an existing piece or sets a value; left out,
// the component makes the piece or derives the value from its name (resolve).
type WebhookListenerArgs struct {
	MachineID string                  `pulumi:"machineId"`
	NatsUrls  pulumi.StringArrayInput `pulumi:"natsUrls"`
	Image     string                  `pulumi:"image"`
	Region    string                  `pulumi:"region,optional"` // the container's awslogs-region; unset: the aws provider's

	// The secrets the container reads, as ARNs: the execution role reads each one at task start.
	// The token's two come together or not at all; without them the component makes the token.
	ApiTokenSecretArn       pulumi.StringInput    `pulumi:"apiTokenSecretArn,optional"`
	ApiTokenSecretVersionId pulumi.StringInput    `pulumi:"apiTokenSecretVersionId,optional"` // orders the task definition after the token's version
	SeedSecretArn           pulumi.StringPtrInput `pulumi:"seedSecretArn,optional"`           // the NATS user's seed; unset injects none
	// The ENVOY_WEBHOOKS list; this version takes [] or exactly ["github", "slack"], and refuses it
	// omitted. Each webhook's inputs are required while it is listed and refused while it is not.
	Webhooks               []string              `pulumi:"webhooks"`
	GitHubWebhookSecretArn pulumi.StringPtrInput `pulumi:"githubWebhookSecretArn,optional"`
	SlackSigningSecretArn  pulumi.StringPtrInput `pulumi:"slackSigningSecretArn,optional"`
	ReviewerAppId          *string               `pulumi:"reviewerAppId,optional"` // ENVOY_REVIEWER_APP_ID, with github
	// The secret holding ENVOY_CI_SIGNING_KEY, the key the listener signs each CI-lane message with,
	// with github and never required: without it the listener stores no workflow_job and answers
	// each one 503, since every reader of the CI lane refuses an unsigned message.
	CiSigningKeySecretArn pulumi.StringPtrInput `pulumi:"ciSigningKeySecretArn,optional"`
	// ENVOY_VERDICT_APP_ID, with github and never required: the verdict App, whose tester and
	// architect check runs alone the listener records, with no legion-verdict run from any App,
	// and whose own check suites it leaves out of the CI record. Not given, the listener reads
	// ReviewerAppId's ENVOY_REVIEWER_APP_ID in its place.
	VerdictAppId *string `pulumi:"verdictAppId,optional"`

	ClusterArn        pulumi.StringInput `pulumi:"clusterArn,optional"`
	ExecutionRoleArn  pulumi.StringInput `pulumi:"executionRoleArn,optional"`
	ExecutionRoleName pulumi.StringInput `pulumi:"executionRoleName,optional"` // the named role the read policies attach to; only with executionRoleArn
	TaskRoleArn       pulumi.StringInput `pulumi:"taskRoleArn,optional"`
	// What every role the component makes takes, as for NatsServiceArgs.
	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	// The task's network. subnetIds alone names it, the VPC read from its first subnet; vpcId comes
	// only with subnetIds. Neither, the component makes its own network (newNetwork).
	VpcId           pulumi.StringInput   `pulumi:"vpcId,optional"`
	SubnetIds       []pulumi.StringInput `pulumi:"subnetIds,optional"`
	SecurityGroupId pulumi.StringInput   `pulumi:"securityGroupId,optional"` // the listener task's group; unset: <N>-sg
	// Sources for a made task group; its VPC CIDR is admitted for a made network or when requested.
	Clients            []TaskClientArgs `pulumi:"clients,optional"`
	IngressCidrBlocks  []string         `pulumi:"ingressCidrBlocks,optional"`
	IngressFromVpcCidr bool             `pulumi:"ingressFromVpcCidr,optional"`
	// The load balancer's target group, built by the consumer: required while webhooks lists one,
	// since a webhook needs a public way in.
	TargetGroupArn pulumi.StringInput `pulumi:"targetGroupArn,optional"`

	CloudMapNamespaceId        pulumi.StringInput `pulumi:"cloudMapNamespaceId,optional"`
	CloudMapNamespaceName      pulumi.StringInput `pulumi:"cloudMapNamespaceName,optional"`
	CloudMapServiceName        string             `pulumi:"cloudMapServiceName,optional"`        // the DNS name; unset: <N>
	CloudMapServiceLogicalName string             `pulumi:"cloudMapServiceLogicalName,optional"` // the child's Pulumi name; unset: <N>-cloudmap

	Family           string `pulumi:"family,optional"`       // unset: <N>
	LogGroupName     string `pulumi:"logGroupName,optional"` // unset: /ecs/<N>
	LogRetentionDays *int   `pulumi:"logRetentionDays,optional"`
	Cpu              string `pulumi:"cpu,optional"`
	Memory           string `pulumi:"memory,optional"`
	// The service's Fargate platform version, set only when given: unset, Fargate runs LATEST.
	PlatformVersion string `pulumi:"platformVersion,optional"`
	// EcsExec enables ECS Exec and its task-role policy.
	EcsExec bool `pulumi:"ecsExec,optional"`

	// The listener's remaining environment.
	ListenHost     string  `pulumi:"listenHost,optional"`     // ENVOY_LISTEN_HOST; unset: 0.0.0.0
	NatsReplicas   *int    `pulumi:"natsReplicas,optional"`   // ENVOY_NATS_REPLICAS; unset: 1
	MentionTrigger *string `pulumi:"mentionTrigger,optional"` // ENVOY_GITHUB_MENTION_TRIGGER, with github
	// ENVOY_SENDER_MESSAGES_PER_MINUTE and ENVOY_SENDER_MESSAGE_BURST, the limit on the messages
	// each agent session sends through the listener: how many a minute, from 1 to 60000, and how
	// many at once, at least 1 and only with a rate. A rate with no burst takes the rate as its
	// burst.
	SenderMessagesPerMinute *int `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int `pulumi:"senderMessageBurst,optional"`

	AlarmTopicArn pulumi.StringInput `pulumi:"alarmTopicArn,optional"` // the SNS topic the alarms page and clear on; unset: <N>-alarms
	// AlarmTopicEncryption is how the topic the component makes is encrypted: key (unset) under
	// <N>-alarms-key, which the component makes and lets CloudWatch alarms of the account publish
	// under; none keeps it unencrypted. Refused beside alarmTopicArn.
	AlarmTopicEncryption string `pulumi:"alarmTopicEncryption,optional"`
	// Administrators are aws:PrincipalArn patterns for administrators of keys the listener makes.
	// Unset, the identity applying the stack administers them. Refused when no alarm key is made.
	Administrators  []string           `pulumi:"administrators,optional"`
	BaseTags        map[string]string  `pulumi:"baseTags,optional"`        // the component adds `service`
	MetricNamespace string             `pulumi:"metricNamespace,optional"` // unset: Envoy/<N>
	NatsServiceArn  pulumi.StringInput `pulumi:"natsServiceArn,optional"`  // NatsService's serviceArn; orders this service after it
	// Each child takes over the root-level resource of its own name and type:
	// pulumi.Alias{NoParent: true}.
	Adopt bool `pulumi:"adopt,optional"`
}

// WebhookListener is Envoy's webhook listener on ECS Fargate: one task, behind the consumer's load
// balancer target group while it serves a webhook, registered in Cloud Map for in-VPC callers,
// with an alarm on each of the log lines that say a delivery or a start went wrong.
type WebhookListener struct {
	pulumi.ResourceState
	ServiceArn        pulumi.StringOutput `pulumi:"serviceArn"`
	ServiceName       pulumi.StringOutput `pulumi:"serviceName"`
	LogGroupName      pulumi.StringOutput `pulumi:"logGroupName"`
	TaskDefinitionArn pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	InternalUrl       pulumi.StringOutput `pulumi:"internalUrl"` // http://<cloud map name>.<namespace>:9020
	// What the listener runs on, named or made, as for NatsService, and the API token's secret.
	VpcId                 pulumi.StringOutput      `pulumi:"vpcId"`
	SubnetIds             pulumi.StringArrayOutput `pulumi:"subnetIds"`
	SecurityGroupId       pulumi.StringOutput      `pulumi:"securityGroupId"`
	ClusterArn            pulumi.StringOutput      `pulumi:"clusterArn"`
	CloudMapNamespaceId   pulumi.StringOutput      `pulumi:"cloudMapNamespaceId"`
	CloudMapNamespaceName pulumi.StringOutput      `pulumi:"cloudMapNamespaceName"`
	ExecutionRoleArn      pulumi.StringOutput      `pulumi:"executionRoleArn"`
	TaskRoleArn           pulumi.StringOutput      `pulumi:"taskRoleArn"`
	ApiTokenSecretArn     pulumi.StringOutput      `pulumi:"apiTokenSecretArn"`
	// The topic the alarms publish to, the one alarmTopicArn names or the one the component made,
	// which carries no subscription: a consumer subscribes to it through this output.
	AlarmTopicArn pulumi.StringOutput `pulumi:"alarmTopicArn"`
}

// NewWebhookListener registers the listener. Each child is named from name as the reference names
// its root-level resource from envoy-listener, the Cloud Map service by cloudMapServiceLogicalName.
// It resolves its inputs (resolve), then requires an aws provider, and only then registers
// anything. Each Input it registers from fails once it resolves to a value holding a seed
// (refuseSeedInputs). What the consumer names it runs on; what the consumer leaves out it makes,
// each a child named from name: the network, the task's group, the cluster, the namespace, the two
// roles, the API token and the alarm topic. Reads it makes through its aws provider (the region,
// the zones, the subnets' VPC, a named VPC's CIDR) go through the component, so they take the
// provider the consumer passed.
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
	// The token the component makes is a random password, so only then does it need a random
	// provider.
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
	// Built after refuseSeedInputs, so the boundary a role takes is the checked Input.
	roles := roleSettings{boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix}
	tags := serviceTags(args.BaseTags, name)
	// given resolves an optional Input field the consumer set; one that resolves to no value is an
	// error naming the field, never a container that silently lacks it or names nothing.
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
	// ECS registers and deregisters the task's instance with the task itself, so the service has
	// no custom health check: one would only delay deregistering a task ECS already stopped.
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

	// The API token the container reads: the consumer's, or one the component makes.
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

	// The execution role reads the token and, when there is one, the seed into the container: the
	// consumer's role, by executionRoleName, or the role the component makes, which also pulls the
	// image, writes the logs and reads each listed webhook's secret, since it can read nothing
	// else. The seed's ARN is resolved once, for its policy and for the container.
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
	seedArn := pulumi.String("").ToStringOutput() // unset: the container injects no seed
	if args.SeedSecretArn != nil {
		seedArn = given("seedSecretArn", args.SeedSecretArn)
		if err := readPolicy("-execution-nats-nkey-seed-read", seedArn); err != nil {
			return nil, err
		}
	}

	// Each listed webhook's secret ARN; validate refused one given for an unlisted webhook.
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
	ciKeyArn := pulumi.String("").ToStringOutput() // unset: the container injects no CI signing key
	if args.CiSigningKeySecretArn != nil {
		ciKeyArn = given("ciSigningKeySecretArn", args.CiSigningKeySecretArn)
		if args.ExecutionRoleArn == nil {
			if err := readPolicy("-execution-ci-signing-key-read", ciKeyArn); err != nil {
				return nil, err
			}
		}
	}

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
	}

	region := resolveRegion(ctx, args.Region, invoke)
	definitions := pulumi.All(
		args.NatsUrls.ToStringArrayOutput(),
		logGroup.Name,
		tokenArn,
		webhookArns.ToStringMapOutput(),
		seedArn,
		region,
		ciKeyArn,
	).ApplyT(func(v []any) (string, error) {
		natsUrls, logGroupName, tokenArn, webhookSecretArns, seed, region, ciKey := v[0].([]string), v[1].(string), v[2].(string),
			v[3].(map[string]string), v[4].(string), v[5].(string), v[6].(string)
		c := rendering.ListenerContainer{
			Image:             args.Image,
			Env:               args.environment(natsUrls),
			WebhookSecretArns: webhookSecretArns,
			ApiTokenSecretArn: tokenArn,
			LogGroup:          logGroupName,
			Region:            region,
			EcsExec:           args.EcsExec,
		}
		if args.SeedSecretArn != nil {
			c.SeedSecretArn = &seed
		}
		if args.CiSigningKeySecretArn != nil {
			c.CiSigningKeySecretArn = &ciKey
		}
		definitions, err := rendering.ListenerContainerDefinitions(c)
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", webhookListenerType, name, err)
		}
		return definitions, nil
	}).(pulumi.StringOutput)
	// A task must not start before the token's version exists or before its roles may do what the
	// container does.
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", fargateTask{
		family: s.family, cpu: s.cpu, memory: s.memory,
		executionRoleArn: executionRole, taskRoleArn: taskRole,
		containerDefinitions: definitions, tags: tags,
	}.args(), append(slices.Clip(child), pulumi.DependsOn(policies), dependsOnInput(tokenVersion))...)
	if err != nil {
		return nil, err
	}

	cluster, err := resolveCluster(ctx, name, args.ClusterArn, tags, child)
	if err != nil {
		return nil, err
	}

	// A rollout starts the replacement before it drains the old task: maximum 200% and minimum
	// healthy 100% of one task keep a healthy target in the target group throughout. The circuit
	// breaker rolls back a replacement that keeps failing to start, and waiting for steady state
	// turns that rollback into a failed update, as do the timeouts if the breaker has not decided.
	// The grace period keeps ECS from acting on load-balancer health while a new task starts, so it
	// is set only with a target group. The service rolls after NATS when natsServiceArn is given,
	// so the server already holds the key the listener presents.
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
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(120)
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
	service, err := ecs.NewService(ctx, name+"-service", serviceArgs, serviceOpts...)
	if err != nil {
		return nil, err
	}

	topic := alarmTopicSettings{name: name, tags: tags}
	if s.encryptAlarmTopic {
		// The listener has neither deletionProtection nor disposable: it protects and keeps its key.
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
			Period:             pulumi.Int(300),
			EvaluationPeriods:  pulumi.Int(1),
			Threshold:          pulumi.Float64(1),
			ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"),
			TreatMissingData:   pulumi.String("notBreaching"),
			AlarmActions:       pulumi.Array{alarmTopic},
			OkActions:          pulumi.Array{alarmTopic},
			Tags:               tags,
		}, child...); err != nil {
			return nil, err
		}
	}

	// Registering replaces every output field with one the engine's answer resolves, so the
	// outputs are set after it. An ECS service's id is its ARN.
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

// webhookReadSuffix names the execution role's read policy of each webhook's secret, which the
// component writes only on a role it makes.
var webhookReadSuffix = map[string]string{"github": "github-webhook", "slack": "slack-signing"}

// listenerSettings are a WebhookListener's inputs with each value left out replaced by its
// default.
type listenerSettings struct {
	cloudMapServiceName, cloudMapLogicalName, family, logGroupName string
	cpu, memory, metricNamespace                                   string
	logRetentionDays                                               int
	encryptAlarmTopic                                              bool // makes its alarm topic encrypted under a key it makes
}

// resolve refuses what validate refuses and returns the settings NewWebhookListener builds from,
// each name left out derived from name. It also refuses a name whose default log group,
// /ecs/<name>, is longer than rendering.MaxListenerLogGroupName, the bound validate holds a given
// logGroupName to.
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
		cpu:                 cmp.Or(args.Cpu, "256"),
		memory:              cmp.Or(args.Memory, "512"),
		metricNamespace:     cmp.Or(args.MetricNamespace, "Envoy/"+name),
		logRetentionDays:    orInt(args.LogRetentionDays, defaultLogRetentionDays),
		encryptAlarmTopic:   encryptAlarmTopic,
	}, nil
}

// validate refuses the inputs NewWebhookListener cannot build a working listener from, each a
// core.InputError naming its input: a plain input holding a seed (seededPlainInput), a
// logGroupName longer than rendering.MaxListenerLogGroupName, an omitted webhooks, then each
// webhook's secret ARN against webhooks, then the environment's plain inputs
// (rendering.ListenerEnv.Check), the sender limit among them, then a log group name that would
// make an alarm's description longer than CloudWatch takes (rendering.CheckListenerLogGroup), then
// a listed webhook without a target group, the network, the token, the execution role, the
// namespace, the alarm topic's encryption and administrators, the role settings and the tags. It
// returns whether the listener makes its alarm topic encrypted under a key it makes.
func (args *WebhookListenerArgs) validate() (bool, error) {
	if err := seededPlainInput(*args); err != nil {
		return false, err
	}
	if n := len(args.LogGroupName); n > rendering.MaxListenerLogGroupName {
		return false, core.InputErrorf("logGroupName", "logGroupName is %d characters, over the %d-character bound: each alarm's description "+
			"names the log group, and CloudWatch takes at most %d characters for one",
			n, rendering.MaxListenerLogGroupName, rendering.MaxAlarmDescription)
	}
	// ListenerEnv.Check reads a nil list as [], which `render webhook-listener-env` relies on for no
	// --webhook. Which webhooks a listener serves is a choice of what it does, not of what it runs
	// on, so the component takes no default and refuses a list never given.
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
	if args.CiSigningKeySecretArn != nil && !slices.Contains(args.Webhooks, "github") {
		return false, core.InputErrorf("ciSigningKeySecretArn", `ciSigningKeySecretArn is given for webhook "github", which webhooks does not list`)
	}
	// natsUrls may be known only later; the container definitions' apply refuses a bad one.
	if err := args.environment(nil).Check(); err != nil {
		return false, err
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
	// A target group takes targets in its own VPC alone, which the consumer made before the
	// component could make one.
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

// defaultListenHost is ENVOY_LISTEN_HOST when listenHost is unset: every address of the task, so
// the target group and in-VPC callers reach it.
const defaultListenHost = "0.0.0.0"

// webhookSecretArns are the webhooks' secret ARN inputs, by the name rendering.Webhooks gives each.
func (args *WebhookListenerArgs) webhookSecretArns() map[string]pulumi.StringPtrInput {
	return map[string]pulumi.StringPtrInput{"github": args.GitHubWebhookSecretArn, "slack": args.SlackSigningSecretArn}
}

// environment returns the inputs the container's environment is made of, with natsUrls: listenHost
// 0.0.0.0 and natsReplicas 1, aws:NatsService's one server, when they are unset.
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
	}
}

// dependsOnInput orders a child after the resources in's value comes from. A value used only for
// ordering reaches no input of the child, so the dependencies a consumer's output carries into the
// component would otherwise be lost; DependsOnInputs takes the dependencies of the output it is
// given, which are in's.
func dependsOnInput(in pulumi.StringInput) pulumi.ResourceOption {
	return pulumi.DependsOnInputs(in.ToStringOutput().ApplyT(func(string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}
