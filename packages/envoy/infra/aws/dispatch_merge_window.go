package aws

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	mergeWindowPart    = "merge-window"
	mergeWindowVolume  = "git"
	mergeWindowInit    = "cache-init"
	mergeWindowTaskGiB = core.DispatchMergeWindowCacheGiB + 2
)

type dispatchMergeWindow struct {
	url, clientGroup pulumi.StringInput
	service          *ecs.Service
}

func refuseDispatchMergeWindow(physicalName, image string, repos []string) error {
	switch {
	case image == "":
		if len(repos) > 0 {
			return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos requires mergeWindowImage to run the merge window's conflict worker")
		}
	case !dispatchImageShape.MatchString(image):
		return core.InputErrorf("mergeWindowImage", "mergeWindowImage must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>")
	case len(physicalName)+len("-"+mergeWindowPart) > dnsLabelMax || !peerKeyRe.MatchString(strings.ToLower(physicalName)):
		return core.InputErrorf("namePrefix", "with mergeWindowImage, namePrefix and the component name together must start with a letter or digit, contain only letters, digits and hyphens, and be at most %d characters for private DNS", dnsLabelMax-len("-"+mergeWindowPart))
	}
	return nil
}

func (b *dispatchBuild) newMergeWindow() (*dispatchMergeWindow, error) {
	if !b.s.startService || b.args.MergeWindowImage == "" {
		return nil, nil
	}
	logical := b.s.logical(mergeWindowPart)
	physical := b.s.physical(mergeWindowPart)
	tags := b.tags("-" + mergeWindowPart)
	execution, err := b.newTaskRole("merge-window-execution-role", "-"+mergeWindowPart)
	if err != nil {
		return nil, err
	}
	policy, err := b.attachExecutionPolicy("merge-window-execution-policy", execution)
	if err != nil {
		return nil, err
	}
	logs, err := b.logGroup("merge-window-log-group", physical, 14, "-"+mergeWindowPart)
	if err != nil {
		return nil, err
	}
	definitions := pulumi.All(b.region, logs.Name).ApplyT(func(values []any) string {
		return mergeWindowDefinitions(b.args.MergeWindowImage, values[0].(string), values[1].(string))
	}).(pulumi.StringOutput)
	taskArgs := (fargateTask{
		family: physical, cpu: "1024", memory: "2048", executionRoleArn: execution.Arn,
		containerDefinitions: definitions, tags: tags,
	}).args()
	taskArgs.EphemeralStorage = ecs.TaskDefinitionEphemeralStorageArgs{SizeInGib: pulumi.Int(mergeWindowTaskGiB)}
	taskArgs.Volumes = ecs.TaskDefinitionVolumeArray{ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(mergeWindowVolume)}}
	task, err := ecs.NewTaskDefinition(b.ctx, logical+"-task", taskArgs, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{policy}))...)
	if err != nil {
		return nil, err
	}

	workerGroup, clientGroup, rules, err := b.mergeWindowNetwork(logical, tags)
	if err != nil {
		return nil, err
	}
	ns, err := servicediscovery.NewPrivateDnsNamespace(b.ctx, logical+"-namespace", &servicediscovery.PrivateDnsNamespaceArgs{
		Name: pulumi.String(strings.ToLower(physical) + ".internal"), Vpc: b.vpcId, Tags: tags,
	}, b.child...)
	if err != nil {
		return nil, err
	}
	nsID := ns.ID().ToStringOutput()
	discovery, err := servicediscovery.NewService(b.ctx, logical+"-discovery", &servicediscovery.ServiceArgs{
		Name: pulumi.String(mergeWindowPart), NamespaceId: nsID,
		DnsConfig: servicediscovery.ServiceDnsConfigArgs{
			NamespaceId: nsID, RoutingPolicy: pulumi.String("MULTIVALUE"),
			DnsRecords: servicediscovery.ServiceDnsConfigDnsRecordArray{
				servicediscovery.ServiceDnsConfigDnsRecordArgs{Type: pulumi.String("A"), Ttl: pulumi.Int(10)},
			},
		},
		HealthCheckCustomConfig: servicediscovery.ServiceHealthCheckCustomConfigArgs{},
		Tags:                    tags,
	}, b.child...)
	if err != nil {
		return nil, err
	}

	waits := append(rules, b.network.egress()...)
	service, err := ecs.NewService(b.ctx, logical+"-service", &ecs.ServiceArgs{
		Cluster: b.cluster, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(1),
		LaunchType: pulumi.String("FARGATE"), PlatformVersion: pulumi.String("1.4.0"), WaitForSteadyState: pulumi.Bool(true),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(false)},
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{workerGroup}, AssignPublicIp: pulumi.Bool(false),
		},
		ServiceRegistries: ecs.ServiceServiceRegistriesArgs{RegistryArn: discovery.Arn},
		Tags:              tags,
	}, withOpts(b.child, pulumi.DependsOn(waits))...)
	if err != nil {
		return nil, err
	}
	return &dispatchMergeWindow{
		url:         pulumi.Sprintf("http://%s.%s:%d", discovery.Name, ns.Name, core.DispatchMergeWindowPort),
		clientGroup: clientGroup,
		service:     service,
	}, nil
}

