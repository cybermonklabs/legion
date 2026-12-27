package aws

import (
	"cmp"
	"fmt"
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

type dispatchTargetGroup struct {
	arn, arnSuffix pulumi.StringOutput
}

func (b *dispatchBuild) newService() error {
	s, args := b.s, b.args
	if !s.startService {
		return b.newPrivateDns()
	}
	logs, err := b.logGroup("log-group", s.physical(""), 14, "")
	if err != nil {
		return err
	}
	if err := b.resolveTaskRole(); err != nil {
		return err
	}
	attachment, err := b.attachExecutionPolicy("execution-policy", b.roles.execution)
	if err != nil {
		return err
	}
	readArns := []any{b.credentials.Arn, b.secrets.signingKey}
	if args.SignIn != nil {
		readArns = append(readArns, b.secrets.signInClientSecret)
	}
	readArns = append(readArns, b.secrets.agentToken, args.EnvoyApiTokenSecretArn)
	if args.GithubAppPemSecretArn != nil {
		readArns = append(readArns, b.secrets.appPem)
	}
	if args.Tailnet != nil {
		readArns = append(readArns, args.Tailnet.ClientSecretArn)
	}
	if es := args.EventStore; es != nil {
		readArns = append(readArns, es.SchemaPasswordSecretArn)
		if es.ReadUser != nil {
			readArns = append(readArns, es.ReadPasswordSecretArn)
		}
	}
	read, err := b.inlinePolicy("execution-secrets-read", b.roles.execution, pulumi.All(readArns...).ApplyT(func(v []any) string {
		arns := make([]string, len(v))
		for i, a := range v {
			arns[i] = a.(string)
		}
		return policyDocument(allow([]string{"secretsmanager:GetSecretValue"}, arns))
	}).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	var exec pulumi.Resource
	if args.EcsExec {
		exec, err = b.taskPolicy("task-ecs-exec-session", pulumi.String(ecsExecPolicy))
		if err != nil {
			return err
		}
	}
	assetRead, err := b.taskPolicy("task-asset-read", b.assets.Arn.ApplyT(func(arn string) string {
		return policyDocument(allow("s3:ListBucket", arn), allow("s3:GetObject", arn+"/assets/*"))
	}).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	filesAccess, err := b.taskPolicy("task-files-access", b.filesPolicy())
	if err != nil {
		return err
	}
	bedrock, err := b.taskPolicy("task-bedrock-embed-access", pulumi.All(b.account, b.region).ApplyT(func(v []any) string {
		account, region := v[0].(string), v[1].(string)
		resources := []string{"arn:aws:bedrock:" + region + ":" + account + ":inference-profile/us.cohere.embed-v4:0"}
		for _, r := range []string{"us-east-1", "us-east-2", "us-west-2"} {
			resources = append(resources, "arn:aws:bedrock:"+r+"::foundation-model/cohere.embed-v4:0")
		}
		return policyDocument(allow("bedrock:InvokeModel", resources))
	}).(pulumi.StringOutput))
	if err != nil {
		return err
	}

	var rule *lb.ListenerRule
	if l := args.Listener; l != nil {
		if rule, err = b.newTargetGroup(l); err != nil {
			return err
		}
	}

	definitions := b.containerDefinitions(logs)
	volumes := ecs.TaskDefinitionVolumeArray{}
	if args.Broker != nil {
		volumes = append(volumes, scratchVolumes(rendering.BrokerCallerContainerName)...)
	}
	waits := []pulumi.Resource{attachment, read}
	if exec != nil {
		waits = append(waits, exec)
	}
	waits = append(waits, assetRead, filesAccess, bedrock)
	if args.NatsAudience != "" {
		identity, err := b.taskPolicy("task-sts-identity-token", pulumi.String(identityTokenPolicy(args.NatsAudience)))
		if err != nil {
			return err
		}
		waits = append(waits, identity)
		volumes = append(volumes, scratchVolumes(rendering.NatsTokenVolume)...)
	}
	waits = append(waits, b.secretPolicies...)
	var tailnetState *tailnetNodeState
	if args.Tailnet != nil {
		if tailnetState, err = newTailnetNodeState(b.ctx, s.name, b.tags, filesystemPlace{
			vpcId: b.vpcId, subnets: b.network.subnets, taskGroup: b.taskGroup,
		}, b.task.name, b.child); err != nil {
			return err
		}
		waits = append(waits, tailnetState.write)
		volumes = append(volumes, tailnetState.volume())
	}
	task, err := b.fargateDefinition("task", fargateTask{
		family: s.physical(""), cpu: "1024", memory: "4096", executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.task.arn,
		containerDefinitions: definitions, tags: b.tags(""),
	}, volumes, waits, b.keptPolicies())
	if err != nil {
		return err
	}

	serviceArgs := &ecs.ServiceArgs{
		Cluster:              b.cluster,
		TaskDefinition:       task.Arn,
		DesiredCount:         pulumi.Int(1),
		LaunchType:           pulumi.String("FARGATE"),
		EnableExecuteCommand: pulumi.Bool(args.EcsExec),
		WaitForSteadyState:   pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: b.tags(""),
	}
	serviceWaits := []pulumi.Resource{b.assetCopy, b.bootstrap}
	if rule != nil {
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(120)
		serviceArgs.LoadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: b.targetGroup.arn, ContainerName: pulumi.String(s.name), ContainerPort: pulumi.Int(dispatchPort),
		}}
		serviceWaits = append(serviceWaits, rule)
	}
	if tailnetState != nil {
		serviceWaits = append(serviceWaits, tailnetState.oneTaskAtATime(serviceArgs)...)
	}
	serviceWaits = append(serviceWaits, b.network.egress()...)
	serviceWaits = append(serviceWaits, b.groupRules...)
	serviceOpts := withOpts(b.child,
		pulumi.DependsOn(serviceWaits),
		pulumi.IgnoreChanges([]string{"desiredCount"}),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}),
	)
	if args.NatsProvisioned != nil {
		serviceOpts = append(serviceOpts, dependsOnInput(args.NatsProvisioned))
	}
	b.service, err = ecs.NewService(b.ctx, s.logical("service"), serviceArgs, serviceOpts...)
	if err != nil {
		return err
	}
	start := pulumi.All(b.cluster, b.service.Name, b.region).ApplyT(func(v []any) string {
		return startIfStoppedScript(v[0].(string), v[1].(string), v[2].(string), []string{s.physical("restore"), s.physical("backup")})
	}).(pulumi.StringOutput)
	if _, err := local.NewCommand(b.ctx, s.logical("start-if-stopped"), &local.CommandArgs{
		Create: start, Update: start, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}), Triggers: pulumi.Array{task.Arn},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{b.service}))...); err != nil {
		return err
	}
	roll := pulumi.All(b.cluster, b.service.Name, b.region, b.credentialsVersion.VersionId).ApplyT(func(v []any) string {
		return rollOnNewLoginScript(v[0].(string), v[1].(string), v[2].(string), v[3].(string))
	}).(pulumi.StringOutput)
	if _, err := local.NewCommand(b.ctx, s.logical("roll-on-new-login"), &local.CommandArgs{
		Create: pulumi.String("true"), Update: roll, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}),
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{b.service, b.bootstrap}))...); err != nil {
		return err
	}
	if err := b.newPrivateDns(); err != nil {
		return err
	}
	return b.newAlarms(logs)
}

