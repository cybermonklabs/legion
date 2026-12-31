package aws

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"path"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

const (
	brokerCallerContainer = "broker-caller"
	tailnetStateVolume    = "tsnet-state"
	tailnetStateDir       = "/var/lib/tailscale"
	brokerCallerTokenDir  = "/run/dispatch-broker-caller"
	brokerCallerTokenFile = brokerCallerTokenDir + "/token"
)

const dispatchProbeRecoverySeconds = 2 * 60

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
	if b.mergeWindow, err = b.newMergeWindow(); err != nil {
		return err
	}
	if b.roles.task, err = b.newTaskRole(dispatchTaskRole, ""); err != nil {
		return err
	}
	attachment, err := b.attachExecutionPolicy("execution-policy", b.roles.execution)
	if err != nil {
		return err
	}
	readArns := []any{b.credentials.Arn, b.secrets.signingKey, b.secrets.pushKey}
	if args.SignIn != nil {
		readArns = append(readArns, b.secrets.signInClientSecret)
	}
	readArns = append(readArns, b.secrets.agentToken, args.EnvoyApiTokenSecretArn)
	for _, token := range args.LegionStateTokens {
		readArns = append(readArns, token.Secret)
	}
	appSecrets := args.AppSettings.secretInputs()
	for _, name := range slices.Sorted(maps.Keys(appSecrets)) {
		readArns = append(readArns, appSecrets[name])
	}
	if args.NatsSeedSecretArn != nil {
		readArns = append(readArns, args.NatsSeedSecretArn)
	}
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
		exec, err = b.inlinePolicy("task-ecs-exec-session", b.roles.task, pulumi.String(ecsExecPolicy))
		if err != nil {
			return err
		}
	}
	filesAccess, err := b.inlinePolicy("task-files-access", b.roles.task, b.filesPolicy())
	if err != nil {
		return err
	}
	bedrock, err := b.inlinePolicy("task-bedrock-embed-access", b.roles.task, pulumi.All(b.account, b.region).ApplyT(func(v []any) string {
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

	volumes := ecs.TaskDefinitionVolumeArray{}
	legacyBrokerToken := args.Broker != nil && !args.Broker.AwsRoleToken
	if legacyBrokerToken {
		volumes = append(volumes, scratchVolumes(brokerCallerContainer)...)
	}
	if len(args.LegionStateTokens) > 0 {
		volumes = append(volumes, scratchVolumes(dispatchStateTokensContainer)...)
	}
	waits := []pulumi.Resource{attachment, read}
	tokens := b.awsRoleTokens()
	if len(tokens) > 0 {
		audiences := make([]string, 0, len(tokens))
		for _, token := range tokens {
			audiences = append(audiences, token.audience)
			volumes = append(volumes, scratchVolumes(token.name)...)
		}
		mint, err := b.inlinePolicy("task-mint-role-token", b.roles.task, pulumi.String(awsRoleTokenPolicy(audiences...)))
		if err != nil {
			return err
		}
		waits = append(waits, mint)
	}
	if exec != nil {
		waits = append(waits, exec)
	}
	waits = append(waits, filesAccess, bedrock)
	waits = append(waits, b.secretPolicies...)
	waits = append(waits, b.secretVersions...)
	migration, err := b.newMigration(volumes, waits)
	if err != nil {
		return err
	}
	afterMigration := pulumi.DependsOn([]pulumi.Resource{migration})
	var rule *lb.ListenerRule
	if l := args.Listener; l != nil {
		if rule, err = b.newTargetGroup(l, afterMigration); err != nil {
			return err
		}
	}
	serviceWaits := []pulumi.Resource{b.bootstrap, migration}
	serviceWaits = append(serviceWaits, b.network.egress()...)
	serviceWaits = append(serviceWaits, b.groupRules...)
	if b.mergeWindow != nil {
		serviceWaits = append(serviceWaits, b.mergeWindow.service)
	}
	logGroups := []dispatchAlarmLogGroup{{
		logs: logs, reportsSearchCoverage: s.serviceRoles.Worker == nil, writesBrokerCallerToken: legacyBrokerToken,
	}}
	if worker := s.serviceRoles.Worker; worker != nil {
		workerLogs, err := b.logGroup("worker-log-group", s.physical("worker"), 14, "-worker")
		if err != nil {
			return err
		}
		logGroups = append(logGroups, dispatchAlarmLogGroup{
			name: "worker", logs: workerLogs, reportsSearchCoverage: true, writesBrokerCallerToken: legacyBrokerToken,
		})
		service, err := b.newAppService("worker-", worker, workerLogs, volumes, waits, serviceWaits, nil)
		if err != nil {
			return err
		}
		serviceWaits = append(serviceWaits, service)
	}
	if args.Tailnet != nil {
		tailnet, err := newTailnetNodeState(b.ctx, s.name, b.tags, filesystemPlace{
			vpcId: b.vpcId, subnets: b.network.subnets, taskGroup: b.taskGroup,
		}, b.roles.task, b.child)
		if err != nil {
			return err
		}
		waits = append(waits, tailnet.write)
		volumes = append(volumes, tailnet.volume())
		serviceWaits = append(serviceWaits, tailnet.fs.ready()...)
	}
	b.service, err = b.newAppService("", s.serviceRoles.API, logs, volumes, waits, serviceWaits, rule)
	if err != nil {
		return err
	}
	if err := b.newPrivateDns(afterMigration); err != nil {
		return err
	}
	if err := b.newLogAlarms(logGroups); err != nil {
		return err
	}
	if len(tokens) > 0 {
		if err := b.newRoleTokenAlarm(); err != nil {
			return err
		}
	}
	return b.newServiceAlarms()
}

func (b *dispatchBuild) newTargetGroup(l *DispatchListenerArgs, dependency pulumi.ResourceOption) (*lb.ListenerRule, error) {
	s := b.s
	opts := append(slices.Clip(b.child), dependency)
	group, err := lb.NewTargetGroup(b.ctx, s.logical("target-group"), &lb.TargetGroupArgs{
		Name: pulumi.String(s.physical("tg")), TargetType: pulumi.String("ip"), Port: pulumi.Int(dispatchPort),
		Protocol: pulumi.String("HTTP"), VpcId: b.vpcId, DeregistrationDelay: pulumi.Int(30),
		HealthCheck: lb.TargetGroupHealthCheckArgs{
			Enabled: pulumi.Bool(true), HealthyThreshold: pulumi.Int(2), UnhealthyThreshold: pulumi.Int(3),
			Interval: pulumi.Int(30), Matcher: pulumi.String("200"), Path: pulumi.String("/readyz"),
			Port: pulumi.String(strconv.Itoa(dispatchPort)), Protocol: pulumi.String("HTTP"),
		},
		Stickiness: lb.TargetGroupStickinessArgs{Enabled: pulumi.Bool(true), Type: pulumi.String("lb_cookie"), CookieDuration: pulumi.Int(86400)},
		Tags:       b.tags(""),
	}, opts...)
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
	}, opts...)
}

