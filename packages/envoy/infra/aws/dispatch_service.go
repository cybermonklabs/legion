package aws

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

const (
	dispatchExecutable      = "/usr/local/bin/envoy-dispatch"
	brokerCallerContainer   = "broker-caller"
	tailnetStateVolume      = "tsnet-state"
	tailnetStateDir         = "/var/lib/tailscale"
	brokerCallerTokenDir    = "/run/dispatch-broker-caller"
	brokerCallerTokenFile   = brokerCallerTokenDir + "/token"
	dispatchAirlockTokenDir = "/run/dispatch-airlock"
	dispatchAirlockCAFile   = "/home/envoy/.config/legion/airlock/ca.pem"
	dispatchAirlockCAEnv    = "DISPATCH_AIRLOCK_CA_PEM"
	dispatchNatsToken       = "dispatch-nats-token"
	dispatchNatsTokenDir    = "/var/run/secrets/envoy-nats"
	dispatchNatsTokenFile   = dispatchNatsTokenDir + "/token"
)

const dispatchProbeRecoverySeconds = 2 * 60

type dispatchTargetGroup struct {
	arn, arnSuffix pulumi.StringOutput
}

func checkDispatchAirlockInputs(a *DispatchAirlockArgs) error {
	for _, field := range []brokerRuntimeInput{
		{"airlock.brokerUrl", a.BrokerUrl, checkDispatchAirlockOrigin("airlock.brokerUrl")},
		{"airlock.proxyUrl", a.ProxyUrl, checkDispatchAirlockOrigin("airlock.proxyUrl")},
		{"airlock.caCertificateSecretArn", a.CaCertificateSecretArn, checkBrokerSecretARN("airlock.caCertificateSecretArn")},
		{"airlock.caCertificateKmsKeyArn", a.CaCertificateKmsKeyArn, checkDispatchAirlockKey},
	} {
		if err := checkPlainString(field.input, field.check); err != nil {
			return err
		}
	}
	key, keyKnown := a.CaCertificateKmsKeyArn.(pulumi.String)
	secret, secretKnown := a.CaCertificateSecretArn.(pulumi.String)
	if keyKnown && secretKnown {
		return checkDispatchAirlockKeyLocation(string(key), string(secret))
	}
	return nil
}

func checkDispatchAirlockOrigin(field string) func(string) error {
	return func(value string) error {
		_, err := dispatchAirlockOrigin(field, value)
		return err
	}
}

func checkDispatchAirlockKey(key string) error {
	const field = "airlock.caCertificateKmsKeyArn"
	if err := checkBrokerFileKeyARN(key); err != nil {
		return core.InputErrorf(field, "%s must name the full ARN of the certificate secret's KMS key", field)
	}
	return nil
}