func (b *dispatchBuild) newTargetGroup(l *DispatchListenerArgs) (*lb.ListenerRule, error) {
	s := b.s
	group, err := lb.NewTargetGroup(b.ctx, s.logical("target-group"), &lb.TargetGroupArgs{
		Name: pulumi.String(s.physical("tg")), TargetType: pulumi.String("ip"), Port: pulumi.Int(dispatchPort),
		Protocol: pulumi.String("HTTP"), VpcId: b.vpcId, DeregistrationDelay: pulumi.Int(30),
		HealthCheck: lb.TargetGroupHealthCheckArgs{
			Enabled: pulumi.Bool(true), HealthyThreshold: pulumi.Int(2), UnhealthyThreshold: pulumi.Int(3),
			Interval: pulumi.Int(30), Matcher: pulumi.String("200-399"), Path: pulumi.String("/healthz"),
			Port: pulumi.String(strconv.Itoa(dispatchPort)), Protocol: pulumi.String("HTTP"),
		},
		Stickiness: lb.TargetGroupStickinessArgs{Enabled: pulumi.Bool(true), Type: pulumi.String("lb_cookie"), CookieDuration: pulumi.Int(86400)},
		Tags:       b.tags(""),
	}, b.child...)
	if err != nil {
		return nil, err
	}
	b.targetGroup = &dispatchTargetGroup{arn: group.Arn, arnSuffix: group.ArnSuffix}
	return lb.NewListenerRule(b.ctx, s.logical("listener-rule"), &lb.ListenerRuleArgs{
		ListenerArn: l.ListenerArn,
		Priority:    pulumi.Int(l.RulePriority),
		Actions:     lb.ListenerRuleActionArray{lb.ListenerRuleActionArgs{Type: pulumi.String("forward"), TargetGroupArn: group.Arn}},
		Conditions: lb.ListenerRuleConditionArray{lb.ListenerRuleConditionArgs{
			HostHeader: lb.ListenerRuleConditionHostHeaderArgs{Values: pulumi.ToStringArray([]string{l.Hostname})},
		}},
		Tags: b.tags(""),
	}, b.child...)
}

