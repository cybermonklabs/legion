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

// The broker-caller container: its name, where it writes its token and the line each write logs;
// and the tailnet sidecar's state volume and the directory it mounts at.
const (
	brokerCallerContainer   = "broker-caller"
	tailnetStateVolume      = "tsnet-state"
	tailnetStateDir         = "/var/lib/tailscale"
	brokerCallerTokenDir    = "/run/dispatch-broker-caller"
	brokerCallerTokenFile   = brokerCallerTokenDir + "/token"
	brokerCallerWrittenLine = "dispatch-broker-caller: token written"
)

// dispatchTargetGroup is the listener's target group: its ARN and its CloudWatch dimension.
type dispatchTargetGroup struct {
	arn, arnSuffix pulumi.StringOutput
}

// newService registers what Dispatch serves from: its log group, its task role's policies, its
// task definition, the census that must pass before the service moves to it, the way in (the
// listener's target group and rule, or the tailnet sidecar), the service, the Command that starts
// it when someone scaled it to zero, Cloud Map's alias, and the alarms on its logs and targets.
func (b *dispatchBuild) newService() error {
	s, args := b.s, b.args
	if !s.startService {
		// Everything that runs Dispatch's own task, or watches it, waits for startService.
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
	if args.GithubAppPemSecretArn != nil {
		readArns = append(readArns, b.secrets.appPem)
	}
	if args.Tailnet != nil {
		readArns = append(readArns, args.Tailnet.ClientSecretArn)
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
	exec, err := b.inlinePolicy("task-ecs-exec-session", b.roles.task, pulumi.String(ecsExecPolicy))
	if err != nil {
		return err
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
	// Meaning search embeds through Bedrock's US cross-region inference profile for Cohere Embed v4:
	// the profile and the model in each region it routes to.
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

	definitions := b.containerDefinitions(logs)
	volumes := ecs.TaskDefinitionVolumeArray{}
	if args.Broker != nil {
		volumes = append(volumes, scratchVolumes(brokerCallerContainer)...)
	}
	waits := append([]pulumi.Resource{attachment, read, exec, assetRead, filesAccess, bedrock}, b.secretPolicies...)
	var tailnetState *fileSystem
	if args.Tailnet != nil {
		// The sidecar's node state, so the node keeps its name, and with it tailnet.dnsName, across
		// tasks and deploys. containerboot runs as root.
		if tailnetState, err = newFileSystem(b.ctx, s.name, "tsnet-efs", b.tags("-tsnet"), filesystemPlace{
			vpcId: b.vpcId, subnets: b.network.subnets, taskGroup: b.taskGroup,
		}, b.child, fileSystemShape{
			groupDescription: "EFS mount targets for " + s.name + " tsnet state",
			groupTags:        b.tags("-tsnet-efs"),
			ruleNames:        [2]string{s.logical("tsnet-efs-ingress"), s.logical("tsnet-nfs-egress")},
			owner:            0,
			root:             "/tsnet-state",
			permissions:      "700",
			accessPointTags:  b.tags("-tsnet-ap"),
		}); err != nil {
			return err
		}
		write, err := b.inlinePolicy("task-tsnet-efs-write", b.roles.task, tailnetState.fileSystem.Arn.ApplyT(func(arn string) string {
			return efsWritePolicy([]string{arn})
		}).(pulumi.StringOutput))
		if err != nil {
			return err
		}
		waits = append(waits, write)
		volumes = append(volumes, tailnetState.volume(tailnetStateVolume))
	}
	task, err := b.fargateDefinition("task", fargateTask{
		family: s.physical(""), cpu: "1024", memory: "4096", executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.roles.task.Arn,
		containerDefinitions: definitions, tags: b.tags(""),
	}, volumes, waits, b.keptPolicies())
	if err != nil {
		return err
	}

	if err := b.newCensus(attachment, read); err != nil {
		return err
	}

	serviceArgs := &ecs.ServiceArgs{
		Cluster:              b.cluster,
		TaskDefinition:       task.Arn,
		DesiredCount:         pulumi.Int(1),
		LaunchType:           pulumi.String("FARGATE"),
		EnableExecuteCommand: pulumi.Bool(true),
		WaitForSteadyState:   pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: b.tags(""),
	}
	serviceWaits := []pulumi.Resource{b.assetCopy, b.census, b.bootstrap}
	if rule != nil {
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(120)
		serviceArgs.LoadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: b.targetGroup.arn, ContainerName: pulumi.String(s.name), ContainerPort: pulumi.Int(dispatchPort),
		}}
		serviceWaits = append(serviceWaits, rule)
	}
	if tailnetState != nil {
		// One task at a time, so the node the new task starts is the one the old task stopped
		// being, under the same name, rather than a second node that takes a suffixed name.
		serviceArgs.DeploymentMaximumPercent = pulumi.Int(100)
		serviceArgs.DeploymentMinimumHealthyPercent = pulumi.Int(0)
		serviceWaits = append(serviceWaits, tailnetState.ready()...)
	}
	serviceWaits = append(serviceWaits, b.network.egress()...)
	serviceWaits = append(serviceWaits, b.groupRules...)
	b.service, err = ecs.NewService(b.ctx, s.logical("service"), serviceArgs, withOpts(b.child,
		pulumi.DependsOn(serviceWaits),
		pulumi.IgnoreChanges([]string{"desiredCount"}),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}),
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
	// A new credentials version is a new password, which the bootstrap sets on the login, so the
	// tasks that run must start again to read it. The Command's create does nothing: a deployment
	// made new, or adopted, already runs tasks that read the version it applies. Only a later
	// version changes update's script, and the apply runs that script once the bootstrap has run.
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

// newTargetGroup registers <name>-target-group, the targets behind the listener with sticky
// sessions, so a page's HTML and its chunks come from one build during a rollout, and
// <name>-listener-rule forwarding the hostname to it.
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

// newCensus registers the pre-deploy census: <name>-census-task, the image's own `envoy-dispatch
// census` against the database under the service's execution role, and <name>-census, which runs it
// on every change of the task definition and fails the apply when it refuses, before the service
// moves (with censusReportOnly, a refusal passes while no Dispatch task runs).
func (b *dispatchBuild) newCensus(attachment, read pulumi.Resource) error {
	s := b.s
	logs, err := b.logGroup("census-log-group", s.physical("census"), 14, "-census")
	if err != nil {
		return err
	}
	container := s.logical("census")
	definitions := pulumi.All(logs.Name, b.credentials.Arn, b.region).ApplyT(func(v []any) string {
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: container},
			{Key: "image", Value: b.args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-dispatch"}},
			{Key: "command", Value: []string{"census"}},
			{Key: "secrets", Value: databaseURLSecret(v[1].(string))},
			{Key: "logConfiguration", Value: awslogs(v[0].(string), v[2].(string), container)},
		}}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	before := append(append([]pulumi.Resource{attachment, read}, b.secretPolicies...), b.bootstrap)
	task, err := b.fargateDefinition("census-task", fargateTask{
		family: s.physical("census"), cpu: "256", memory: "512", executionRoleArn: b.roles.execution.Arn,
		containerDefinitions: definitions, tags: b.tags("-census"),
	}, nil, before, b.keptPolicies())
	if err != nil {
		return err
	}
	t := onceTask{containerName: container, printLog: true}
	if b.args.CensusReportOnly {
		t.passing = &passingExit{}
	}
	b.census, err = b.runOnce("census", task, logs, t, "15m", pulumi.Array{task.Arn},
		pulumi.DependsOn(append([]pulumi.Resource{task}, before...)), b.keptPolicies())
	return err
}

// containerDefinitions are Dispatch's task's containers: Dispatch itself; with broker, the
// broker-caller; with tailnet, the Tailscale sidecar that serves it on the tailnet.
func (b *dispatchBuild) containerDefinitions(logs *cloudwatch.LogGroup) pulumi.StringOutput {
	s, args := b.s, b.args
	// Every value the containers read from another resource, by name. A name the renderer reads and
	// this map does not hold stops the preview, rather than render another value in its place.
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
		config := core.PyJSON(core.Object{
			{Key: "dispatch", Value: core.Object{{Key: "enabled", Value: true}, {Key: "serverUrl", Value: s.publicURL}}},
			{Key: "envoy", Value: core.Object{{Key: "enabled", Value: true}, {Key: "natsUrls", Value: []string{str("natsUrl")}}}},
		}, core.PyJSONOptions{EnsureASCII: true})
		env = append(env,
			environment("DISPATCH_FILE_STORE_BUCKET", str("filesBucket")),
			environment("DISPATCH_LEGION_ENVOY_CONFIG", config),
			environment("ENVOY_URL", str("envoyUrl")),
			environment("ENVOY_ALLOW_REMOTE_NATS", "1"))
		mounts := []core.Object{}
		if br := args.Broker; br != nil {
			env = append(env,
				environment("DISPATCH_AGENT_SECRETS_URL", br.Url),
				environment("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", brokerCallerTokenFile))
			mounts = append(mounts, mountAt(brokerCallerContainer, brokerCallerTokenDir, true))
		}
		secrets := []core.Object{
			secretFrom("DATABASE_URL", str("credentials")+":database_url::"),
			secretFrom("DISPATCH_SIGNING_KEY", str("signingKey")),
		}
		if args.SignIn != nil {
			secrets = append(secrets, secretFrom("DISPATCH_SIGNIN_CLIENT_SECRET", str("clientSecret")))
		}
		secrets = append(secrets, secretFrom("DISPATCH_AGENT_TOKEN", str("agentToken")), secretFrom("ENVOY_TOKEN", str("envoyToken")))
		if args.GithubAppPemSecretArn != nil {
			secrets = append(secrets, secretFrom("DISPATCH_APP_PEM_B64", str("appPem")))
		}
		containers := []core.Object{{
			{Key: "name", Value: s.name},
			{Key: "image", Value: args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{dispatchConfigBootstrap}},
			{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: dispatchPort}, {Key: "protocol", Value: "tcp"}}}},
			{Key: "environment", Value: env},
			{Key: "mountPoints", Value: mounts},
			{Key: "secrets", Value: secrets},
			{Key: "healthCheck", Value: core.Object{
				{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://$(hostname -i | cut -d' ' -f1):" + strconv.Itoa(dispatchPort) + "/healthz || exit 1"}},
				{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 30},
			}},
			{Key: "logConfiguration", Value: awslogs(group, region, s.name)},
		}}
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
			containers = append(containers, tailnetSidecar(t, str("tailnetSecret"), group, region))
		}
		if len(missing) > 0 {
			return "", fmt.Errorf("%s: Dispatch's containers read %v, which the component resolved none of", dispatchType, missing)
		}
		return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true}), nil
	}).(pulumi.StringOutput)
}

