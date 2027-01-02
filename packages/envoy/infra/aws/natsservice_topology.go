package aws

import (
	"fmt"
	"strings"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const natsTopologyContainer = "envoy-topology"
const natsTopologyTokenVolume = "topology-role-token"
const natsTopologyTokenDir = "/var/run/secrets/envoy-topology"

// NatsTopologyArgs provisions selected declarations after the NATS cluster is ready.
type NatsTopologyArgs struct {
	Image         string             `pulumi:"image"`
	Stores        []string           `pulumi:"stores"`
	AddLanes      []string           `pulumi:"addLanes,optional"`
	SeedSecretArn pulumi.StringInput `pulumi:"seedSecretArn,optional"`
	NatsAudience  string             `pulumi:"natsAudience,optional"`
	TaskRoleArn   pulumi.StringInput `pulumi:"taskRoleArn,optional"`
}

func (a *NatsTopologyArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "NatsTopology") }

func (a *NatsTopologyArgs) validate(args *NatsServiceArgs, storeGb int) error {
	if a == nil {
		return nil
	}
	if orInt(args.NatsReplicas, 3) != 3 {
		return core.InputErrorf("topology", "the declared topology requires three NATS members")
	}
	if err := checkNatsImage("topology.image", a.Image); err != nil {
		return err
	}
	rows, err := topology.SelectStores(a.Stores)
	if err != nil {
		return core.InputErrorf("topology.stores", "%v", err)
	}
	if err := topology.CheckLanes("topology.addLanes", a.AddLanes); err != nil {
		return core.InputErrorf("topology.addLanes", "%w", err)
	}
	if need := reconcile.FileStore(rows, nil); need >= int64(storeGb)<<30 {
		return core.InputErrorf("topology.stores", "the selected declarations need at least %d bytes per member including Raft headroom, above maxFileStoreGb", need)
	}
	if (a.SeedSecretArn != nil) == (a.NatsAudience != "") {
		return core.InputErrorf("topology", "give exactly one topology credential, seedSecretArn or natsAudience")
	}
	if a.SeedSecretArn != nil && args.Authorization.PrivateProjects {
		return core.InputErrorf("topology.seedSecretArn", "private projects require the topology service's NATS audience")
	}
	if a.SeedSecretArn != nil && args.Authorization.Callout != nil && args.Authorization.StreamsOperatorMade {
		return core.InputErrorf("topology.seedSecretArn", "topology.seedSecretArn signs the job in as a static user, and beside authorization.callout with authorization.streamsOperatorMade a static user creates no stream: use topology.natsAudience with topology.taskRoleArn, which sign it in through the auth service as the topology service")
	}
	if a.SeedSecretArn != nil && args.Authorization.HeldRender {
		return core.InputErrorf("topology.seedSecretArn", "authorization.heldRender removes the static topology user's JetStream access. Use topology.natsAudience with topology.taskRoleArn to sign the job in through the authorization callout")
	}
	if a.NatsAudience == "" && a.TaskRoleArn != nil {
		return core.InputErrorf("topology.taskRoleArn", "topology.taskRoleArn is used only with topology.natsAudience")
	}
	if a.NatsAudience != "" {
		if args.Authorization.Callout == nil || a.TaskRoleArn == nil {
			return core.InputErrorf("topology.natsAudience", "the topology audience needs an authorization callout and a dedicated taskRoleArn admitted by the broker as the topology service")
		}
		if err := checkListenerAudience("topology.natsAudience", a.NatsAudience); err != nil {
			return err
		}
	}
	return nil
}

