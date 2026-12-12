package aws

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	// brokerPort is the port envoy-broker serves on in its task.
	brokerPort = 13380
	// The broker reads its sign-in client's secret only from a file: ECS injects it under a name
	// the broker does not read, and the start command moves it into the file and unsets it.
	brokerSignInSecretFile     = "/home/envoy/signin-client-secret"
	brokerSignInSecretVariable = "AGENT_SECRETS_SIGNIN_CLIENT_SECRET"
	brokerStartWithSignIn      = "set -eu; umask 077; printf '%s' \"$" + brokerSignInSecretVariable + "\" > " + brokerSignInSecretFile +
		"; unset " + brokerSignInSecretVariable + "; exec /usr/local/bin/envoy-broker"
	brokerStart = "exec /usr/local/bin/envoy-broker"
	// brokerRDSCABundle is where the broker's image ships the RDS CA bundle.
	brokerRDSCABundle = "/etc/ssl/rds/global-bundle.pem"
	googleIssuer      = "https://accounts.google.com"
	// brokerPolicyRefusedPattern matches the broker's two JSON log lines that mean an agent secret is
	// refused or the namespace could not be loaded.
	brokerPolicyRefusedPattern = `{ ($.severity = "ERROR") && (($.message = "agent secret policy refused") || ($.message = "agent secret policy load failed; previous policy kept")) }`
	brokerBackupKeyPrefix      = "agent-secrets"
)

// The nightly dump's three containers' scripts: mint an IAM token, dump and check the dump holds
// the audit table, then upload it and publish its size.
const (
	brokerTokenScript = "set -eu\numask 077\naws rds generate-db-auth-token --hostname \"$PGHOST\" --port \"$PGPORT\" --region \"$AWS_REGION\" --username \"$PGUSER\" > \"$AGENT_SECRETS_BACKUP_DUMP_DIR/pgpassword\"\n"
	brokerDumpHead    = "set -eu\ncat > \"$PGSSLROOTCERT\" <<'PEM'\n"
	brokerDumpTail    = `
PEM
token_path="$AGENT_SECRETS_BACKUP_DUMP_DIR/pgpassword"
PGPASSWORD="$(cat "$token_path")"
rm -f "$token_path"
if [ -z "$PGPASSWORD" ]; then
  echo "refusing to dump without a database token" >&2
  exit 1
fi
export PGPASSWORD
dump_path="$AGENT_SECRETS_BACKUP_DUMP_DIR/agent_secrets.dump"
toc_path="$AGENT_SECRETS_BACKUP_DUMP_DIR/agent_secrets.toc"
pg_dump --format=custom --file="$dump_path"
bytes="$(stat -c %s "$dump_path")"
if [ "$bytes" -eq 0 ]; then
  echo "refusing to upload an empty dump" >&2
  exit 1
fi
pg_restore --list "$dump_path" > "$toc_path"
if ! grep -q ' TABLE DATA public audit ' "$toc_path"; then
  echo "refusing to upload a dump with no audit table (unmigrated or wrong database?)" >&2
  exit 1
fi
echo "dumped $bytes bytes"
`
	brokerUploadScript = `set -eu
dump_path="$AGENT_SECRETS_BACKUP_DUMP_DIR/agent_secrets.dump"
bytes="$(stat -c %s "$dump_path")"
if [ "$bytes" -eq 0 ]; then
  echo "refusing to upload an empty dump" >&2
  exit 1
fi
key="$AGENT_SECRETS_BACKUP_PREFIX/agent_secrets_$(date -u +%Y-%m-%dT%H:%M:%S).dump"
aws s3 cp "$dump_path" "s3://$AGENT_SECRETS_BACKUP_BUCKET/$key"
aws cloudwatch put-metric-data --namespace "$AGENT_SECRETS_BACKUP_METRIC_NAMESPACE" --metric-name DumpBytes --unit Bytes --value "$bytes" --dimensions "Environment=$AGENT_SECRETS_ENV"
echo "uploaded s3://$AGENT_SECRETS_BACKUP_BUCKET/$key ($bytes bytes)"
`
)

// brokerBuild is one NewSecretsBroker in progress.
type brokerBuild struct {
	ctx    *pulumi.Context
	s      brokerSettings
	args   *SecretsBrokerArgs
	child  []pulumi.ResourceOption
	invoke pulumi.InvokeOption

	region, account, cluster, taskGroup, alarmTopic, vpcId pulumi.StringOutput
	ids                                                    pulumi.AnyOutput
	network                                                taskNetwork
	groupRules                                             []pulumi.Resource // the rules of the task's group, which the service and each task wait for
	subnetIds                                              pulumi.StringArrayOutput
	key, backupKey                                         *kms.Key
	backupBucket                                           *s3.Bucket
	db                                                     brokerDatabase
	bootstrap                                              *local.Command
	roles                                                  struct{ execution, task *iam.Role }
	logs                                                   *cloudwatch.LogGroup
	lb                                                     *brokerLoadBalancer
	service                                                *ecs.Service
	cloudmap                                               *servicediscovery.Service
}

type brokerLoadBalancer struct {
	alb         *lb.LoadBalancer
	listener    *lb.Listener
	targetGroup *lb.TargetGroup
	rule        *lb.ListenerRule
}