func (b *dispatchBuild) containerDefinitions(logs *cloudwatch.LogGroup) pulumi.StringOutput {
	s, args := b.s, b.args
	inputs := pulumi.StringMap{
		"logGroup": logs.Name, "natsUrl": args.NatsUrl, "credentials": b.credentials.Arn,
		"signingKey": b.secrets.signingKey, "agentToken": b.secrets.agentToken, "envoyUrl": args.EnvoyUrl,
		"envoyToken": args.EnvoyApiTokenSecretArn, "filesBucket": b.files.Bucket, "region": b.region,
	}
	if args.SignIn != nil {
		inputs["issuer"] = args.SignIn.Issuer
		inputs["clientId"] = b.signInClient.ID().ToStringOutput()
		inputs["clientSecret"] = b.secrets.signInClientSecret
	}
	if args.GithubAppPemSecretArn != nil {
		inputs["appPem"] = b.secrets.appPem
	}
	if br := args.Broker; br != nil {
		inputs["eksName"], inputs["eksEndpoint"], inputs["eksCa"] = br.EksClusterName, br.EksClusterEndpoint, br.EksClusterCaData
	}
	if args.Tailnet != nil {
		inputs["tailnetSecret"] = args.Tailnet.ClientSecretArn
	}
	if es := args.EventStore; es != nil {
		inputs["eventStoreUrl"], inputs["eventStoreUser"], inputs["eventStorePassword"] = es.Url, es.SchemaUser, es.SchemaPasswordSecretArn
		if es.ReadUser != nil {
			inputs["eventStoreReadUser"], inputs["eventStoreReadPassword"] = es.ReadUser, es.ReadPasswordSecretArn
		}
	}
	readers := pulumi.StringArray{}.ToStringArrayOutput()
	if args.ProjectVisibilityReaders != nil {
		readers = args.ProjectVisibilityReaders.ToStringArrayOutput()
	}
	return pulumi.All(inputs.ToStringMapOutput(), readers).ApplyT(func(all []any) (string, error) {
		v := all[0].(map[string]string)
		var missing []string
		str := func(name string) string {
			value, ok := v[name]
			if !ok {
				missing = append(missing, name)
			}
			return value
		}
		c := rendering.DispatchContainers{
			Name: s.name, Image: args.Image, PublicURL: s.publicURL, WebDist: args.WebDist,
			NatsURL: str("natsUrl"), EnvoyURL: str("envoyUrl"), FilesBucket: str("filesBucket"),
			LogGroup: str("logGroup"), Region: str("region"), EcsExec: args.EcsExec, NatsAudience: args.NatsAudience,
			CredentialsArn: str("credentials"), SigningKeyArn: str("signingKey"), AgentTokenArn: str("agentToken"),
			EnvoyTokenArn: str("envoyToken"),
			ServiceIdentity: rendering.DispatchServiceIdentity{
				Issuer: args.OidcIssuer, Audience: args.OidcAudience, STSIssuers: args.OidcStsIssuers,
				ProjectVisibilityReaders: all[1].([]string),
			},
		}
		if err := c.ServiceIdentity.Check(); err != nil {
			return "", err
		}
		if si := args.SignIn; si != nil {
			c.SignIn = &rendering.DispatchSignIn{Issuer: str("issuer"), ClientID: str("clientId"), Group: si.Group, ClientSecretArn: str("clientSecret")}
		}
		if args.GithubAppPemSecretArn != nil {
			c.GithubApp = &rendering.DispatchGithubApp{ClientID: args.GithubAppClientId, PemArn: str("appPem")}
		}
		if es := args.EventStore; es != nil {
			c.EventStore = &rendering.DispatchEventStore{URL: str("eventStoreUrl"), User: str("eventStoreUser"), PasswordArn: str("eventStorePassword")}
			var readUser *string
			if es.ReadUser != nil {
				c.EventStore.Read = &rendering.DispatchEventStoreRead{User: str("eventStoreReadUser"), PasswordArn: str("eventStoreReadPassword")}
				readUser = &c.EventStore.Read.User
			}
			if err := refuseEventStoreValues(c.EventStore.URL, c.EventStore.User, readUser); err != nil {
				return "", fmt.Errorf("%s %s: %w", dispatchType, s.name, err)
			}
		}
		if br := args.Broker; br != nil {
			c.Broker = &rendering.DispatchBroker{
				URL: br.Url, Namespace: br.Namespace, ServiceAccount: br.ServiceAccount, Audience: br.Audience,
				EksName: str("eksName"), EksEndpoint: str("eksEndpoint"), EksCaData: str("eksCa"),
			}
		}
		if t := args.Tailnet; t != nil {
			c.Tailnet = &rendering.Tailnet{Image: t.Image, Tags: t.Tags, Hostname: t.Hostname, SecretArn: str("tailnetSecret")}
		}
		if len(missing) > 0 {
			return "", fmt.Errorf("%s: Dispatch's containers read %v, which the component resolved none of", dispatchType, missing)
		}
		return rendering.DispatchContainerDefinitions(c), nil
	}).(pulumi.StringOutput)
}