func provisionNatsTopology(ctx *pulumi.Context, name string, args *NatsServiceArgs, s natsSettings, d natsMemberDeployment,
	members []natsMember, logGroup *cloudwatch.LogGroup, group pulumi.StringOutput, roles roleSettings, tags pulumi.StringMap,
	child pulumi.ResourceOption,
) (pulumi.StringArrayOutput, error) {
	urls := natsMembersURLs(members, nil)
	if args.Topology == nil {
		return urls, nil
	}
	a := args.Topology
	name += "-topology"
	jobGroup, groupWaits, err := newNatsTopologyGroup(ctx, name, d.net.vpcId, group, tags, child)
	if err != nil {
		return pulumi.StringArrayOutput{}, err
	}
	role, waits, err := newTaskRole(ctx, name+"-execution-role", roles, []string{ecsTaskExecutionPolicy}, tags, []pulumi.ResourceOption{child})
	if err != nil {
		return pulumi.StringArrayOutput{}, err
	}
	seed := pulumi.String("").ToStringOutput()
	if a.SeedSecretArn != nil {
		seed = a.SeedSecretArn.ToStringOutput().ApplyT(func(value string) (string, error) {
			if !natsSeedSecretArnShape.MatchString(value) {
				return "", core.InputErrorf("topology.seedSecretArn", "topology.seedSecretArn must be the full Secrets Manager ARN of the topology user's seed")
			}
			return value, nil
		}).(pulumi.StringOutput)
		policy, err := newInlinePolicy(ctx, name+"-seed-read", role.Name,
			seed.ApplyT(rendering.SecretReadPolicy).(pulumi.StringOutput), []pulumi.ResourceOption{child})
		if err != nil {
			return pulumi.StringArrayOutput{}, err
		}
		waits = append(waits, policy)
	}
	definitions := pulumi.All(urls, seed, logGroup.Name, d.region).ApplyT(func(v []any) string {
		return natsTopologyDefinitions(a, v[0].([]string), v[1].(string), v[2].(string), v[3].(string))
	}).(pulumi.StringOutput)
	taskArgs := fargateTask{
		family: s.family + "-topology", cpu: "256", memory: "512", executionRoleArn: role.Arn, taskRoleArn: a.TaskRoleArn,
		containerDefinitions: definitions, tags: tags,
	}.args()
	if a.NatsAudience != "" {
		taskArgs.Volumes = ecs.TaskDefinitionVolumeArray{ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(natsTopologyTokenVolume)}}
	}
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs, child, pulumi.DependsOn(waits))
	if err != nil {
		return pulumi.StringArrayOutput{}, err
	}
	_, subnets := d.net.exported()
	inputs := []any{d.cluster, task.Arn, jobGroup, logGroup.Name, subnets, d.region}
	triggers := pulumi.Array{task.Arn}
	for _, member := range members {
		inputs = append(inputs, member.service.ID().ToStringOutput(), member.task.Arn)
		triggers = append(triggers, member.service.ID(), member.task.Arn)
	}
	script := pulumi.All(inputs...).ApplyT(func(v []any) (string, error) {
		var before strings.Builder
		for i := 6; i < len(v); i += 2 {
			gate, err := bucketNATSWaitScript(v[i].(string), v[i+1].(string))
			if err != nil {
				return "", err
			}
			before.WriteString(gate)
		}
		job := onceTask{
			cluster: v[0].(string), taskDefinitionArn: v[1].(string), securityGroup: v[2].(string),
			logGroup: v[3].(string), subnets: v[4].([]string), region: v[5].(string),
			containerName: natsTopologyContainer, exitContainer: natsTopologyContainer, waitMinutes: 30,
		}
		if a.NatsAudience != "" {
			job.otherContainers = []string{natsTopologyTokenVolume}
		}
		return before.String() + runOnceScript(job), nil
	}).(pulumi.StringOutput)
	timeout := (time.Duration(len(members))*core.NATSDeploymentWait + 35*time.Minute).String()
	command, err := local.NewCommand(ctx, name+"-apply", &local.CommandArgs{
		Create: script, Update: script, Interpreter: pulumi.ToStringArray([]string{"/bin/bash", "-c"}), Triggers: triggers,
	}, child, pulumi.DependsOn(append(groupWaits, d.waits...)), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: timeout, Update: timeout}))
	if err != nil {
		return pulumi.StringArrayOutput{}, err
	}
	return natsMembersURLs(members, command), nil
}