func (b *brokerBuild) tags(suffix string) pulumi.StringMap {
	return serviceTags(b.args.BaseTags, b.s.name+suffix)
}

// place is where a run-once task of this component runs, with the way out it waits for.
func (b *brokerBuild) place() onceTaskPlace {
	return onceTaskPlace{
		cluster: b.cluster, securityGroup: b.taskGroup, subnets: b.subnetIds, region: b.region,
		waits: append(slices.Clip(b.network.egress()), b.groupRules...),
	}
}

func (b *brokerBuild) logGroup(part, group string, days int, service string) (*cloudwatch.LogGroup, error) {
	return newLogGroup(b.ctx, b.s.logical(part), "/ecs/"+group, days, b.tags(service), b.child)
}

// alarmOn registers logical, paging and clearing on the alarm topic, tagged service tagService
// (relative to the component's name when relative).
func (b *brokerBuild) alarmOn(logical, tagService string, args *cloudwatch.MetricAlarmArgs, relative bool) error {
	service := tagService
	if relative {
		service = b.s.name + tagService
		if args.Name == nil {
			args.Name = pulumi.String(b.s.physical(strings.TrimPrefix(logical, b.s.name+"-")))
		}
	}
	args.AlarmActions, args.OkActions, args.Tags = pulumi.Array{b.alarmTopic}, pulumi.Array{b.alarmTopic}, serviceTags(b.args.BaseTags, service)
	_, err := cloudwatch.NewMetricAlarm(b.ctx, logical, args, b.child...)
	return err
}

// keptPolicies orders a child after the operator's secretPolicies.
func (b *brokerBuild) keptPolicies() pulumi.ResourceOption {
	return afterPolicies(b.args.SecretPolicies)
}

// build registers every child, in the order each needs the ones before it.
func (b *brokerBuild) build() error {
	b.region = resolveRegion(b.ctx, "", b.invoke)
	b.resolveIDs()
	var err error
	if b.args.SubnetIds != nil {
		b.vpcId, b.subnetIds = b.args.VpcId.ToStringOutput(), b.args.SubnetIds.ToStringArrayOutput()
		// A named VPC's CIDR is read through the provider only when the load balancer needs it.
		b.network = taskNetwork{vpcId: b.vpcId}
	} else {
		if b.network, err = resolveTaskNetwork(b.ctx, b.s.name, nil, nil, b.tags(""), b.child, b.invoke); err != nil {
			return err
		}
		b.vpcId, b.subnetIds = b.network.vpcId, pulumi.StringArray(b.network.subnets).ToStringArrayOutput()
	}
	if b.cluster, err = resolveCluster(b.ctx, b.s.name, b.args.ClusterArn, b.tags(""), b.child); err != nil {
		return err
	}
	if b.args.AlarmTopicArn != nil {
		b.alarmTopic = b.args.AlarmTopicArn.ToStringOutput()
	} else if b.alarmTopic, err = newAlarmTopic(b.ctx, alarmTopicSettings{
		name: b.s.name, encryption: b.args.AlarmTopicEncryption, tags: b.tags(""), ids: b.ids,
		protect: b.s.protect, retain: !b.s.disposable, deletionWindow: keyDeletionWindow(b.s.disposable),
	}, b.child); err != nil {
		return err
	}
	if err := b.newKeys(); err != nil {
		return err
	}
	if err := b.newNetwork(); err != nil {
		return err
	}
	if err := b.resolveDatabase(); err != nil {
		return err
	}
	if err := b.peerRules("database", b.db.securityGroup, 5432, ""); err != nil {
		return err
	}
	if err := b.newBootstrap(); err != nil {
		return err
	}
	if err := b.newService(); err != nil {
		return err
	}
	if err := b.newBackupBucket(); err != nil {
		return err
	}
	if err := b.newBackup(); err != nil {
		return err
	}
	return b.newPrivateDns()
}

// groupRule registers logical, a TCP rule on group for port, to or from source, and adds it to
// groupRules, which the service and each run-once task wait for.
func (b *brokerBuild) groupRule(logical, direction string, group, source pulumi.StringInput, port int) error {
	rule, err := newGroupRule(b.ctx, logical, direction, group, source, port, b.child)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, rule)
	return nil
}

// peerRules registers newPeerRules between the task's group and peer, and adds them to groupRules,
// so a task that reaches the peer, as the bootstrap reaches the database on 5432, starts only once
// both directions are open.
func (b *brokerBuild) peerRules(key string, peer pulumi.StringInput, port int, ingressName string) error {
	rules, err := newPeerRules(b.ctx, b.s.name, b.taskGroup, key, peer, port, ingressName, b.child)
	b.groupRules = append(b.groupRules, rules...)
	return err
}

