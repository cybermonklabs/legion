package aws

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const eventStoreType = "envoy-infra:aws:EventStore"

const (
	defaultEventStoreInstanceType = "m7g.large"
	defaultEventStoreDiskSizeGb   = 100
	eventStoreRootGb              = 20
	eventStoreDataDevice          = "/dev/sdf"
)

type EventStoreArgs struct {
	Image       string `pulumi:"image"`
	ReaderImage string `pulumi:"readerImage"`

	NatsUrls            pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsSeedSecretArn   pulumi.StringInput      `pulumi:"natsSeedSecretArn"`
	NatsSecurityGroupId pulumi.StringInput      `pulumi:"natsSecurityGroupId,optional"`

	VpcId             pulumi.StringInput `pulumi:"vpcId,optional"`
	SubnetId          pulumi.StringInput `pulumi:"subnetId,optional"`
	AvailabilityZone  pulumi.StringInput `pulumi:"availabilityZone,optional"`
	Clients           []TaskClientArgs   `pulumi:"clients,optional"`
	IngressCidrBlocks []string           `pulumi:"ingressCidrBlocks,optional"`

	ReplicaSubnetIds []pulumi.StringInput `pulumi:"replicaSubnetIds,optional"`
	ReplicaCount     *int                 `pulumi:"replicaCount,optional"`

	InstanceType string             `pulumi:"instanceType,optional"`
	AmiId        pulumi.StringInput `pulumi:"amiId,optional"`
	DiskSizeGb   *int               `pulumi:"diskSizeGb,optional"`
	SsmSessions  bool               `pulumi:"ssmSessions,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`

	Region           string            `pulumi:"region,optional"`
	LogGroupName     string            `pulumi:"logGroupName,optional"`
	LogRetentionDays *int              `pulumi:"logRetentionDays,optional"`
	BaseTags         map[string]string `pulumi:"baseTags,optional"`
}

type EventStore struct {
	pulumi.ResourceState
	HttpUrl                         pulumi.StringOutput `pulumi:"httpUrl"`
	NativeAddress                   pulumi.StringOutput `pulumi:"nativeAddress"`
	SchemaUser                      pulumi.StringOutput `pulumi:"schemaUser"`
	SchemaPassword                  pulumi.StringOutput `pulumi:"schemaPassword" provider:"secret"`
	SchemaPasswordSecretArn         pulumi.StringOutput `pulumi:"schemaPasswordSecretArn"`
	ReaderUser                      pulumi.StringOutput `pulumi:"readerUser"`
	ReaderPassword                  pulumi.StringOutput `pulumi:"readerPassword" provider:"secret"`
	ReaderPasswordSecretArn         pulumi.StringOutput `pulumi:"readerPasswordSecretArn"`
	DispatchReaderUser              pulumi.StringOutput `pulumi:"dispatchReaderUser"`
	DispatchReaderPassword          pulumi.StringOutput `pulumi:"dispatchReaderPassword" provider:"secret"`
	DispatchReaderPasswordSecretArn pulumi.StringOutput `pulumi:"dispatchReaderPasswordSecretArn"`
	InstanceId                      pulumi.StringOutput `pulumi:"instanceId"`
	VolumeId                        pulumi.StringOutput `pulumi:"volumeId"`
	SecurityGroupId                 pulumi.StringOutput `pulumi:"securityGroupId"`
	VpcId                           pulumi.StringOutput `pulumi:"vpcId"`
	SubnetId                        pulumi.StringOutput `pulumi:"subnetId"`
	LogGroupName                    pulumi.StringOutput `pulumi:"logGroupName"`
	RoleArn                         pulumi.StringOutput `pulumi:"roleArn"`
	BackupBucket                    pulumi.StringOutput `pulumi:"backupBucket"`
	BackupPrefix                    pulumi.StringOutput `pulumi:"backupPrefix"`
	ReplicaHttpUrl                  pulumi.StringOutput `pulumi:"replicaHttpUrl"`
	ReplicaNativeAddress            pulumi.StringOutput `pulumi:"replicaNativeAddress"`
	ReplicaInstanceId               pulumi.StringOutput `pulumi:"replicaInstanceId"`
}

type eventStoreSettings struct {
	instanceType, logGroupName   string
	diskSizeGb, logRetentionDays int
	replicaCount                 int
}

var imageByDigest = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)

var amiIdShape = regexp.MustCompile(`^ami-([0-9a-f]{8}|[0-9a-f]{17})$`)