// tailnetSidecar serves Dispatch on the tailnet: containerboot joins once as hostname with the
// OAuth client's preauthorized key, as a node that outlives its task, keeping its state on the
// tsnet-state volume, and serves HTTPS at its MagicDNS name, proxied to Dispatch's port in the task.
func tailnetSidecar(t *DispatchTailnetArgs, secretArn, group, region string) core.Object {
	serve := `{"TCP":{"443":{"HTTPS":true}},"Web":{"${TS_CERT_DOMAIN}:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:` + strconv.Itoa(dispatchPort) + `"}}}}}`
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
		{Key: "image", Value: t.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "command", Value: []string{script}},
		{Key: "environment", Value: []core.Object{
			environment("TS_HOSTNAME", t.Hostname),
			environment("TS_USERSPACE", "true"),
			environment("TS_STATE_DIR", tailnetStateDir),
			environment("TS_SERVE_CONFIG", "/tmp/ts/serve.json"),
			environment("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(t.Tags, ",")),
			environment("TS_AUTH_ONCE", "true"),
		}},
		{Key: "secrets", Value: []core.Object{secretFrom("TS_OAUTH_SECRET", secretArn)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(tailnetStateVolume, tailnetStateDir, false)}},
		{Key: "logConfiguration", Value: awslogs(group, region, "tailscale-sidecar")},
	}
}