// newNetwork registers the task's group <name>-task-sg with its egress to HTTPS anywhere and each
// peer's rules, and, with certificateArn, the internal load balancer: its group admitting 443 from
// the VPC, <name>-broker-alb, its HTTPS listener answering 404 to any other host, and the rules
// between it and the task.
func (b *brokerBuild) newNetwork() error {
	s := b.s
	group, err := ec2.NewSecurityGroup(b.ctx, s.logical("task-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String(s.taskGroupDescription), Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	b.taskGroup = group.ID().ToStringOutput()
	if b.args.CertificateArn != nil {
		if err := b.newLoadBalancer(); err != nil {
			return err
		}
	}
	for _, p := range b.args.Peers {
		if err := b.peerRules(p.Key, p.SecurityGroupId.ToStringOutput(), p.Port, p.IngressLogicalName); err != nil {
			return err
		}
	}
	// The provider takes the group's own allow-all egress away as it creates the group, so a task
	// that starts before this rule exists reaches no registry, no secret and no AWS API.
	egress, err := ec2.NewSecurityGroupRule(b.ctx, s.logical("task-egress-https"), &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: b.taskGroup, FromPort: pulumi.Int(443), ToPort: pulumi.Int(443),
		Protocol: pulumi.String("tcp"), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, b.child...)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, egress)
	return nil
}

func (b *brokerBuild) newLoadBalancer() error {
	s := b.s
	sg, err := ec2.NewSecurityGroup(b.ctx, s.logical("alb-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String(s.albDescription), Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	// The load balancer admits 443 from the VPC: vpcCidr, or the CIDR of the VPC the component
	// made, or of the one vpcId names, read through the component's aws provider.
	cidr := b.args.VpcCidr
	if cidr == nil {
		cidr = b.network.cidrOf(b.ctx, b.invoke)
	}
	if _, err := ec2.NewSecurityGroupRule(b.ctx, s.logical("alb-ingress-https"), &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("ingress"), SecurityGroupId: sg.ID(), FromPort: pulumi.Int(443), ToPort: pulumi.Int(443),
		Protocol: pulumi.String("tcp"), CidrBlocks: pulumi.StringArray{cidr},
	}, b.child...); err != nil {
		return err
	}
	albArgs := &lb.LoadBalancerArgs{
		Name: pulumi.String(s.physical("alb")), LoadBalancerType: pulumi.String("application"), Internal: pulumi.Bool(true),
		SecurityGroups: pulumi.StringArray{sg.ID()}, Subnets: b.subnetIds, DropInvalidHeaderFields: pulumi.Bool(true),
		XffHeaderProcessingMode: pulumi.String("append"), EnableHttp2: pulumi.Bool(true), Tags: b.tags(""),
	}
	if l := b.args.AccessLogs; l != nil {
		albArgs.AccessLogs = lb.LoadBalancerAccessLogsArgs{Bucket: l.Bucket, Prefix: pulumi.String(l.Prefix), Enabled: pulumi.Bool(true)}
	}
	alb, err := lb.NewLoadBalancer(b.ctx, s.logical("broker-alb"), albArgs, b.child...)
	if err != nil {
		return err
	}
	listener, err := lb.NewListener(b.ctx, s.logical("broker-https-listener"), &lb.ListenerArgs{
		LoadBalancerArn: alb.Arn, Port: pulumi.Int(443), Protocol: pulumi.String("HTTPS"),
		CertificateArn: b.args.CertificateArn, SslPolicy: pulumi.String("ELBSecurityPolicy-TLS13-1-2-2021-06"),
		DefaultActions: lb.ListenerDefaultActionArray{lb.ListenerDefaultActionArgs{
			Type: pulumi.String("fixed-response"),
			FixedResponse: lb.ListenerDefaultActionFixedResponseArgs{
				ContentType: pulumi.String("text/plain"), MessageBody: pulumi.String("not found"), StatusCode: pulumi.String("404"),
			},
		}},
		Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	b.lb = &brokerLoadBalancer{alb: alb, listener: listener}
	group := sg.ID().ToStringOutput()
	if err := b.groupRule(s.logical("task-ingress-alb"), "ingress", b.taskGroup, group, brokerPort); err != nil {
		return err
	}
	return b.groupRule(s.logical("alb-egress-task"), "egress", group, b.taskGroup, brokerPort)
}

func joinPairs(m map[string]string, subjectKeys bool) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if subjectKeys {
			out = append(out, m[k]+"="+k)
		} else {
			out = append(out, k+"="+m[k])
		}
	}
	return strings.Join(out, " ")
}

// newService registers the broker's log group, its execution and task roles with their grants, its
// target group and listener rule behind the load balancer, its task definition, its service (one
// task, stopped before its replacement starts, no ECS Exec), and its alarms.
func (b *brokerBuild) newService() error {
	s, args := b.s, b.args
	var err error
	if b.logs, err = b.logGroup("broker-log-group", s.physical("broker"), 14, ""); err != nil {
		return err
	}
	if b.roles.execution, err = b.newBrokerRole("broker-execution-role", brokerExecutionRole, s.iamPath, "ecs-tasks.amazonaws.com", "", args.PermissionsBoundaryArn, true); err != nil {
		return err
	}
	attach, err := b.attachExecutionPolicy("broker-execution-policy", b.roles.execution)
	if err != nil {
		return err
	}
	waits := []pulumi.Resource{attach}
	reads := []any{}
	if args.SignInClientSecretArn != nil {
		reads = append(reads, args.SignInClientSecretArn)
	}
	if args.Tailnet != nil {
		reads = append(reads, args.Tailnet.ClientSecretArn)
	}
	if len(reads) > 0 {
		read, err := b.inlinePolicy("broker-execution-secrets-read", b.roles.execution, pulumi.All(reads...).ApplyT(func(v []any) string {
			arns := make([]string, len(v))
			for i, a := range v {
				arns[i] = a.(string)
			}
			return policyDocument(allow([]string{"secretsmanager:GetSecretValue"}, arns))
		}).(pulumi.StringOutput))
		if err != nil {
			return err
		}
		waits = append(waits, read)
	}
	if b.roles.task, err = b.newBrokerRole("broker-task-role", brokerTaskRole, s.iamPath, "ecs-tasks.amazonaws.com", "", args.PermissionsBoundaryArn, true); err != nil {
		return err
	}
	access, err := b.inlinePolicy("broker-task-access", b.roles.task, b.policy(func(id brokerIDs, v []string) string {
		return b.brokerTaskPolicy(id, v[0])
	}, b.key.Arn))
	if err != nil {
		return err
	}
	waits = append(waits, access)
	if _, err := b.inlinePolicy("broker-task-database-connect", b.roles.task, b.policy(func(id brokerIDs, v []string) string {
		return connectPolicy(id, v[0], brokerDatabaseUser)
	}, b.db.resourceID)); err != nil {
		return err
	}

	serviceWaits := append([]pulumi.Resource{}, b.network.egress()...)
	serviceWaits = append(serviceWaits, b.groupRules...)
	var loadBalancers ecs.ServiceLoadBalancerArray
	if l := b.lb; l != nil {
		if l.targetGroup, err = lb.NewTargetGroup(b.ctx, s.logical("broker-target-group"), &lb.TargetGroupArgs{
			Name: pulumi.String(s.physical("tg")), TargetType: pulumi.String("ip"), Port: pulumi.Int(brokerPort),
			Protocol: pulumi.String("HTTP"), VpcId: b.vpcId, DeregistrationDelay: pulumi.Int(30),
			HealthCheck: lb.TargetGroupHealthCheckArgs{
				Enabled: pulumi.Bool(true), HealthyThreshold: pulumi.Int(2), UnhealthyThreshold: pulumi.Int(3),
				Interval: pulumi.Int(30), Matcher: pulumi.String("200"), Path: pulumi.String("/healthz"),
				Port: pulumi.String(strconv.Itoa(brokerPort)), Protocol: pulumi.String("HTTP"),
			},
			Tags: b.tags(""),
		}, b.child...); err != nil {
			return err
		}
		if l.rule, err = lb.NewListenerRule(b.ctx, s.logical("broker-listener-rule"), &lb.ListenerRuleArgs{
			ListenerArn: l.listener.Arn, Priority: pulumi.Int(s.rulePriority),
			Actions: lb.ListenerRuleActionArray{lb.ListenerRuleActionArgs{Type: pulumi.String("forward"), TargetGroupArn: l.targetGroup.Arn}},
			Conditions: lb.ListenerRuleConditionArray{lb.ListenerRuleConditionArgs{
				HostHeader: lb.ListenerRuleConditionHostHeaderArgs{Values: pulumi.ToStringArray([]string{s.hostname})},
			}},
			Tags: b.tags(""),
		}, withOpts(b.child, pulumi.DeleteBeforeReplace(true))...); err != nil {
			return err
		}
		loadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: l.targetGroup.Arn, ContainerName: pulumi.String(s.logical("broker")), ContainerPort: pulumi.Int(brokerPort),
		}}
		serviceWaits = append(serviceWaits, l.rule)
	}
	var volumes ecs.TaskDefinitionVolumeArray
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
	taskArgs := fargateTask{
		family: s.physical("broker"), cpu: "256", memory: "512",
		executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.roles.task.Arn,
		containerDefinitions: b.containerDefinitions(), tags: b.tags(""),
	}.args()
	taskArgs.Volumes = volumes
	task, err := ecs.NewTaskDefinition(b.ctx, s.logical("broker-task"), taskArgs, withOpts(b.child, pulumi.DependsOn(waits), b.keptPolicies())...)
	if err != nil {
		return err
	}
	if b.db.writer != nil {
		serviceWaits = append(serviceWaits, b.db.writer)
	}
	serviceWaits = append(serviceWaits, b.bootstrap)
	serviceArgs := &ecs.ServiceArgs{
		Cluster: b.cluster, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(1), LaunchType: pulumi.String("FARGATE"),
		DeploymentMinimumHealthyPercent: pulumi.Int(0), DeploymentMaximumPercent: pulumi.Int(100),
		WaitForSteadyState: pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: b.tags(""),
	}
	if loadBalancers != nil {
		serviceArgs.LoadBalancers = loadBalancers
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(60)
	}
	if tailnetState != nil {
		serviceWaits = append(serviceWaits, tailnetState.oneTaskAtATime(serviceArgs)...)
	}
	if b.service, err = ecs.NewService(b.ctx, s.logical("broker-service"), serviceArgs, withOpts(b.child,
		pulumi.DependsOn(serviceWaits), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...); err != nil {
		return err
	}
	return b.newAlarms()
}

// containerDefinitions are the broker's task's containers: envoy-broker and, on a tailnet, the
// Tailscale sidecar that serves it.
func (b *brokerBuild) containerDefinitions() pulumi.StringOutput {
	s, args := b.s, b.args
	// Every value the containers read from another resource, by name, as aws:Dispatch's do: a name
	// the renderer reads and this map does not hold stops the preview.
	inputs := pulumi.StringMap{"logGroup": b.logs.Name, "database": b.db.endpoint, "key": b.key.Arn, "region": b.region}
	if args.SignInClientSecretArn != nil {
		inputs["signin"] = args.SignInClientSecretArn
	}
	if args.EksOidcIssuerUrl != nil {
		inputs["oidc"] = args.EksOidcIssuerUrl
	}
	if args.Tailnet != nil {
		inputs["tailnet"] = args.Tailnet.ClientSecretArn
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
			environment("AWS_REGION", region),
			environment("BROKER_LISTEN_ADDR", "0.0.0.0:"+strconv.Itoa(brokerPort)),
			environment("BROKER_PUBLIC_URL", s.publicURL),
			environment("BROKER_SECRETS_PREFIX", s.secretsPrefix),
			environment("BROKER_SECRETS_KMS_KEY_ARN", str("key")),
		}
		if args.EksOidcIssuerUrl != nil {
			env = append(env,
				environment("BROKER_K8S_OIDC_ISSUER", "https://"+strings.TrimPrefix(str("oidc"), "https://")),
				environment("BROKER_K8S_OIDC_AUDIENCE", cmp.Or(args.PodTokenAudience, "agent-secrets")))
		}
		command, secrets := brokerStart, []core.Object{}
		if args.SignInClientSecretArn != nil {
			env = append(env,
				environment("BROKER_SIGNIN_ISSUER", cmp.Or(args.SignInIssuer, googleIssuer)),
				environment("BROKER_SIGNIN_CLIENT_ID", args.SignInClientId),
				environment("BROKER_SIGNIN_CLIENT_SECRET_FILE", brokerSignInSecretFile),
				environment("BROKER_SIGNIN_DOMAIN", args.SignInDomain))
			command = brokerStartWithSignIn
			secrets = append(secrets, secretFrom(brokerSignInSecretVariable, str("signin")))
		} else {
			env = append(env, environment("BROKER_SIGNIN", "off"))
		}
		if len(args.ApiAccounts) > 0 {
			env = append(env, environment("BROKER_API_ACCOUNTS", joinPairs(args.ApiAccounts, false)))
		}
		if args.MachineLoginUrl != "" {
			env = append(env, environment("BROKER_MACHINE_LOGIN_URL", args.MachineLoginUrl))
		}
		// Behind the load balancer, which sets it, and on a tailnet, whose sidecar's serve sets it to
		// the caller's tailnet address, the header names the caller; the task's group admits nothing
		// else. Without it every caller arrives from the one proxy and shares one rate-limit bucket.
		env = append(env, environment("BROKER_TRUSTED_PROXY_HEADER", "X-Forwarded-For"))
		if len(args.Services) > 0 {
			env = append(env, environment("BROKER_SERVICES", joinPairs(args.Services, false)))
		}
		if len(args.ServiceLogins) > 0 {
			env = append(env, environment("BROKER_SERVICE_LOGINS", joinPairs(args.ServiceLogins, true)))
		}
		env = append(env, environment("BROKER_DATABASE_URL", "postgres://"+brokerDatabaseUser+"@"+str("database")+":5432/"+brokerDatabaseName+
			"?sslmode=verify-full&sslrootcert="+brokerRDSCABundle))
		container := core.Object{
			{Key: "name", Value: s.logical("broker")},
			{Key: "image", Value: args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{command}},
			{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: brokerPort}, {Key: "protocol", Value: "tcp"}}}},
			{Key: "environment", Value: env},
			{Key: "secrets", Value: secrets},
			{Key: "healthCheck", Value: core.Object{
				{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://127.0.0.1:" + strconv.Itoa(brokerPort) + "/healthz || exit 1"}},
				{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 30},
			}},
			{Key: "logConfiguration", Value: awslogs(group, region, s.logical("broker"))},
		}
		containers := []core.Object{container}
		if t := args.Tailnet; t != nil {
			containers = append(containers, tailnetSidecar(t.Image, t.Tags, t.Hostname, str("tailnet"), group, region, brokerPort))
		}
		if len(missing) > 0 {
			return "", fmt.Errorf("%s: the broker's containers read %v, which the component resolved none of", secretsBrokerType, missing)
		}
		return core.PyJSON(containers, core.PyJSONOptions{}), nil
	}).(pulumi.StringOutput)
}