func (b *dispatchBuild) mergeWindowNetwork(logical string, tags pulumi.StringMap) (workerGroup, clientGroup pulumi.StringInput, rules []pulumi.Resource, err error) {
	group, err := ec2.NewSecurityGroup(b.ctx, logical+"-sg", &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String("The private merge-window worker of Dispatch " + b.s.base), Tags: tags,
	}, b.child...)
	if err != nil {
		return nil, nil, nil, err
	}
	client, err := ec2.NewSecurityGroup(b.ctx, logical+"-client-sg", &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String("Dispatch app tasks that call the merge-window worker of " + b.s.base), Tags: tags,
	}, b.child...)
	if err != nil {
		return nil, nil, nil, err
	}
	workerGroup, clientGroup = group.ID().ToStringOutput(), client.ID().ToStringOutput()
	port := core.DispatchMergeWindowPort
	ingress, err := newGroupRule(b.ctx, logical+"-ingress-app", "ingress", workerGroup, clientGroup, port, b.child)
	if err != nil {
		return nil, nil, nil, err
	}
	appEgress, err := newGroupRule(b.ctx, b.s.logical("task-egress-merge-window"), "egress", clientGroup, workerGroup, port, b.child)
	if err != nil {
		return nil, nil, nil, err
	}
	httpsEgress, err := ec2.NewSecurityGroupRule(b.ctx, logical+"-egress-https", &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: workerGroup, Protocol: pulumi.String("tcp"),
		FromPort: pulumi.Int(443), ToPort: pulumi.Int(443), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, b.child...)
	if err != nil {
		return nil, nil, nil, err
	}
	return workerGroup, clientGroup, []pulumi.Resource{ingress, appEgress, httpsEgress}, nil
}

func mergeWindowDefinitions(image, region, group string) string {
	uid := strconv.Itoa(core.DispatchMergeWindowUID)
	cacheDir := core.DispatchMergeWindowGitDir
	port := core.DispatchMergeWindowPort
	init := fmt.Sprintf(`read -r blocks block_bytes < <(stat -f -c '%%a %%S' %q)
if (( blocks * block_bytes < %d * 1024 * 1024 * 1024 )); then
  printf 'merge window: cache needs at least %d GiB free, found %%d bytes\n' "$((blocks * block_bytes))" >&2
  exit 1
fi
chmod 0700 %q
chown %s:%s %q
printf 'merge window: cache initialized with %%d bytes free\n' "$((blocks * block_bytes))"`, cacheDir,
		core.DispatchMergeWindowCacheGiB, core.DispatchMergeWindowCacheGiB, cacheDir, uid, uid, cacheDir)
	health := fmt.Sprintf(`probe=$(mktemp -- "$MERGE_WINDOW_GIT_DIR/.readiness.XXXXXX")
rm -f -- "$probe"
exec 3<>/dev/tcp/127.0.0.1/%d
printf 'GET /livez HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n' >&3
IFS= read -r -t 3 status <&3
[[ "$status" == HTTP/1.1\ 200\ * ]]`, port)
	mounts := []core.Object{mountAt(mergeWindowVolume, cacheDir, false)}
	return core.PyJSON([]core.Object{
		{
			{Key: "name", Value: mergeWindowInit}, {Key: "image", Value: image}, {Key: "essential", Value: false},
			{Key: "user", Value: "0:0"}, {Key: "readonlyRootFilesystem", Value: true}, {Key: "mountPoints", Value: mounts},
			{Key: "entryPoint", Value: []string{"/bin/bash", "-ec"}}, {Key: "command", Value: []string{init}},
			{Key: "logConfiguration", Value: awslogs(group, region, mergeWindowPart)},
		},
		{
			{Key: "name", Value: mergeWindowPart}, {Key: "image", Value: image}, {Key: "essential", Value: true},
			{Key: "user", Value: uid + ":" + uid}, {Key: "readonlyRootFilesystem", Value: true}, {Key: "mountPoints", Value: mounts},
			{Key: "dependsOn", Value: []core.Object{{{Key: "containerName", Value: mergeWindowInit}, {Key: "condition", Value: "SUCCESS"}}}},
			{Key: "environment", Value: []core.Object{environment("MERGE_WINDOW_LISTEN", ":"+strconv.Itoa(port)), environment("MERGE_WINDOW_GIT_DIR", cacheDir)}},
			{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: port}, {Key: "protocol", Value: "tcp"}}}},
			{Key: "healthCheck", Value: core.Object{
				{Key: "command", Value: []string{"CMD", "/bin/bash", "-ec", health}},
				{Key: "interval", Value: 10}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 30},
			}},
			{Key: "logConfiguration", Value: awslogs(group, region, mergeWindowPart)},
		},
	}, core.PyJSONOptions{})
}