// newPrivateDns registers, with privateDns, the Cloud Map service named the hostname's first label
// in the operator's namespace and its instance aliasing the listener's load balancer.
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

// logAlarm is one Dispatch log line that pages: its filter's part and pattern, its metric, its
// alarm's part and description, and how the alarm reads the metric.
type logAlarm struct {
	filter, pattern, metric, alarm, description string
	period, evaluations, datapoints             int
	operator, missing                           string
}

// newAlarms registers the filters and alarms on Dispatch's log lines and, behind a listener, on its
// targets' health.
func (b *dispatchBuild) newAlarms(logs *cloudwatch.LogGroup) error {
	s := b.s
	logGroup := "/ecs/" + s.physical("")
	alarms := []logAlarm{
		{
			filter:  "stream-subject-dropped-filter",
			pattern: "[t, l=%^level=WARN$%, m=%^msg=.envoy$%, w2=nats, w3=stream, w4=subject, w5=replaced, w6=by, w7=an, w8=overlapping, w9=one*, ...]",
			metric:  "StreamSubjectsDropped", alarm: "stream-subject-dropped",
			description: "A Dispatch start dropped another deployment's `ENVOY_NOTIFICATIONS` subject because it overlaps one of its own (`envoy nats stream subject replaced by an overlapping one`) — that deployment receives nothing on the dropped subject until it starts again; read " + logGroup + " for the dropped and kept subjects, then reconcile the subject lists across the deployments.",
			period:      300, evaluations: 1, operator: "GreaterThanOrEqualToThreshold", missing: "notBreaching",
		},
		{
			filter:  "nested-pool-acquire-filter",
			pattern: "[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second, w3=pooled, w4=connection, w5=requested, w6=while, w7=one, w8=is, w9=held*, ...]",
			metric:  "NestedPoolAcquire", alarm: "nested-pool-acquire",
			description: "A Dispatch caller asked the shared connection pool for a second connection while holding one (`dispatch: second pooled connection requested while one is held`). That is the shape that wedged the pool on 2026-09-24: the second acquire waits for a connection only the callers queued behind the first one's lock can release. The pool guard refuses it rather than deadlocking, so this is a caller that still needs converting, not an outage in progress; read " + logGroup + " for the stack it logs and move that read onto the transaction it is already inside.",
			period:      300, evaluations: 1, operator: "GreaterThanOrEqualToThreshold", missing: "notBreaching",
		},
	}
	if b.args.Broker != nil {
		alarms = append(alarms, logAlarm{
			filter: "broker-caller-token-written-filter", pattern: `"` + brokerCallerWrittenLine + `"`,
			metric: "BrokerCallerTokenWritten", alarm: "broker-caller-token-stale",
			description: "Dispatch's `broker-caller` container wrote no ServiceAccount token for 30 minutes, so its calls to the agent-secrets broker fail once the last token expires (people cannot approve or list credential requests). Read " + logGroup + ", stream prefix `broker-caller`: `aws eks get-token failed` is the task role's credentials; HTTP 401 or 403 is the EKS access entry, the Role binding or the Legion daemon guard; a TokenRequest that did not complete is the network path to the cluster's endpoint; no lines at all means the container stopped (Dispatch keeps running without it) or Dispatch is stopped.",
			period:      900, evaluations: 2, datapoints: 2, operator: "LessThanThreshold", missing: "breaching",
		})
	}
	for _, a := range alarms {
		if err := newMetricFilter(b.ctx, rendering.MetricFilter{
			LogicalName: s.logical(a.filter), Pattern: a.pattern, MetricName: a.metric, MetricNamespace: s.metricNamespace,
		}, logs.Name, b.child); err != nil {
			return err
		}
		args := &cloudwatch.MetricAlarmArgs{
			Name: pulumi.String(s.physical(a.alarm)), AlarmDescription: pulumi.String(a.description),
			Namespace: pulumi.String(s.metricNamespace), MetricName: pulumi.String(a.metric), Statistic: pulumi.String("Sum"),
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

// alarm registers <name>-<part>, paging and clearing on the alarm topic.
func (b *dispatchBuild) alarm(part string, args *cloudwatch.MetricAlarmArgs) error {
	args.AlarmActions, args.OkActions, args.Tags = pulumi.Array{b.alarmTopic}, pulumi.Array{b.alarmTopic}, b.tags("")
	_, err := cloudwatch.NewMetricAlarm(b.ctx, b.s.logical(part), args, b.child...)
	return err
}