// newAlarms registers the filter and alarm on the broker's refusals and, behind the load
// balancer, the alarms on its 5xx answers and its targets' health.
func (b *brokerBuild) newAlarms() error {
	s := b.s
	logGroup := "/ecs/" + s.physical("broker")
	if _, err := cloudwatch.NewLogMetricFilter(b.ctx, s.logical("policy-refused-filter"), &cloudwatch.LogMetricFilterArgs{
		LogGroupName: b.logs.Name, Pattern: pulumi.String(brokerPolicyRefusedPattern),
		MetricTransformation: cloudwatch.LogMetricFilterMetricTransformationArgs{
			Name: pulumi.String("AgentSecretPolicyRefused"), Namespace: pulumi.String(s.metricNamespace), Value: pulumi.String("1"), DefaultValue: pulumi.String("0"),
		},
	}, b.child...); err != nil {
		return err
	}
	if err := b.alarmOn(s.logical("policy-refused"), "", &cloudwatch.MetricAlarmArgs{
		AlarmDescription: pulumi.String("The " + s.name + " broker refused an agent secret (`agent secret policy refused`, with its `name` and `reason`) or could not load the namespace (`agent secret policy load failed`). Read " + logGroup + ". A refusal is logged when it starts and at each broker start, so this alarm clears while the secret stays refused. A refused secret under " + s.secretsPrefix + " lacks a valid `owner` or `tier` tag or is not on the agent-secrets key: an administrator fixes it (docs/architecture/identity.md has the setup), and the broker serves it on the next request. A load failure is the task role's ListSecrets, DescribeSecret or kms:ListAliases grant, or the network."),
		Namespace:        pulumi.String(s.metricNamespace), MetricName: pulumi.String("AgentSecretPolicyRefused"), Statistic: pulumi.String("Sum"),
		Period: pulumi.Int(600), EvaluationPeriods: pulumi.Int(1), Threshold: pulumi.Float64(1),
		ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"), TreatMissingData: pulumi.String("notBreaching"),
	}, true); err != nil {
		return err
	}
	if args := b.args; args.Tailnet != nil && (args.RunningTaskAlarm == nil || *args.RunningTaskAlarm) {
		if err := b.alarmOn(s.logical("no-running-task"), "", noRunningTaskAlarm(s.physical("no-running-task"),
			runningTaskAlarmDescription("The "+s.name+" broker's service", logGroup, false), b.cluster, b.service.Name), true); err != nil {
			return err
		}
	}
	l := b.lb
	if l == nil {
		return nil
	}
	dimensions := pulumi.StringMap{"TargetGroup": l.targetGroup.ArnSuffix, "LoadBalancer": l.alb.ArnSuffix}
	for _, a := range []struct {
		part, description, metric, statistic, operator, missing string
		period, evaluations, datapoints                         int
	}{
		{"broker-5xx", "The " + s.name + " broker answered a request with a 5xx. Proof and authorization failures are 4xx, so a 5xx is the database unreachable (agents see `the broker cannot be reached` until it clears), Secrets Manager or KMS failing a reread, a reread past the broker's 45 s request deadline, or a bug. Which one, and the line each logs: docs/architecture/infrastructure.md, 'Alarms and monitors', agent-secrets broker. Read " + logGroup + " and the target's health.",
			"HTTPCode_Target_5XX_Count", "Sum", "GreaterThanOrEqualToThreshold", "notBreaching", 300, 1, 0},
		{"broker-unhealthy-targets", "The " + s.name + " broker target is failing its /healthz check: the database is unreachable (`503 DATABASE`) or the task is not serving. Read " + logGroup + " and the service events. No agent can request or use a secret until it clears.",
			"UnHealthyHostCount", "Maximum", "GreaterThanOrEqualToThreshold", "notBreaching", 60, 2, 1},
		{"broker-no-healthy-targets", "No healthy target behind " + s.logical("broker") + ": HealthyHostCount below 1 for 3 consecutive minutes, or the target group reporting nothing at all, which is what it does with no target registered (counted as breaching; that case pages after 8 consecutive missing minutes). Its unhealthy-targets alarm cannot see an empty target group, because it counts registered targets failing their check. The broker's only task is gone or its replacement never became healthy: read " + logGroup + " and the service events. No agent can request or use a secret until it clears.",
			"HealthyHostCount", "Minimum", "LessThanThreshold", "breaching", 60, 3, 3},
	} {
		args := &cloudwatch.MetricAlarmArgs{
			AlarmDescription: pulumi.String(a.description), Namespace: pulumi.String("AWS/ApplicationELB"),
			MetricName: pulumi.String(a.metric), Dimensions: dimensions, Statistic: pulumi.String(a.statistic),
			Period: pulumi.Int(a.period), EvaluationPeriods: pulumi.Int(a.evaluations), Threshold: pulumi.Float64(1),
			ComparisonOperator: pulumi.String(a.operator), TreatMissingData: pulumi.String(a.missing),
		}
		if a.datapoints > 0 {
			args.DatapointsToAlarm = pulumi.Int(a.datapoints)
		}
		if err := b.alarmOn(s.logical(a.part), "", args, true); err != nil {
			return err
		}
	}
	return nil
}