func (b *dispatchBuild) containerDefinitions(logs *cloudwatch.LogGroup, roleEnv map[string]string, primary, migrate bool) pulumi.StringOutput {
	s, args := b.s, b.args
	inputs := pulumi.StringMap{
		"logGroup": logs.Name, "natsUrl": args.NatsUrl, "credentials": b.credentials.Arn,
		"signingKey": b.secrets.signingKey, "agentToken": b.secrets.agentToken, "envoyUrl": args.EnvoyUrl,
		"envoyToken": args.EnvoyApiTokenSecretArn, "filesBucket": b.files.Bucket, "region": b.region,
	}
	maps.Copy(inputs, args.AppSettings.inputs())
	if b.mergeWindow != nil {
		inputs["mergeWindowUrl"] = b.mergeWindow.url
	}
	inputs["pushKey"] = b.secrets.pushKey
	for i, token := range args.LegionStateTokens {
		inputs[stateTokenSecretName(i)] = token.Secret
	}
	if args.NatsSeedSecretArn != nil {
		inputs["natsSeed"] = args.NatsSeedSecretArn
	}
	if args.SignIn != nil {
		inputs["issuer"] = args.SignIn.Issuer
		inputs["clientId"] = b.signInClient.ID().ToStringOutput()
		inputs["clientSecret"] = b.secrets.signInClientSecret
	}
	if args.GithubAppPemSecretArn != nil {
		inputs["appPem"] = b.secrets.appPem
	}
	if br := args.Broker; br != nil && !br.AwsRoleToken {
		inputs["eksName"], inputs["eksEndpoint"], inputs["eksCa"] = br.EksClusterName, br.EksClusterEndpoint, br.EksClusterCaData
	}
	if primary && !migrate && args.Tailnet != nil {
		inputs["tailnetSecret"] = args.Tailnet.ClientSecretArn
	}
	if es := args.EventStore; es != nil {
		inputs["eventStoreUrl"], inputs["eventStoreUser"], inputs["eventStorePassword"] = es.Url, es.SchemaUser, es.SchemaPasswordSecretArn
		if es.ReadUser != nil {
			inputs["eventStoreReadUser"], inputs["eventStoreReadPassword"] = es.ReadUser, es.ReadPasswordSecretArn
		}
	}
	return inputs.ToStringMapOutput().ApplyT(func(v map[string]string) (string, error) {
		var missing []string
		str := func(name string) string {
			value, ok := v[name]
			if !ok {
				missing = append(missing, name)
			}
			return value
		}
		group, region := str("logGroup"), str("region")
		env := []core.Object{
			environment("HOME", "/home/envoy"),
			environment("DISPATCH_LISTEN_HOST", "0.0.0.0"),
			environment("DISPATCH_PORT", strconv.Itoa(dispatchPort)),
			environment("DISPATCH_IDENTITY", "cookie"),
			environment("DISPATCH_MIGRATE_STEP", "on"),
		}
		appEnv, appSecrets, err := b.appSettings(v)
		if err != nil {
			return "", err
		}
		env = append(env, appEnv...)
		for _, name := range slices.Sorted(maps.Keys(roleEnv)) {
			env = append(env, environment(name, roleEnv[name]))
		}
		if primary && !migrate {
			env = append(env, dispatchFrontDoorProxyEnvironment(args)...)
		}
		if args.ProjectOwnerFallback != "" {
			env = append(env, environment(core.EnvDispatchProjectOwnerFallback, args.ProjectOwnerFallback))
		}
		if args.SignIn != nil {
			env = append(env,
				environment("DISPATCH_SIGNIN_ISSUER", str("issuer")),
				environment("DISPATCH_SIGNIN_CLIENT_ID", str("clientId")),
				environment("DISPATCH_SIGNIN_GROUP", args.SignIn.Group))
		}
		if args.WebDist != "" {
			env = append(env, environment("DISPATCH_WEB_DIST", args.WebDist))
		}
		env = append(env,
			environment("DISPATCH_FILE_STORE_BUCKET", str("filesBucket")),
			environment(core.EnvDispatchServerURL, s.publicURL),
			environment(core.EnvNATSURLs, strings.ReplaceAll(str("natsUrl"), ",", "%2C")),
			environment("ENVOY_URL", str("envoyUrl")),
			environment("ENVOY_ALLOW_REMOTE_NATS", "1"))
		if args.OwnReplyInbox {
			env = append(env, environment("ENVOY_MACHINE_ID", s.name))
		}
		reads := args.EventStore != nil && args.EventStore.ReadUser != nil
		if args.EventStore != nil {
			storeURL, storeUser := str("eventStoreUrl"), str("eventStoreUser")
			var readUser *string
			if reads {
				user := str("eventStoreReadUser")
				readUser = &user
			}
			if err := refuseEventStoreValues(storeURL, storeUser, readUser); err != nil {
				return "", fmt.Errorf("%s %s: %w", dispatchType, s.name, err)
			}
			env = append(env,
				environment("DISPATCH_CLICKHOUSE_URL", storeURL),
				environment("DISPATCH_CLICKHOUSE_SCHEMA_USER", storeUser))
			if reads {
				env = append(env, environment("DISPATCH_CLICKHOUSE_READ_USER", *readUser))
			}
		}
		mounts := []core.Object{}
		if len(args.LegionStateTokens) > 0 {
			dir := core.DispatchLegionStateTokenDir
			env = append(env,
				environment("DISPATCH_LEGION_STATE_TOKEN_DIR", dir),
				environment("DISPATCH_LEGION_STATE_TOKEN_URLS", s.legionStateTokenURLs))
			mounts = append(mounts, mountAt(dispatchStateTokensContainer, dir, true))
		}
		if br := args.Broker; br != nil {
			env = append(env, environment("DISPATCH_AGENT_SECRETS_URL", br.Url))
			if !br.AwsRoleToken {
				env = append(env, environment("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", brokerCallerTokenFile))
				mounts = append(mounts, mountAt(brokerCallerContainer, brokerCallerTokenDir, true))
			}
		}
		tokens := b.awsRoleTokens()
		var dependencies []core.Object
		for _, token := range tokens {
			if token.setting != "" {
				env = append(env, environment(token.setting, path.Join(token.directory, "token")))
			}
			mounts = append(mounts, mountAt(token.name, token.directory, true))
			dependencies = append(dependencies, core.Object{{Key: "containerName", Value: token.name}, {Key: "condition", Value: "HEALTHY"}})
		}
		secrets := []core.Object{
			secretFrom("DATABASE_URL", str("credentials")+":database_url::"),
			secretFrom("DISPATCH_SIGNING_KEY", str("signingKey")),
			secretFrom("DISPATCH_PUSH_VAPID_KEY", str("pushKey")),
		}
		secrets = append(secrets, appSecrets...)
		if args.SignIn != nil {
			secrets = append(secrets, secretFrom("DISPATCH_SIGNIN_CLIENT_SECRET", str("clientSecret")))
		}
		secrets = append(secrets, secretFrom("DISPATCH_AGENT_TOKEN", str("agentToken")), secretFrom("ENVOY_TOKEN", str("envoyToken")))
		if args.NatsSeedSecretArn != nil {
			secrets = append(secrets, secretFrom(core.EnvNATSSeed, str("natsSeed")))
		}
		if args.GithubAppPemSecretArn != nil {
			secrets = append(secrets, secretFrom("DISPATCH_APP_PEM_B64", str("appPem")))
		}
		if args.EventStore != nil {
			secrets = append(secrets, secretFrom("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", str("eventStorePassword")))
		}
		if reads {
			secrets = append(secrets, secretFrom("DISPATCH_CLICKHOUSE_READ_PASSWORD", str("eventStoreReadPassword")))
		}
		containers := []core.Object{{
			{Key: "name", Value: s.name},
			{Key: "image", Value: args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-dispatch"}},
			{Key: "logConfiguration", Value: awslogs(group, region, s.name)},
			{Key: "environment", Value: env},
			{Key: "mountPoints", Value: mounts},
			{Key: "secrets", Value: secrets},
		}}
		if len(args.LegionStateTokens) > 0 {
			dependencies = append(dependencies, core.Object{{Key: "containerName", Value: dispatchStateTokensContainer}, {Key: "condition", Value: "SUCCESS"}})
			containers = append(containers, b.stateTokenWriter(region, group, str))
		}
		if len(dependencies) > 0 {
			containers[0] = append(containers[0], core.Field{Key: "dependsOn", Value: dependencies})
		}
		var tokenMounts []roleTokenMount
		for _, token := range tokens {
			containers = append(containers, token.writer(args.Image, region, group))
			tokenMounts = append(tokenMounts, roleTokenMount{token.name, token.directory})
		}
		if !migrate && len(tokenMounts) > 0 {
			containers = append(containers, awsRoleTokenMonitor(args.Image, region, group, s.logical("role-token-monitor"),
				s.metricNamespace, cmp.Or(args.Environment, s.base), tokenMounts))
		}
		if migrate {
			containers[0] = append(containers[0], core.Field{Key: "command", Value: []string{"migrate"}})
		} else {
			probe := core.Object{
				{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://$(hostname -i | cut -d' ' -f1):" + strconv.Itoa(dispatchPort) + "/readyz || exit 1"}},
				{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 300},
			}
			containers[0] = append(containers[0], core.Object{
				{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: dispatchPort}, {Key: "protocol", Value: "tcp"}}}},
				{Key: "healthCheck", Value: probe},
				{Key: "stopTimeout", Value: 90},
			}...)
			containers[0] = append(containers[0], rendering.EcsExecLabels(args.EcsExec)...)
		}
		if br := args.Broker; br != nil && !br.AwsRoleToken {
			containers = append(containers, core.Object{
				{Key: "name", Value: brokerCallerContainer},
				{Key: "image", Value: awsCliImage},
				{Key: "essential", Value: false},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
				{Key: "command", Value: []string{brokerCallerTokenLoop}},
				{Key: "memory", Value: 256},
				{Key: "environment", Value: []core.Object{
					environment("AWS_REGION", region),
					environment("EKS_CLUSTER_NAME", str("eksName")),
					environment("EKS_CLUSTER_ENDPOINT", str("eksEndpoint")),
					environment("EKS_CLUSTER_CA_DATA", str("eksCa")),
					environment("TOKEN_NAMESPACE", br.Namespace),
					environment("TOKEN_SERVICE_ACCOUNT", br.ServiceAccount),
					environment("TOKEN_AUDIENCE", br.Audience),
					environment("TOKEN_SECONDS", "3600"),
					environment("TOKEN_DIR", brokerCallerTokenDir),
					environment("REFRESH_SECONDS", "600"),
					environment("RETRY_SECONDS", "30"),
				}},
				{Key: "mountPoints", Value: []core.Object{mountAt(brokerCallerContainer, brokerCallerTokenDir, false)}},
				{Key: "logConfiguration", Value: awslogs(group, region, brokerCallerContainer)},
			})
		}
		if t := args.Tailnet; primary && !migrate && t != nil {
			containers = append(containers, tailnetSidecar(t.Image, t.Tags, t.Hostname, str("tailnetSecret"), group, region, dispatchPort))
		}
		if len(missing) > 0 {
			return "", fmt.Errorf("%s: Dispatch's containers read %v, which the component resolved none of", dispatchType, missing)
		}
		return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true}), nil
	}).(pulumi.StringOutput)
}