func (b *dispatchBuild) newPrivateDns() error {
	p, l := b.args.PrivateDns, b.args.Listener
	if p == nil {
		return nil
	}
	logical := cmp.Or(p.ServiceLogicalName, b.s.logical("internal-cloudmap"))
	label := firstLabel(l.Hostname)
	service, err := servicediscovery.NewService(b.ctx, logical, &servicediscovery.ServiceArgs{
		Name: pulumi.String(label), NamespaceId: p.NamespaceId,
		DnsConfig: servicediscovery.ServiceDnsConfigArgs{
			NamespaceId: p.NamespaceId, RoutingPolicy: pulumi.String("WEIGHTED"),
			DnsRecords: servicediscovery.ServiceDnsConfigDnsRecordArray{
				servicediscovery.ServiceDnsConfigDnsRecordArgs{Type: pulumi.String("A"), Ttl: pulumi.Int(60)},
			},
		},
		Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	_, err = servicediscovery.NewInstance(b.ctx, logical+"-instance", &servicediscovery.InstanceArgs{
		InstanceId: pulumi.String(label), ServiceId: service.ID(),
		Attributes: pulumi.StringMap{"AWS_ALIAS_DNS_NAME": l.LoadBalancerDnsName},
	}, b.child...)
	return err
}

type logAlarm struct {
	alarm, description              string
	period, evaluations, datapoints int
	operator, missing               string
}

func (b *dispatchBuild) newAlarms(logs *cloudwatch.LogGroup) error {
	s := b.s
	logGroup := "/ecs/" + s.physical("")
	// The alarms follow the order of rendering.DispatchMetricFilters.
	alarms := []logAlarm{
		{
			alarm:       "stream-subject-dropped",
			description: "A Dispatch start dropped another deployment's `ENVOY_NOTIFICATIONS` subject because it overlaps one of its own (`envoy nats stream subject replaced by an overlapping one`) — that deployment receives nothing on the dropped subject until it starts again; read " + logGroup + " for the dropped and kept subjects, then reconcile the subject lists across the deployments.",
			period:      300, evaluations: 1, operator: "GreaterThanOrEqualToThreshold", missing: "notBreaching",
		},
		{
			alarm:       "nested-pool-acquire",
			description: "A Dispatch caller asked the shared connection pool for a second connection while holding one (`dispatch: second pooled connection requested while one is held`). That is the shape that wedged the pool on 2026-09-24: the second acquire waits for a connection only the callers queued behind the first one's lock can release. The pool guard refuses it rather than deadlocking, so this is a caller that still needs converting, not an outage in progress; read " + logGroup + " for the stack it logs and move that read onto the transaction it is already inside.",
			period:      300, evaluations: 1, operator: "GreaterThanOrEqualToThreshold", missing: "notBreaching",
		},
	}
	if b.args.Broker != nil {
		alarms = append(alarms, logAlarm{
			alarm:       "broker-caller-token-stale",
			description: "Dispatch's `broker-caller` container wrote no ServiceAccount token for 30 minutes, so its calls to the agent-secrets broker fail once the last token expires (people cannot approve or list credential requests). Read " + logGroup + ", stream prefix `broker-caller`: `aws eks get-token failed` is the task role's credentials; HTTP 401 or 403 is the EKS access entry, the Role binding or the Legion daemon guard; a TokenRequest that did not complete is the network path to the cluster's endpoint; no lines at all means the container stopped (Dispatch keeps running without it) or Dispatch is stopped.",
			period:      900, evaluations: 2, datapoints: 2, operator: "LessThanThreshold", missing: "breaching",
		})
	}
	filters := rendering.DispatchMetricFilters(s.name, s.metricNamespace, b.args.Broker != nil)
	if b.args.NatsAudience != "" {
		alarms = append(alarms, logAlarm{
			alarm: "nats-token-stale", description: rendering.NatsTokenStaleDescription("Dispatch", logGroup),
			period: 900, evaluations: 2, datapoints: 2, operator: "LessThanThreshold", missing: "breaching",
		})
		filters = append(filters, rendering.NatsTokenMetricFilter(s.name, s.metricNamespace))
	}
	for i, a := range alarms {
		f := filters[i]
		if err := newMetricFilter(b.ctx, f, logs.Name, b.child); err != nil {
			return err
		}
		args := &cloudwatch.MetricAlarmArgs{
			Name: pulumi.String(s.physical(a.alarm)), AlarmDescription: pulumi.String(a.description),
			Namespace: pulumi.String(f.MetricNamespace), MetricName: pulumi.String(f.MetricName), Statistic: pulumi.String("Sum"),
			Period: pulumi.Int(a.period), EvaluationPeriods: pulumi.Int(a.evaluations), Threshold: pulumi.Float64(1),
			ComparisonOperator: pulumi.String(a.operator), TreatMissingData: pulumi.String(a.missing),
		}
		if a.datapoints > 0 {
			args.DatapointsToAlarm = pulumi.Int(a.datapoints)
		}
		if err := b.alarm(a.alarm, args); err != nil {
			return err
		}
	}
	if b.args.Tailnet != nil && s.runningTaskAlarm {
		description := b.service.Name.ApplyT(func(name string) string {
			return runningTaskAlarmDescription("Dispatch's service "+name, logGroup, true)
		}).(pulumi.StringOutput)
		if err := b.alarm("no-running-task", noRunningTaskAlarm(s.physical("no-running-task"), description, b.cluster, b.service.Name)); err != nil {
			return err
		}
	}
	l := b.args.Listener
	if l == nil {
		return nil
	}
	dimensions := pulumi.StringMap{"TargetGroup": b.targetGroup.arnSuffix, "LoadBalancer": l.LoadBalancerArnSuffix}
	if err := b.alarm("unhealthy-targets", &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical("unhealthy-targets")),
		AlarmDescription: pulumi.String("The Dispatch target is failing its health check. `/healthz` reports the database as well as the process, so the usual causes are the database being unreachable (`\"db\":false`) or the task not serving; read " +
			logGroup + " and the service events."),
		Namespace: pulumi.String("AWS/ApplicationELB"), MetricName: pulumi.String("UnHealthyHostCount"), Dimensions: dimensions,
		Statistic: pulumi.String("Maximum"), Period: pulumi.Int(60), EvaluationPeriods: pulumi.Int(2), DatapointsToAlarm: pulumi.Int(1),
		Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"), TreatMissingData: pulumi.String("notBreaching"),
	}); err != nil {
		return err
	}
	return b.alarm("no-healthy-targets", &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical("no-healthy-targets")),
		AlarmDescription: pulumi.String("No healthy target behind " + s.name + ": HealthyHostCount below 1 for 3 consecutive minutes, or the target group reporting nothing at all, which is what it does with no target registered (counted as breaching; that case pages after 8 consecutive missing minutes). Its unhealthy-targets alarm cannot see an empty target group, because it counts registered targets failing their check. Dispatch's only task is gone or its replacement never became healthy: read the service events and the stopped task's stoppedReason (2026-10-02's was an OutOfMemoryError), then " +
			logGroup + "."),
		Namespace: pulumi.String("AWS/ApplicationELB"), MetricName: pulumi.String("HealthyHostCount"), Dimensions: dimensions,
		Statistic: pulumi.String("Minimum"), Period: pulumi.Int(60), EvaluationPeriods: pulumi.Int(3), DatapointsToAlarm: pulumi.Int(3),
		Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
	})
}

func (b *dispatchBuild) alarm(part string, args *cloudwatch.MetricAlarmArgs) error {
	args.AlarmActions, args.OkActions, args.Tags = pulumi.Array{b.alarmTopic}, pulumi.Array{b.alarmTopic}, b.tags("")
	_, err := cloudwatch.NewMetricAlarm(b.ctx, b.s.logical(part), args, b.child...)
	return err
}