func checkDispatchAirlockKeyLocation(key, secret string) error {
	keyParts, secretParts := strings.SplitN(key, ":", 6), strings.SplitN(secret, ":", 6)
	if keyParts[1] != secretParts[1] || keyParts[3] != secretParts[3] {
		const field = "airlock.caCertificateKmsKeyArn"
		return core.InputErrorf(field, "%s must use the same AWS partition and region as airlock.caCertificateSecretArn", field)
	}
	return nil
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
	if b.roles.task, err = b.newTaskRole(dispatchTaskRole, ""); err != nil {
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
	var airlockCertificate pulumi.StringInput
	if a := args.Airlock; a != nil {
		airlockCertificate = checkedString(a.CaCertificateSecretArn, checkBrokerSecretARN("airlock.caCertificateSecretArn"))
		readArns = append(readArns, airlockCertificate)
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
	assetRead, err := b.inlinePolicy("task-asset-read", b.roles.task, b.assets.Arn.ApplyT(func(arn string) string {
		return policyDocument(allow("s3:ListBucket", arn), allow("s3:GetObject", arn+"/assets/*"))
	}).(pulumi.StringOutput))
	if err != nil {
		return err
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

	var rule *lb.ListenerRule
	if l := args.Listener; l != nil {
		if rule, err = b.newTargetGroup(l); err != nil {
			return err
		}
	}

	definitions := b.containerDefinitions(logs, airlockCertificate)
	volumes := ecs.TaskDefinitionVolumeArray{}
	if args.Broker != nil {
		volumes = append(volumes, scratchVolumes(brokerCallerContainer)...)
	}
	waits := []pulumi.Resource{attachment, read}
	if a := args.Airlock; a != nil {
		if a.CaCertificateKmsKeyArn != nil {
			key := checkedString(a.CaCertificateKmsKeyArn, checkDispatchAirlockKey)
			doc := pulumi.All(key, airlockCertificate).ApplyT(func(v []any) (string, error) {
				key, secret := v[0].(string), v[1].(string)
				if err := checkDispatchAirlockKeyLocation(key, secret); err != nil {
					return "", err
				}
				region := strings.SplitN(secret, ":", 6)[3]
				return policyDocument(secretsManagerDecrypt(region, key, secret)), nil
			}).(pulumi.StringOutput)
			decrypt, err := b.inlinePolicy("execution-airlock-decrypt", b.roles.execution, doc)
			if err != nil {
				return err
			}
			waits = append(waits, decrypt)
		}
		mint, err := b.inlinePolicy("task-airlock-mint-token", b.roles.task, pulumi.String(awsRoleTokenPolicy(strings.TrimSpace(a.Audience))))
		if err != nil {
			return err
		}
		waits = append(waits, mint)
		volumes = append(volumes, scratchVolumes(s.logical("airlock-token"))...)
	}
	if exec != nil {
		waits = append(waits, exec)
	}
	waits = append(waits, assetRead, filesAccess, bedrock)
	if args.NatsAudience != "" {
		mint, err := b.inlinePolicy("task-mint-role-tokens", b.roles.task, pulumi.String(awsRoleTokenPolicy(args.NatsAudience)))
		if err != nil {
			return err
		}
		waits = append(waits, mint)
		volumes = append(volumes, scratchVolumes(dispatchNatsToken)...)
	}
	waits = append(waits, b.secretPolicies...)
	var tailnetState *tailnetNodeState
	if args.Tailnet != nil {
		if tailnetState, err = newTailnetNodeState(b.ctx, s.name, b.tags, filesystemPlace{
			vpcId: b.vpcId, subnets: b.network.subnets, taskGroup: b.taskGroup,
		}, b.roles.task, b.child); err != nil {
			return err
		}
		waits = append(waits, tailnetState.write)
		volumes = append(volumes, tailnetState.volume())
	}
	task, err := b.fargateDefinition("task", fargateTask{
		family: s.physical(""), cpu: "1024", memory: "4096", executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.roles.task.Arn,
		containerDefinitions: definitions, tags: b.tags(""),
	}, volumes, waits, b.keptPolicies())
	if err != nil {
		return err
	}

	grace := core.DispatchStartupBudgetSeconds + dispatchProbeRecoverySeconds
	if args.NatsAudience != "" {
		grace += rendering.RoleTokenWaitSeconds
	}
	serviceArgs := &ecs.ServiceArgs{
		Cluster:                       b.cluster,
		TaskDefinition:                task.Arn,
		DesiredCount:                  pulumi.Int(1),
		LaunchType:                    pulumi.String("FARGATE"),
		EnableExecuteCommand:          pulumi.Bool(args.EcsExec),
		WaitForSteadyState:            pulumi.Bool(true),
		HealthCheckGracePeriodSeconds: pulumi.Int(grace),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: b.tags(""),
	}
	serviceWaits := []pulumi.Resource{b.assetCopy, b.bootstrap}
	if rule != nil {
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
	b.service, err = ecs.NewService(b.ctx, s.logical("service"), serviceArgs, withOpts(b.child,
		pulumi.DependsOn(serviceWaits),
		pulumi.IgnoreChanges([]string{"desiredCount"}),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "45m", Update: "45m"}),
	)...)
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

func (b *dispatchBuild) containerDefinitions(logs *cloudwatch.LogGroup, airlockCertificate pulumi.StringInput) pulumi.StringOutput {
	s, args := b.s, b.args
	inputs := pulumi.StringMap{
		"logGroup": logs.Name, "natsUrl": args.NatsUrl, "credentials": b.credentials.Arn,
		"signingKey": b.secrets.signingKey, "agentToken": b.secrets.agentToken, "envoyUrl": args.EnvoyUrl,
		"envoyToken": args.EnvoyApiTokenSecretArn, "filesBucket": b.files.Bucket, "region": b.region,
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
	if br := args.Broker; br != nil {
		inputs["eksName"], inputs["eksEndpoint"], inputs["eksCa"] = br.EksClusterName, br.EksClusterEndpoint, br.EksClusterCaData
	}
	if a := args.Airlock; a != nil {
		inputs["airlockBrokerUrl"] = a.BrokerUrl.ToStringOutput().ApplyT(func(value string) (string, error) {
			return dispatchAirlockOrigin("airlock.brokerUrl", value)
		}).(pulumi.StringOutput)
		inputs["airlockProxyUrl"] = a.ProxyUrl.ToStringOutput().ApplyT(func(value string) (string, error) {
			return dispatchAirlockOrigin("airlock.proxyUrl", value)
		}).(pulumi.StringOutput)
		inputs["airlockCertificate"] = airlockCertificate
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
		if args.GithubAppPemSecretArn != nil {
			env = append(env, environment("DISPATCH_APP_CLIENT_ID", args.GithubAppClientId))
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
		if s.nativeNATSURLs != "" {
			env = append(env, environment(core.EnvDispatchNativeNATSURLs, s.nativeNATSURLs))
		}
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
		if br := args.Broker; br != nil {
			env = append(env,
				environment("DISPATCH_AGENT_SECRETS_URL", br.Url),
				environment("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", brokerCallerTokenFile))
			mounts = append(mounts, mountAt(brokerCallerContainer, brokerCallerTokenDir, true))
		}
		entryPoint, command := []string{dispatchExecutable}, []string(nil)
		if args.NatsAudience != "" {
			if err := core.RefuseNATSURLLogin("natsUrl", "natsUrl", str("natsUrl")); err != nil {
				return "", fmt.Errorf("%s %s: %w", dispatchType, s.name, err)
			}
			env = append(env, environment(core.EnvNATSServiceTokenFile, dispatchNatsTokenFile))
			mounts = append(mounts, mountAt(dispatchNatsToken, dispatchNatsTokenDir, true))
			entryPoint, command = rendering.StartAfterRoleTokens(dispatchExecutable, dispatchNatsTokenFile)
		}
		secrets := []core.Object{
			secretFrom("DATABASE_URL", str("credentials")+":database_url::"),
			secretFrom("DISPATCH_SIGNING_KEY", str("signingKey")),
		}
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
		var airlockTokenContainer string
		if args.Airlock != nil {
			airlockTokenContainer = s.logical("airlock-token")
			env = append(env,
				environment("DISPATCH_BROKER_URL", str("airlockBrokerUrl")),
				environment("DISPATCH_BROKER_PROXY_URL", str("airlockProxyUrl")),
				environment("DISPATCH_BROKER_CA_FILE", dispatchAirlockCAFile),
				environment("DISPATCH_BROKER_AWS_TOKEN_FILE", dispatchAirlockTokenDir+"/token"),
			)
			mounts = append(mounts, mountAt(airlockTokenContainer, dispatchAirlockTokenDir, true))
			secrets = append(secrets, secretFrom(dispatchAirlockCAEnv, str("airlockCertificate")))
			if command == nil {
				command = []string{"exec " + dispatchExecutable}
			}
			entryPoint, command[0] = []string{"/bin/sh", "-ec"}, dispatchAirlockCABootstrap+command[0]
		}
		containers := []core.Object{{
			{Key: "name", Value: s.name},
			{Key: "image", Value: args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: entryPoint},
			{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: dispatchPort}, {Key: "protocol", Value: "tcp"}}}},
			{Key: "environment", Value: env},
			{Key: "mountPoints", Value: mounts},
			{Key: "secrets", Value: secrets},
			{Key: "healthCheck", Value: core.Object{
				{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://$(hostname -i | cut -d' ' -f1):" + strconv.Itoa(dispatchPort) + "/livez || exit 1"}},
				{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 300},
			}},
			{Key: "logConfiguration", Value: awslogs(group, region, s.name)},
		}}
		containers[0] = append(containers[0], rendering.EcsExecLabels(args.EcsExec)...)
		if command != nil {
			containers[0] = append(containers[0], core.Field{Key: "command", Value: command})
		}
		if a := args.Airlock; a != nil {
			containers = append(containers, awsRoleTokenSidecar(args.Image, region, group, airlockTokenContainer,
				dispatchAirlockTokenDir, strings.TrimSpace(a.Audience)))
			containers = append(containers, awsRoleTokenMonitor(args.Image, region, group, s.logical("role-token-monitor"),
				s.metricNamespace, cmp.Or(args.Environment, s.base), []roleTokenMount{{airlockTokenContainer, dispatchAirlockTokenDir}}))
		}
		if args.NatsAudience != "" {
			containers = append(containers, awsRoleTokenWriter(args.Image, region, group, dispatchNatsToken, dispatchNatsTokenDir, args.NatsAudience, true))
		}
		if br := args.Broker; br != nil {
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
		if t := args.Tailnet; t != nil {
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
	for _, a := range alarms {
		f := filters[0]
		for len(filters) > 0 && filters[0].MetricName == f.MetricName {
			if err := newMetricFilter(b.ctx, filters[0], logs.Name, b.child); err != nil {
				return err
			}
			filters = filters[1:]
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
	if b.args.Airlock != nil {
		const part = "airlock-token-stale"
		if err := b.alarm(part, &cloudwatch.MetricAlarmArgs{
			Name: pulumi.String(s.physical(part)),
			AlarmDescription: pulumi.String("A Dispatch task lacks a current AWS role token for Airlock calls. Check the Airlock token writer in " +
				logGroup + " for STS or file errors."),
			Namespace:  pulumi.String(s.metricNamespace),
			MetricName: pulumi.String(roleTokenFreshMetric),
			Dimensions: pulumi.StringMap{
				"Environment": pulumi.String(cmp.Or(b.args.Environment, s.base)),
			},
			Statistic: pulumi.String("Minimum"), Period: pulumi.Int(60), EvaluationPeriods: pulumi.Int(3), DatapointsToAlarm: pulumi.Int(3),
			Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
		}); err != nil {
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
		AlarmDescription: pulumi.String("The Dispatch target is failing its health check, `/healthz`, which answers 503 when the database is unreachable (`\"db\":false`), while the NATS server has not answered a starting task's subscription to the outbox's inbox (`\"outbox_inbox\":\"pending\"`), or when it refuses that subscription (`outbox_inbox_refused`: Dispatch's NATS grant lacks its reply-prefix row, and the outbox sends nothing), or the task is not serving; read " +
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