func tailnetSidecar(image string, tags []string, hostname, secretArn, group, region string, port int) core.Object {
	serve := `{"TCP":{"443":{"HTTPS":true}},"Web":{"${TS_CERT_DOMAIN}:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:` + strconv.Itoa(port) + `"}}}}}`
	script := strings.Join([]string{
		"set -eu;",
		"mkdir -p /tmp/ts;",
		"echo '" + serve + "' > /tmp/ts/serve.json;",
		`export TS_AUTHKEY="${TS_OAUTH_SECRET}?ephemeral=false&preauthorized=true";`,
		"unset TS_OAUTH_SECRET;",
		"exec /usr/local/bin/containerboot",
	}, " ")
	return core.Object{
		{Key: "name", Value: "tailscale-sidecar"},
		{Key: "image", Value: image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "command", Value: []string{script}},
		{Key: "environment", Value: []core.Object{
			environment("TS_HOSTNAME", hostname),
			environment("TS_USERSPACE", "true"),
			environment("TS_STATE_DIR", tailnetStateDir),
			environment("TS_SERVE_CONFIG", "/tmp/ts/serve.json"),
			environment("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(tags, ",")),
			environment("TS_AUTH_ONCE", "true"),
		}},
		{Key: "secrets", Value: []core.Object{secretFrom("TS_OAUTH_SECRET", secretArn)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(tailnetStateVolume, tailnetStateDir, false)}},
		{Key: "logConfiguration", Value: awslogs(group, region, "tailscale-sidecar")},
	}
}

func (b *dispatchBuild) newPrivateDns(dependencies ...pulumi.ResourceOption) error {
	p, l := b.args.PrivateDns, b.args.Listener
	if p == nil {
		return nil
	}
	opts := append(slices.Clip(b.child), dependencies...)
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
	}, opts...)
	if err != nil {
		return err
	}
	_, err = servicediscovery.NewInstance(b.ctx, logical+"-instance", &servicediscovery.InstanceArgs{
		InstanceId: pulumi.String(label), ServiceId: service.ID(),
		Attributes: pulumi.StringMap{"AWS_ALIAS_DNS_NAME": l.LoadBalancerDnsName},
	}, opts...)
	return err
}