// newBackup registers the nightly dump: its roles and grants, its three-container task, its
// schedule and the role it starts the task as (with scheduleRoleBoundary, under a boundary of
// exactly that), <name>-backup-first-run, which proves the task inside the apply once the broker
// has migrated its schema, and the alarm that pages when a UTC day passes with no dump.
func (b *brokerBuild) newBackup() error {
	s, args := b.s, b.args
	execution, err := b.newBrokerRole("backup-execution-role", brokerBackupExecutionRole, s.iamPath, "ecs-tasks.amazonaws.com", "-backup", args.PermissionsBoundaryArn, true)
	if err != nil {
		return err
	}
	attach, err := b.attachExecutionPolicy("backup-execution-policy", execution)
	if err != nil {
		return err
	}
	task, err := b.newBrokerRole("backup-task-role", brokerBackupTaskRole, s.iamPath, "ecs-tasks.amazonaws.com", "-backup", args.PermissionsBoundaryArn, true)
	if err != nil {
		return err
	}
	write, err := b.inlinePolicy("backup-task-write-dumps", task, b.policy(func(id brokerIDs, v []string) string {
		condition := func(k, v string) core.Object {
			return core.Object{{Key: "StringEquals", Value: core.Object{{Key: k, Value: v}}}}
		}
		return policyDocument(
			core.Object{{Key: "Sid", Value: "PutDumps"}, {Key: "Effect", Value: "Allow"}, {Key: "Action", Value: "s3:PutObject"},
				{Key: "Resource", Value: v[0] + "/" + brokerBackupKeyPrefix + "/*"}},
			core.Object{{Key: "Sid", Value: "UseBackupKmsKeyViaS3Only"}, {Key: "Effect", Value: "Allow"},
				{Key: "Action", Value: []string{"kms:GenerateDataKey", "kms:Decrypt", "kms:DescribeKey"}}, {Key: "Resource", Value: v[1]},
				{Key: "Condition", Value: condition("kms:ViaService", "s3."+id.region+".amazonaws.com")}},
			core.Object{{Key: "Sid", Value: "PublishDumpBytes"}, {Key: "Effect", Value: "Allow"}, {Key: "Action", Value: "cloudwatch:PutMetricData"},
				{Key: "Resource", Value: "*"}, {Key: "Condition", Value: condition("cloudwatch:namespace", s.backupMetricNamespace)}},
		)
	}, b.backupBucket.Arn, b.backupKey.Arn))
	if err != nil {
		return err
	}
	if _, err := b.inlinePolicy("backup-task-database-connect", task, b.policy(func(id brokerIDs, v []string) string {
		return connectPolicy(id, v[0], brokerBackupDatabaseUser)
	}, b.db.resourceID)); err != nil {
		return err
	}
	logs, err := b.logGroup("backup-log-group", s.physical("backup"), 30, "-backup")
	if err != nil {
		return err
	}
	upload, token, dump := s.logical("backup"), s.logical("backup-token"), s.logical("backup-dump")
	volume := dump
	definitions := pulumi.All(logs.Name, b.db.endpoint, b.backupBucket.Bucket, b.region).ApplyT(func(v []any) (string, error) {
		group, host, bucket, region := v[0].(string), v[1].(string), v[2].(string), v[3].(string)
		bundle, err := regionCABundle(secretsBrokerType, region)
		if err != nil {
			return "", err
		}
		container := func(name, image, script string, env []core.Object, essential bool, after string, readOnly bool) core.Object {
			c := core.Object{
				{Key: "name", Value: name}, {Key: "image", Value: image}, {Key: "essential", Value: essential},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}}, {Key: "command", Value: []string{script}},
				{Key: "environment", Value: append(env, environment("AGENT_SECRETS_BACKUP_DUMP_DIR", "/dump"))},
				{Key: "mountPoints", Value: []core.Object{mountAt(volume, "/dump", readOnly)}},
				{Key: "logConfiguration", Value: awslogs(group, region, name)},
			}
			if after != "" {
				c = append(c, core.Field{Key: "dependsOn", Value: []core.Object{{{Key: "containerName", Value: after}, {Key: "condition", Value: "SUCCESS"}}}})
			}
			return c
		}
		signIn := []core.Object{environment("PGHOST", host), environment("PGPORT", "5432"), environment("PGUSER", brokerBackupDatabaseUser)}
		return core.PyJSON([]core.Object{
			container(token, awsCliImage, brokerTokenScript, append([]core.Object{environment("AWS_REGION", region)}, signIn...), false, "", false),
			container(dump, brokerPostgresImage, brokerDumpHead+bundle+brokerDumpTail, append(slices.Clone(signIn),
				environment("PGDATABASE", brokerDatabaseName), environment("PGSSLMODE", "verify-full"), environment("PGSSLROOTCERT", rdsCABundleFile)),
				false, token, false),
			container(upload, awsCliImage, brokerUploadScript, []core.Object{
				environment("AGENT_SECRETS_BACKUP_BUCKET", bucket), environment("AGENT_SECRETS_BACKUP_PREFIX", brokerBackupKeyPrefix),
				environment("AGENT_SECRETS_BACKUP_METRIC_NAMESPACE", s.backupMetricNamespace), environment("AGENT_SECRETS_ENV", s.environment),
			}, true, dump, true),
		}, core.PyJSONOptions{}), nil
	}).(pulumi.StringOutput)
	backupArgs := fargateTask{
		family: s.physical("backup"), cpu: "256", memory: "1024",
		executionRoleArn: execution.Arn, taskRoleArn: task.Arn,
		containerDefinitions: definitions, tags: b.tags("-backup"),
	}.args()
	backupArgs.Volumes = ecs.TaskDefinitionVolumeArray{ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(volume)}}
	backupTask, err := ecs.NewTaskDefinition(b.ctx, s.logical("backup-task"), backupArgs,
		withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{attach, write}))...)
	if err != nil {
		return err
	}

	document := pulumi.All(b.cluster, backupTask.ArnWithoutRevision, task.Arn, execution.Arn).ApplyT(func(v []any) string {
		return policyDocument(
			core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: []string{"ecs:RunTask"}},
				{Key: "Resource", Value: v[1].(string) + ":*"},
				{Key: "Condition", Value: core.Object{{Key: "ArnEquals", Value: core.Object{{Key: "ecs:cluster", Value: v[0].(string)}}}}}},
			core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: []string{"iam:PassRole"}},
				{Key: "Resource", Value: []string{v[2].(string), v[3].(string)}}},
		)
	}).(pulumi.StringOutput)
	boundary := args.PermissionsBoundaryArn
	if s.scheduleBoundary {
		policy, err := iam.NewPolicy(b.ctx, s.logical("backup-schedule-boundary"), &iam.PolicyArgs{
			Description: pulumi.String(s.scheduleBoundaryDescription),
			Policy:      document, Tags: b.tags("-backup"),
		}, b.child...)
		if err != nil {
			return err
		}
		boundary = policy.Arn
	}
	scheduleRole, err := b.newBrokerRole("backup-schedule-role", brokerBackupScheduleRole, s.iamPath, "events.amazonaws.com", "-backup", boundary, true)
	if err != nil {
		return err
	}
	runTask, err := b.inlinePolicy("backup-schedule-run-task", scheduleRole, document)
	if err != nil {
		return err
	}
	rule, err := cloudwatch.NewEventRule(b.ctx, s.logical("backup-schedule"), &cloudwatch.EventRuleArgs{
		Name: pulumi.String(s.physical("backup-schedule")), Description: pulumi.String("Nightly pg_dump of the " + s.name + " broker database to its backup bucket."),
		ScheduleExpression: pulumi.String(s.schedule), Tags: b.tags("-backup"),
	}, b.child...)
	if err != nil {
		return err
	}
	if _, err := cloudwatch.NewEventTarget(b.ctx, s.logical("backup-target"), &cloudwatch.EventTargetArgs{
		Rule: rule.Name, Arn: b.cluster, RoleArn: scheduleRole.Arn,
		EcsTarget: cloudwatch.EventTargetEcsTargetArgs{
			TaskDefinitionArn: backupTask.Arn, LaunchType: pulumi.String("FARGATE"), TaskCount: pulumi.Int(1),
			NetworkConfiguration: cloudwatch.EventTargetEcsTargetNetworkConfigurationArgs{
				Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
			},
		},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{runTask}))...); err != nil {
		return err
	}
	firstRun, err := newRunOnce(b.ctx, s.logical("backup-first-run"), b.place(), backupTask, logs,
		onceTask{containerName: upload, exitContainer: upload, otherContainers: []string{token, dump}}, "15m",
		pulumi.Array{backupTask.Arn}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{backupTask, b.service}))...)
	if err != nil {
		return err
	}
	_, err = cloudwatch.NewMetricAlarm(b.ctx, s.logical("backup-dump-absent"), &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical("backup-dump-absent")),
		AlarmDescription: pulumi.String("No non-empty " + s.name + " database dump was uploaded in the last UTC day; check the " +
			s.physical("backup-schedule") + " EventBridge rule and the /ecs/" + s.physical("backup") + " task logs. The broker's request, grant and audit rows are the state that must survive."),
		Namespace: pulumi.String(s.backupMetricNamespace), MetricName: pulumi.String("DumpBytes"),
		Dimensions: pulumi.StringMap{"Environment": pulumi.String(s.environment)}, Statistic: pulumi.String("Sum"),
		Period: pulumi.Int(86400), EvaluationPeriods: pulumi.Int(1), Threshold: pulumi.Float64(1),
		ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
		AlarmActions: pulumi.Array{b.alarmTopic}, OkActions: pulumi.Array{b.alarmTopic}, Tags: b.tags("-backup"),
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{firstRun}))...)
	return err
}

// newPrivateDns registers, with privateDns, the Cloud Map service named the hostname's first label
// in the operator's namespace and its instance aliasing the load balancer.
func (b *brokerBuild) newPrivateDns() error {
	p := b.args.PrivateDns
	if p == nil {
		return nil
	}
	label := firstLabel(b.s.hostname)
	var err error
	b.cloudmap, err = servicediscovery.NewService(b.ctx, b.s.logical("internal-cloudmap"), &servicediscovery.ServiceArgs{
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
	_, err = servicediscovery.NewInstance(b.ctx, b.s.logical("internal-cloudmap-instance"), &servicediscovery.InstanceArgs{
		InstanceId: pulumi.String(label), ServiceId: b.cloudmap.ID(),
		Attributes: pulumi.StringMap{"AWS_ALIAS_DNS_NAME": b.lb.alb.DnsName},
	}, b.child...)
	return err
}