func resolveEventStore(name string, args *EventStoreArgs) (eventStoreSettings, error) {
	if err := seededPlainInput(*args); err != nil {
		return eventStoreSettings{}, err
	}
	for _, in := range []struct{ input, image string }{{"image", args.Image}, {"readerImage", args.ReaderImage}} {
		if !imageByDigest.MatchString(in.image) {
			return eventStoreSettings{}, core.InputErrorf(in.input, "%s %q is not an image by digest, <repository>@sha256:<64 hex>: a tag can move, and each new instance pulls the image anew", in.input, in.image)
		}
	}
	for _, in := range []struct {
		input string
		set   bool
	}{{"natsUrls", args.NatsUrls != nil}, {"natsSeedSecretArn", args.NatsSeedSecretArn != nil}} {
		if !in.set {
			return eventStoreSettings{}, core.InputErrorf(in.input, "%s is required: the reader binds ClickHouse's durables on NATS as the hub's clickHouse user", in.input)
		}
	}
	if err := checkBothOrNeither("vpcId", args.VpcId != nil, "subnetId", args.SubnetId != nil); err != nil {
		return eventStoreSettings{}, err
	}
	if args.NatsSecurityGroupId != nil && args.SubnetId == nil {
		return eventStoreSettings{}, core.InputErrorf("natsSecurityGroupId", "natsSecurityGroupId names a group in your VPC, and without vpcId and subnetId the component makes a VPC of its own, which no rule can reach it from: give vpcId and subnetId")
	}
	if args.AvailabilityZone != nil && args.SubnetId == nil {
		return eventStoreSettings{}, core.InputErrorf("availabilityZone", "availabilityZone is the zone of subnetId, which is not given: the component's own network places its subnet itself")
	}
	if err := validateTaskIngress(1, nil, args.Clients, args.IngressCidrBlocks, true); err != nil {
		return eventStoreSettings{}, err
	}
	if ami, ok := args.AmiId.(pulumi.String); ok && !amiIdShape.MatchString(string(ami)) {
		return eventStoreSettings{}, core.InputErrorf("amiId", "amiId %q is not an AMI id, ami- and 8 or 17 hex digits", string(ami))
	}
	s := eventStoreSettings{
		instanceType:     cmp.Or(args.InstanceType, defaultEventStoreInstanceType),
		logGroupName:     cmp.Or(args.LogGroupName, "/ec2/"+name),
		diskSizeGb:       orInt(args.DiskSizeGb, defaultEventStoreDiskSizeGb),
		logRetentionDays: orInt(args.LogRetentionDays, defaultLogRetentionDays),
	}
	switch len(args.ReplicaSubnetIds) {
	case 0:
		s.replicaCount = orInt(args.ReplicaCount, 1)
		if s.replicaCount != 1 {
			return eventStoreSettings{}, core.InputErrorf("replicaCount", "replicaCount needs replicaSubnetIds to place a second ClickHouse server")
		}
	case eventstore.KeeperReplicas - 1:
		if args.SubnetId == nil {
			return eventStoreSettings{}, core.InputErrorf("replicaSubnetIds", "replicaSubnetIds needs vpcId and subnetId for the primary")
		}
		for i, subnet := range args.ReplicaSubnetIds {
			if subnet == nil {
				return eventStoreSettings{}, core.InputErrorf("replicaSubnetIds", "replicaSubnetIds[%d] must name a subnet", i)
			}
		}
		s.replicaCount = orInt(args.ReplicaCount, 2)
		if s.replicaCount != 1 && s.replicaCount != 2 {
			return eventStoreSettings{}, core.InputErrorf("replicaCount", "replicaCount must be 1 or 2")
		}
	default:
		return eventStoreSettings{}, core.InputErrorf("replicaSubnetIds", "replicaSubnetIds needs exactly two additional subnets in distinct availability zones in vpcId")
	}
	if s.diskSizeGb < 10 || s.diskSizeGb > 16384 {
		return eventStoreSettings{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d is not a size the data volume takes, 10 to 16384 GiB", s.diskSizeGb)
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return eventStoreSettings{}, err
	}
	suffixes := []string{"-instance-role"}
	if len(args.ReplicaSubnetIds) != 0 {
		suffixes = append(suffixes, "-keeper-1-instance-role", "-replica-instance-role")
	}
	if err := checkRoleNames(name, suffixes, args.NamePrefix); err != nil {
		return eventStoreSettings{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return eventStoreSettings{}, core.InputErrorf("baseTags", "%v", err)
	}
	return s, nil
}

func NewEventStore(ctx *pulumi.Context, name string, args *EventStoreArgs, opts ...pulumi.ResourceOption) (*EventStore, error) {
	if err := refuseSeededName(eventStoreType, name); err != nil {
		return nil, err
	}
	s, err := resolveEventStore(name, args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", eventStoreType, name, err)
	}
	for _, pkg := range []string{"aws", "random"} {
		if err := providers.Require(ctx.Context(), eventStoreType, pkg, opts...); err != nil {
			return nil, err
		}
	}
	checked := *args
	refuseSeedInputs(&checked, eventStoreType+" "+name)
	args = &checked

	comp := &EventStore{}
	if err := ctx.RegisterComponentResource(eventStoreType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, false)
	invoke := pulumi.Parent(comp)
	tags := serviceTags(args.BaseTags, name)

	var subnets []pulumi.StringInput
	if args.SubnetId != nil {
		subnets = []pulumi.StringInput{args.SubnetId}
	}
	network, err := resolveTaskNetwork(ctx, name, args.VpcId, subnets, tags, child, invoke)
	if err != nil {
		return nil, err
	}
	subnet := network.subnets[0].ToStringOutput()
	group, waits, err := newEventStoreGroup(ctx, name, network.vpcId, args.Clients, args.IngressCidrBlocks, tags, child)
	if err != nil {
		return nil, err
	}
	waits = append(waits, network.egress()...)
	if args.NatsSecurityGroupId != nil {
		rule, err := newGroupRule(ctx, name+"-nats-ingress", "ingress", args.NatsSecurityGroupId, group, rendering.NatsClientPort, child)
		if err != nil {
			return nil, err
		}
		waits = append(waits, rule)
	}

	var zone pulumi.StringOutput
	switch {
	case args.AvailabilityZone != nil:
		zone = args.AvailabilityZone.ToStringOutput()
	case network.made != nil:
		zone = network.made.zones.Index(pulumi.Int(0))
	default:
		zone = ec2.LookupSubnetOutput(ctx, ec2.LookupSubnetOutputArgs{Id: subnet}, invoke).AvailabilityZone()
	}
	snapshot, err := newEventStoreDataSnapshot(ctx, name, args, tags, child, invoke)
	if err != nil {
		return nil, err
	}
	primary, err := newEventStoreMachine(ctx, name, "The event store "+name, subnet, zone, group, snapshot, s.diskSizeGb, tags, child)
	if err != nil {
		return nil, err
	}

	logins, err := newEventStoreLogins(ctx, name, tags, child)
	if err != nil {
		return nil, err
	}
	logGroup, err := newLogGroup(ctx, name+"-log-group", s.logGroupName, s.logRetentionDays, tags, child)
	if err != nil {
		return nil, err
	}
	region := resolveRegion(ctx, args.Region, invoke)
	role, profile, roleWaits, err := newEventStoreRole(ctx, name, args, logins.busWriter.secretArn, logGroup.Arn, tags, child)
	if err != nil {
		return nil, err
	}
	waits = append(waits, roleWaits...)

	bucket, backupWaits, err := newEventStoreBackup(ctx, name, role, tags, child)
	if err != nil {
		return nil, err
	}
	waits = append(waits, backupWaits...)
	backupURL := pulumi.Sprintf("https://%s/%s", bucket.BucketRegionalDomainName, eventStoreBackupPrefix)
	ami := eventStoreAmi(ctx, name, args.AmiId, s.instanceType, invoke)
	keeperHosts := pulumi.StringArray{}.ToStringArrayOutput()
	var replicaPlace eventStorePlacement
	if len(args.ReplicaSubnetIds) != 0 {
		ensemble, err := newEventStoreEnsemble(ctx, name, args, network.vpcId, group, ami, snapshot, s, tags, child, invoke)
		if err != nil {
			return nil, err
		}
		keeperHosts, replicaPlace = ensemble.hosts, ensemble.replica
		waits = append(waits, ensemble.waits...)
	}

	start := func(machine eventStoreMachine, hostRole *iam.Role, hostProfile *iam.InstanceProfile, standby bool,
		hostWaits []pulumi.Resource, waitFor ...pulumi.Resource,
	) (*ec2.Instance, *ssm.Association, error) {
		config := pulumi.All(machine.volume.ID(), args.NatsUrls, args.NatsSeedSecretArn, logins.busWriter.secretArn, logGroup.Name, region,
			logins.usersXML(), machine.eni.PrivateIp, keeperHosts, backupURL).ApplyT(func(v []any) (string, error) {
			readerEnv, err := eventstore.ReaderEnv(v[1].([]string), eventStoreSeedMount, eventStoreServer+":"+strconv.Itoa(eventstore.NativePort))
			if err != nil {
				return "", fmt.Errorf("%s %s: %w", eventStoreType, name, err)
			}
			return eventStoreHost{
				name:           machine.name,
				volumeID:       string(v[0].(pulumi.ID)),
				diskSizeGb:     s.diskSizeGb,
				image:          args.Image,
				readerImage:    args.ReaderImage,
				readerEnv:      readerEnv,
				seedSecret:     v[2].(string),
				passwordSecret: v[3].(string),
				logGroup:       v[4].(string),
				region:         v[5].(string),
				usersXML:       v[6].(string),
				address:        v[7].(string),
				keeperHosts:    v[8].([]string),
				backupURL:      v[9].(string),
				standby:        standby,
			}.commandDocument()
		}).(pulumi.StringOutput)
		dependencies := append(slices.Clone(waits), hostWaits...)
		instance, attachment, err := machine.start(ctx, s.instanceType, ami, hostProfile.Name, args.AmiId == nil, tags, child, dependencies)
		if err != nil {
			return nil, nil, err
		}
		dependencies = append(append(dependencies, attachment), waitFor...)
		association, err := newEventStoreAssociation(ctx, machine.name, instance, hostRole, config, args.SsmSessions, tags, child, dependencies)
		return instance, association, err
	}
	instance, primaryConfig, err := start(primary, role, profile, false, nil)
	if err != nil {
		return nil, err
	}
	comp.ReplicaHttpUrl = pulumi.String("").ToStringOutput()
	comp.ReplicaNativeAddress = pulumi.String("").ToStringOutput()
	comp.ReplicaInstanceId = pulumi.String("").ToStringOutput()
	if s.replicaCount == 2 {
		replica, err := newEventStoreMachine(ctx, name+"-replica", "A replica of the event store "+name,
			replicaPlace.subnet, replicaPlace.zone, group, snapshot, s.diskSizeGb, tags, child)
		if err != nil {
			return nil, err
		}
		replicaRole, replicaProfile, replicaWaits, err := newEventStoreRole(ctx, replica.name, args, logins.busWriter.secretArn, logGroup.Arn, tags, child)
		if err != nil {
			return nil, err
		}
		readBackups, err := newInlinePolicy(ctx, replica.name+"-instance-backups-read", replicaRole.Name, bucket.Arn.ApplyT(func(arn string) string {
			return policyDocument(allow("s3:ListBucket", arn), allow("s3:GetObject", arn+"/"+eventStoreBackupPrefix+"*"))
		}).(pulumi.StringOutput), child)
		if err != nil {
			return nil, err
		}
		instance, _, err := start(replica, replicaRole, replicaProfile, true, append(replicaWaits, readBackups), primaryConfig)
		if err != nil {
			return nil, err
		}
		comp.ReplicaHttpUrl = pulumi.Sprintf("http://%s:%d", replica.eni.PrivateIp, eventstore.HTTPPort)
		comp.ReplicaNativeAddress = pulumi.Sprintf("%s:%d", replica.eni.PrivateIp, eventstore.NativePort)
		comp.ReplicaInstanceId = instance.ID().ToStringOutput()
	}

	comp.HttpUrl = pulumi.Sprintf("http://%s:%d", primary.eni.PrivateIp, eventstore.HTTPPort)
	comp.NativeAddress = pulumi.Sprintf("%s:%d", primary.eni.PrivateIp, eventstore.NativePort)
	comp.SchemaUser, comp.SchemaPassword, comp.SchemaPasswordSecretArn = logins.schema.outputs()
	comp.ReaderUser, comp.ReaderPassword, comp.ReaderPasswordSecretArn = logins.reader.outputs()
	comp.DispatchReaderUser, comp.DispatchReaderPassword, comp.DispatchReaderPasswordSecretArn = logins.dispatchReader.outputs()
	comp.InstanceId = instance.ID().ToStringOutput()
	comp.VolumeId = primary.volume.ID().ToStringOutput()
	comp.SecurityGroupId = group
	comp.VpcId, _ = network.exported()
	comp.SubnetId = subnet
	comp.LogGroupName = logGroup.Name
	comp.RoleArn = role.Arn
	comp.BackupBucket = bucket.ID().ToStringOutput()
	comp.BackupPrefix = pulumi.String(eventStoreBackupPrefix).ToStringOutput()
	return comp, nil
}

func newEventStoreGroup(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, clients []TaskClientArgs, blocks []string,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (pulumi.StringOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId: vpcId, Description: pulumi.String("The event store " + name), Tags: tags,
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	var rules []pulumi.Resource
	for _, port := range []int{eventstore.HTTPPort, eventstore.NativePort} {
		add := func(suffix string, cidrs pulumi.StringArray, source pulumi.StringInput) error {
			rule, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-ingress-"+strconv.Itoa(port)+"-"+suffix, &ec2.SecurityGroupRuleArgs{
				Type: pulumi.String("ingress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("tcp"),
				FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), CidrBlocks: cidrs, SourceSecurityGroupId: source,
			}, child...)
			rules = append(rules, rule)
			return err
		}
		for _, block := range blocks {
			if err := add("cidr-"+cidrRuleName.Replace(block), pulumi.StringArray{pulumi.String(block)}, nil); err != nil {
				return pulumi.StringOutput{}, nil, err
			}
		}
		for _, client := range clients {
			if err := add("client-"+client.Key, nil, client.SecurityGroupId); err != nil {
				return pulumi.StringOutput{}, nil, err
			}
		}
	}
	egress, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-egress", &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("-1"),
		FromPort: pulumi.Int(0), ToPort: pulumi.Int(0), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	return group.ID().ToStringOutput(), append(rules, egress), nil
}

func eventStoreAmi(ctx *pulumi.Context, name string, amiId pulumi.StringInput, instanceType string, invoke pulumi.InvokeOption) pulumi.StringInput {
	if amiId != nil {
		return amiId.ToStringOutput().ApplyT(func(ami string) (string, error) {
			if !amiIdShape.MatchString(ami) {
				return "", fmt.Errorf("%s %s: %w", eventStoreType, name,
					core.InputErrorf("amiId", "amiId %q is not an AMI id, ami- and 8 or 17 hex digits", ami))
			}
			return ami, nil
		}).(pulumi.StringOutput)
	}
	arch := ec2.GetInstanceTypeOutput(ctx, ec2.GetInstanceTypeOutputArgs{InstanceType: pulumi.String(instanceType)}, invoke).
		SupportedArchitectures().ApplyT(func(archs []string) string {
		if slices.Contains(archs, "arm64") {
			return "arm64"
		}
		return "x86_64"
	}).(pulumi.StringOutput)
	return pulumi.Unsecret(ssm.LookupParameterOutput(ctx, ssm.LookupParameterOutputArgs{
		Name: pulumi.Sprintf("/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-%s", arch),
	}, invoke).InsecureValue()).(pulumi.StringOutput)
}

func newEventStoreRole(ctx *pulumi.Context, name string, args *EventStoreArgs, passwordSecret, logGroupArn pulumi.StringOutput,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (*iam.Role, *iam.InstanceProfile, []pulumi.Resource, error) {
	role, profile, waits, err := newEventStoreManagedHost(ctx, name, args, tags, child)
	if err != nil {
		return nil, nil, nil, err
	}
	read, err := newInlinePolicy(ctx, name+"-instance-secrets-read", role.Name,
		pulumi.All(args.NatsSeedSecretArn, passwordSecret).ApplyT(func(v []any) string {
			return secretReadPolicy(v[0].(string), v[1].(string))
		}).(pulumi.StringOutput), child)
	if err != nil {
		return nil, nil, nil, err
	}
	logs, err := newInlinePolicy(ctx, name+"-instance-logs-write", role.Name, logGroupArn.ApplyT(func(arn string) string {
		return policyDocument(allow([]string{"logs:CreateLogStream", "logs:PutLogEvents"}, arn+":log-stream:*"))
	}).(pulumi.StringOutput), child)
	if err != nil {
		return nil, nil, nil, err
	}
	return role, profile, append(waits, read, logs), nil
}

func newEventStoreManagedHost(ctx *pulumi.Context, name string, args *EventStoreArgs, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (*iam.Role, *iam.InstanceProfile, []pulumi.Resource, error) {
	path := cmp.Or(args.IamPath, "/")
	roleArgs := &iam.RoleArgs{
		AssumeRolePolicy:    pulumi.String(trustPolicy("ec2.amazonaws.com")),
		Path:                pulumi.String(path),
		Tags:                tags,
		PermissionsBoundary: args.PermissionsBoundaryArn,
	}
	if args.NamePrefix != "" {
		roleArgs.NamePrefix = pulumi.String(args.NamePrefix)
	}
	role, err := iam.NewRole(ctx, name+"-instance-role", roleArgs, child...)
	if err != nil {
		return nil, nil, nil, err
	}
	profile, err := iam.NewInstanceProfile(ctx, name+"-instance-profile", &iam.InstanceProfileArgs{
		Role: role.Name, Path: pulumi.String(path), Tags: tags,
	}, child...)
	if err != nil {
		return nil, nil, nil, err
	}
	return role, profile, []pulumi.Resource{role, profile}, nil
}