func (b *dispatchBuild) newRoleTokenAlarm() error {
	s := b.s
	const part = "role-token-stale"
	return b.alarm(part, &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical(part)),
		AlarmDescription: pulumi.String("A Dispatch task lacks a current AWS role token. Check the token writers in /ecs/" +
			s.physical("") + " and the worker log group, if configured, for Security Token Service or file errors."),
		Namespace: pulumi.String(s.metricNamespace), MetricName: pulumi.String(roleTokenFreshMetric),
		Dimensions: pulumi.StringMap{"Environment": pulumi.String(cmp.Or(b.args.Environment, s.base))},
		Statistic:  pulumi.String("Minimum"), Period: pulumi.Int(60), EvaluationPeriods: pulumi.Int(3), DatapointsToAlarm: pulumi.Int(3),
		Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
	})
}

func (b *dispatchBuild) newServiceAlarms() error {
	s := b.s
	logGroup := "/ecs/" + s.physical("")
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
		AlarmDescription: pulumi.String("A Dispatch target is failing the load balancer's /readyz check. " +
			"Read the missing prerequisites in the readiness response, the ECS service events and " + logGroup + "."),
		Namespace: pulumi.String("AWS/ApplicationELB"), MetricName: pulumi.String("UnHealthyHostCount"), Dimensions: dimensions,
		Statistic: pulumi.String("Maximum"), Period: pulumi.Int(60), EvaluationPeriods: pulumi.Int(2), DatapointsToAlarm: pulumi.Int(1),
		Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"), TreatMissingData: pulumi.String("notBreaching"),
	}); err != nil {
		return err
	}
	return b.alarm("no-healthy-targets", &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical("no-healthy-targets")),
		AlarmDescription: pulumi.String("Dispatch has no healthy targets. HealthyHostCount is below 1 for three consecutive minutes. " +
			"Missing data also counts as breaching when the target group is empty. Read the ECS service events, stopped task reasons and " + logGroup + "."),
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