func newNatsTopologyGroup(ctx *pulumi.Context, name string, vpc, natsGroup pulumi.StringInput, tags pulumi.StringMap, opts ...pulumi.ResourceOption) (pulumi.StringOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId: vpc, Description: pulumi.String("NATS topology provisioning job"), Tags: tags,
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	client, err := natsGroupRule(ctx, name+"-egress-nats", "egress", rendering.NatsClientPort, group.ID(), natsGroup, opts...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	hub, err := natsGroupRule(ctx, name+"-ingress-nats", "ingress", rendering.NatsClientPort, natsGroup, group.ID(), opts...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	https, err := ec2.NewSecurityGroupRule(ctx, name+"-egress-https", &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("tcp"),
		FromPort: pulumi.Int(443), ToPort: pulumi.Int(443), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	return group.ID().ToStringOutput(), []pulumi.Resource{client, hub, https}, nil
}

func natsTopologyDefinitions(a *NatsTopologyArgs, urls []string, seed, logGroup, region string) string {
	var wait string
	for _, url := range urls {
		host := strings.TrimSuffix(strings.TrimPrefix(url, "nats://"), fmt.Sprintf(":%d", rendering.NatsClientPort))
		wait += `for attempt in $(seq 1 60); do getent ahostsv4 ` + core.ShellQuote(host) + ` >/dev/null && break; [ "$attempt" -lt 60 ] || { echo 'NATS Cloud Map did not return an IPv4 address' >&2; exit 1; }; sleep 2; done` + "\n"
	}
	args := " topology apply --set one --servers " + core.ShellQuote(strings.Join(urls, ",")) + " --stores " + core.ShellQuote(strings.Join(a.Stores, ",")) + " --admit-wait 5m --placement-wait 10m"
	env := []core.Object{environment(bus.CopiedBucketRepairEnvVar, "create")}
	if len(a.AddLanes) > 0 {
		env = append(env, environment(topology.AddLanesVariable, strings.Join(a.AddLanes, ",")))
	}
	main := core.Object{
		{Key: "name", Value: natsTopologyContainer}, {Key: "image", Value: a.Image}, {Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, natsTopologyContainer)},
		{Key: "environment", Value: env},
	}
	script := "set -eu\n" + wait
	var containers []core.Object
	if seed != "" {
		main = append(main, core.Field{Key: "secrets", Value: []core.Object{secretFrom(core.EnvNATSSeed, seed)}})
		script += "umask 077\nseed=$(mktemp)\ntrap 'rm -f \"$seed\"' EXIT\nprintf '%s' \"$NATS_NKEY_SEED\" > \"$seed\"\nunset NATS_NKEY_SEED\n" +
			core.EnvoyInfraExecutable + args + ` --seed-file "$seed"`
	} else {
		main = append(main, core.Field{Key: "mountPoints", Value: []core.Object{mountAt(natsTopologyTokenVolume, natsTopologyTokenDir, true)}})
		containers = append(containers, awsRoleTokenSidecar(a.Image, region, logGroup, natsTopologyTokenVolume, natsTopologyTokenDir, a.NatsAudience))
		token := natsTopologyTokenDir + "/token"
		script += "for attempt in $(seq 1 60); do [ -s " + token + ` ] && break; [ "$attempt" -lt 60 ] || { echo 'Topology role-token file did not appear' >&2; exit 1; }; sleep 2; done` + "\nexec " +
			core.EnvoyInfraExecutable + args + " --token-file " + token
	}
	main = append(main, core.Field{Key: "command", Value: []string{script}})
	return core.PyJSON(append([]core.Object{main}, containers...), core.PyJSONOptions{EnsureASCII: true})
}
