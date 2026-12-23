package aws

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ebs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

// eventStoreType is the component's token, registered as a constant for the reason natsServiceType
// gives.
const eventStoreType = "envoy-infra:aws:EventStore"

// The defaults of what the instance and its data volume are made of: a Graviton instance with 8 GiB
// of memory, and 100 GiB of gp3, as gcp:EventStore's claim.
const (
	defaultEventStoreInstanceType = "m7g.large"
	defaultEventStoreDiskSizeGb   = 100
	// eventStoreRootGb is the instance's root volume: the AMI, Docker and the two images, which
	// together outgrow the AMI's own 8 GiB.
	eventStoreRootGb = 20
	// eventStoreDataDevice is the name the data volume is attached under. A Nitro instance shows it
	// as an NVMe device whatever this name is, so the instance finds it by its volume id.
	eventStoreDataDevice = "/dev/sdf"
)

// EventStoreArgs are the inputs of an envoy-infra:aws:EventStore: the event store's ClickHouse and
// its bus reader on one EC2 instance, with ClickHouse's data on an EBS volume that outlives the
// instance. Only what has no safe value is required: the two images, the NATS servers and the
// reader's seed. Every other input names an existing piece or sets a value; left out, the component
// makes the piece or derives the value from its name (resolveEventStore).
type EventStoreArgs struct {
	// The ClickHouse server's image and the bus reader's (Redpanda Connect), each by digest, which
	// a tag would not hold: a new instance pulls each image anew. Each must be pullable with no
	// registry login, since the instance runs Docker with none.
	Image       string `pulumi:"image"`
	ReaderImage string `pulumi:"readerImage"`

	// The NATS servers the reader binds ClickHouse's durables on, and the Secrets Manager secret
	// whose whole value is the nkey seed of the hub's clickHouse user. natsSecurityGroupId, when
	// given, is the NATS service's group: the component admits its instance there on NATS's client
	// port, so the NATS service needs no rule naming the store, which would wait for the store.
	NatsUrls            pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsSeedSecretArn   pulumi.StringInput      `pulumi:"natsSeedSecretArn"`
	NatsSecurityGroupId pulumi.StringInput      `pulumi:"natsSecurityGroupId,optional"`

	// The instance's network: vpcId with subnetId names it, subnetId the instance's subnet, whose
	// zone the data volume is made in, availabilityZone, or read through the provider when it is
	// unset; neither, the component makes its own (newNetwork) and runs in its first private
	// subnet. clients and ingressCidrBlocks are what its group admits on both of ClickHouse's
	// ports, and nothing else is. Dispatch reaches the store through a Dispatch peers entry naming
	// the store's group, which also opens Dispatch's own egress to it: a client here must allow
	// its own egress to the store.
	VpcId             pulumi.StringInput `pulumi:"vpcId,optional"`
	SubnetId          pulumi.StringInput `pulumi:"subnetId,optional"`
	AvailabilityZone  pulumi.StringInput `pulumi:"availabilityZone,optional"`
	Clients           []TaskClientArgs   `pulumi:"clients,optional"`
	IngressCidrBlocks []string           `pulumi:"ingressCidrBlocks,optional"`

	// The instance: its type (unset: m7g.large), its AMI (unset: the latest Amazon Linux 2023 of the
	// type's architecture, read at each preview and ignored once the instance exists), and the data
	// volume's size in GiB. amiId is an Input, since a deployment may make the AMI in the same
	// program, such as a copy encrypted under a key of its own. ssmSessions attaches AWS's
	// AmazonSSMManagedInstanceCore to the instance's role, so an operator can open a shell on it
	// through Session Manager.
	InstanceType string             `pulumi:"instanceType,optional"`
	AmiId        pulumi.StringInput `pulumi:"amiId,optional"`
	DiskSizeGb   *int               `pulumi:"diskSizeGb,optional"`
	SsmSessions  bool               `pulumi:"ssmSessions,optional"`

	// What the instance's role takes, as for NatsServiceArgs: a permissions boundary, an IAM path
	// ("/" unset) and a prefix of its physical name (unset, Pulumi names it from its logical name).
	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`

	Region           string            `pulumi:"region,optional"`       // the containers' awslogs-region and the secrets' region; unset: the aws provider's
	LogGroupName     string            `pulumi:"logGroupName,optional"` // unset: /ec2/<N>
	LogRetentionDays *int              `pulumi:"logRetentionDays,optional"`
	BaseTags         map[string]string `pulumi:"baseTags,optional"` // the component adds `service`
}

// EventStore is the event store's ClickHouse and its bus reader on one EC2 instance.
type EventStore struct {
	pulumi.ResourceState
	// Where Dispatch and the readers reach ClickHouse: http://<address>:8123 and <address>:9000, the
	// address of the store's network interface, which outlives the instance.
	HttpUrl       pulumi.StringOutput `pulumi:"httpUrl"`
	NativeAddress pulumi.StringOutput `pulumi:"nativeAddress"`
	// Each login a deployment hands out: its name, its password, and the secret holding the
	// password, which an ECS task reads as aws:Dispatch's eventStore does.
	SchemaUser                      pulumi.StringOutput `pulumi:"schemaUser"`
	SchemaPassword                  pulumi.StringOutput `pulumi:"schemaPassword" provider:"secret"`
	SchemaPasswordSecretArn         pulumi.StringOutput `pulumi:"schemaPasswordSecretArn"`
	ReaderUser                      pulumi.StringOutput `pulumi:"readerUser"`
	ReaderPassword                  pulumi.StringOutput `pulumi:"readerPassword" provider:"secret"`
	ReaderPasswordSecretArn         pulumi.StringOutput `pulumi:"readerPasswordSecretArn"`
	DispatchReaderUser              pulumi.StringOutput `pulumi:"dispatchReaderUser"`
	DispatchReaderPassword          pulumi.StringOutput `pulumi:"dispatchReaderPassword" provider:"secret"`
	DispatchReaderPasswordSecretArn pulumi.StringOutput `pulumi:"dispatchReaderPasswordSecretArn"`
	// What the store runs on, named or made.
	InstanceId      pulumi.StringOutput `pulumi:"instanceId"`
	VolumeId        pulumi.StringOutput `pulumi:"volumeId"`
	SecurityGroupId pulumi.StringOutput `pulumi:"securityGroupId"`
	VpcId           pulumi.StringOutput `pulumi:"vpcId"`
	SubnetId        pulumi.StringOutput `pulumi:"subnetId"`
	LogGroupName    pulumi.StringOutput `pulumi:"logGroupName"`
	RoleArn         pulumi.StringOutput `pulumi:"roleArn"`
}

// eventStoreSettings are an EventStore's inputs with each value left out replaced by its default.
type eventStoreSettings struct {
	instanceType, logGroupName   string
	diskSizeGb, logRetentionDays int
}

// imageByDigest is an image reference pinned by digest.
var imageByDigest = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)

// amiIdShape is an AMI's id.
var amiIdShape = regexp.MustCompile(`^ami-([0-9a-f]{8}|[0-9a-f]{17})$`)

// resolveEventStore refuses the inputs NewEventStore cannot build a working store from, each a
// core.InputError naming its input, and returns the settings it builds from.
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
	// A task group's rules for its sources, but two: the store's group admits no VPC CIDR of its
	// own, so a block equal to the made network's duplicates no rule; and it may name no source,
	// for a store Dispatch reaches through its peers entry alone. Hence one subnet and the VPC flag.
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
	if s.diskSizeGb < 10 || s.diskSizeGb > 16384 {
		return eventStoreSettings{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d is not a size the data volume takes, 10 to 16384 GiB", s.diskSizeGb)
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return eventStoreSettings{}, err
	}
	if err := checkRoleNames(name, []string{"-instance-role"}, args.NamePrefix); err != nil {
		return eventStoreSettings{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return eventStoreSettings{}, core.InputErrorf("baseTags", "%v", err)
	}
	return s, nil
}

// NewEventStore registers the event store. It resolves its inputs (resolveEventStore), then
// requires an aws and a random provider, and only then registers anything. Each child is named
// <name>-<part>. What the consumer names it runs on; what it leaves out the component makes. Reads
// it makes through its aws provider (the region, the zones, the subnet's zone, the default AMI) go
// through the component, so they take the provider the consumer passed.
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

	// The instance's address is this interface's, which outlives the instance, so httpUrl, and the
	// Dispatch task definition that holds it, stay as they are when the instance is replaced.
	eni, err := ec2.NewNetworkInterface(ctx, name+"-eni", &ec2.NetworkInterfaceArgs{
		SubnetId:       subnet,
		SecurityGroups: pulumi.StringArray{group},
		Description:    pulumi.String("The event store " + name),
		Tags:           tags,
	}, child...)
	if err != nil {
		return nil, err
	}
	// The subnet's zone: the one the consumer gives, the zone the component's own network put its
	// subnet in, or else the named subnet's, read through the provider.
	var zone pulumi.StringOutput
	switch {
	case args.AvailabilityZone != nil:
		zone = args.AvailabilityZone.ToStringOutput()
	case network.made != nil:
		zone = network.made.zones.Index(pulumi.Int(0))
	default:
		zone = ec2.LookupSubnetOutput(ctx, ec2.LookupSubnetOutputArgs{Id: subnet}, invoke).AvailabilityZone()
	}
	// The store's data, protected and kept in AWS when the component no longer declares it, so no
	// update, replacement or destroy deletes the event store with it.
	volume, err := ebs.NewVolume(ctx, name+"-data", &ebs.VolumeArgs{
		AvailabilityZone: zone,
		Size:             pulumi.Int(s.diskSizeGb),
		Type:             pulumi.String("gp3"),
		Encrypted:        pulumi.Bool(true),
		Tags:             tags,
	}, withOpts(child, pulumi.Protect(true), pulumi.RetainOnDelete(true))...)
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

	userData := pulumi.All(volume.ID(), args.NatsUrls, args.NatsSeedSecretArn, logins.busWriter.secretArn, logGroup.Name, region,
		logins.usersXML()).ApplyT(func(v []any) (string, error) {
		readerEnv, err := eventstore.ReaderEnv(v[1].([]string), eventStoreSeedMount,
			eventStoreServer+":"+strconv.Itoa(eventstore.NativePort))
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", eventStoreType, name, err)
		}
		return eventStoreHost{
			name:           name,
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
		}.userData()
	}).(pulumi.StringOutput)

	instanceOpts := []pulumi.ResourceOption{
		pulumi.DependsOn(waits),
		// The interface and the volume are one instance's at a time: the old one goes first.
		pulumi.DeleteBeforeReplace(true),
	}
	if args.AmiId == nil {
		// The default AMI is the latest one, read at each preview: a new release must not replace
		// the instance at the next update.
		instanceOpts = append(instanceOpts, pulumi.IgnoreChanges([]string{"ami"}))
	}
	instance, err := ec2.NewInstance(ctx, name+"-instance", &ec2.InstanceArgs{
		Ami:                eventStoreAmi(ctx, name, args.AmiId, s.instanceType, invoke),
		InstanceType:       pulumi.String(s.instanceType),
		IamInstanceProfile: profile.Name,
		PrimaryNetworkInterface: ec2.InstancePrimaryNetworkInterfaceArgs{
			NetworkInterfaceId: eni.ID(), DeleteOnTermination: pulumi.Bool(false),
		},
		// IMDSv2 alone, one hop: the containers, a hop further on Docker's bridge, cannot take the
		// instance's credentials, which read the reader's secrets.
		MetadataOptions: ec2.InstanceMetadataOptionsArgs{
			HttpEndpoint: pulumi.String("enabled"), HttpTokens: pulumi.String("required"), HttpPutResponseHopLimit: pulumi.Int(1),
		},
		MaintenanceOptions: ec2.InstanceMaintenanceOptionsArgs{AutoRecovery: pulumi.String("default")},
		// The root volume alone takes the instance's tags here: the data volume is a resource of its
		// own, whose tags volumeTags would rewrite at each refresh.
		RootBlockDevice: ec2.InstanceRootBlockDeviceArgs{
			VolumeType: pulumi.String("gp3"), VolumeSize: pulumi.Int(eventStoreRootGb), Encrypted: pulumi.Bool(true),
			DeleteOnTermination: pulumi.Bool(true), Tags: tags,
		},
		// cloud-init writes the files and enables the units once per instance, so a changed user data
		// takes a new instance, which attaches the same volume and interface. The user data names
		// the data volume's size, so a larger one takes a new instance too, whose boot grows the
		// filesystem to it.
		UserDataBase64:          userData,
		UserDataReplaceOnChange: pulumi.Bool(true),
		Tags:                    tags,
	}, withOpts(child, instanceOpts...)...)
	if err != nil {
		return nil, err
	}
	// The instance is stopped before the volume is detached, so ClickHouse shuts down and the
	// filesystem is unmounted rather than losing the writes in flight.
	if _, err := ec2.NewVolumeAttachment(ctx, name+"-data-attachment", &ec2.VolumeAttachmentArgs{
		DeviceName:                  pulumi.String(eventStoreDataDevice),
		InstanceId:                  instance.ID(),
		VolumeId:                    volume.ID(),
		StopInstanceBeforeDetaching: pulumi.Bool(true),
	}, withOpts(child, pulumi.DeleteBeforeReplace(true))...); err != nil {
		return nil, err
	}

	comp.HttpUrl = pulumi.Sprintf("http://%s:%d", eni.PrivateIp, eventstore.HTTPPort)
	comp.NativeAddress = pulumi.Sprintf("%s:%d", eni.PrivateIp, eventstore.NativePort)
	comp.SchemaUser, comp.SchemaPassword, comp.SchemaPasswordSecretArn = logins.schema.outputs()
	comp.ReaderUser, comp.ReaderPassword, comp.ReaderPasswordSecretArn = logins.reader.outputs()
	comp.DispatchReaderUser, comp.DispatchReaderPassword, comp.DispatchReaderPasswordSecretArn = logins.dispatchReader.outputs()
	comp.InstanceId = instance.ID().ToStringOutput()
	comp.VolumeId = volume.ID().ToStringOutput()
	comp.SecurityGroupId = group
	comp.VpcId, _ = network.exported()
	comp.SubnetId = subnet
	comp.LogGroupName = logGroup.Name
	comp.RoleArn = role.Arn
	return comp, nil
}

// newEventStoreGroup registers <name>-sg, the instance's group: <name>-sg-ingress-<port>-cidr-<block>
// and <name>-sg-ingress-<port>-client-<key> on each of ClickHouse's HTTP and native ports, and
// <name>-sg-egress to any IPv4 address, for the image pulls, the secrets, the logs and NATS. The
// provider takes the group's own allow-all egress away as it creates the group, so it returns the
// rules for the instance to wait for.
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

// eventStoreAmi is amiId, refused once it resolves to no AMI id, or, when it is unset, the latest
// Amazon Linux 2023 AMI of instanceType's architecture, arm64 when the type runs it and x86_64
// otherwise, each read through the component's aws provider (ec2:DescribeInstanceTypes, then
// ssm:GetParameter of AWS's public parameter). The provider marks every parameter's value
// sensitive, and the SDK then the whole read, but a public AMI's id is no secret: a preview shows
// it.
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

// newEventStoreRole registers <name>-instance-role, the role the instance runs as, with
// <name>-instance-secrets-read (the reader's NATS seed and ClickHouse password),
// <name>-instance-logs-write (Docker's awslogs driver, on the store's log group alone), AWS's
// AmazonSSMManagedInstanceCore as <name>-instance-role-policy-0 with ssmSessions, and the
// instance profile <name>-instance-profile. It returns the role, the profile and what the instance
// waits for, so its first boot can read its secrets and log.
func newEventStoreRole(ctx *pulumi.Context, name string, args *EventStoreArgs, passwordSecret, logGroupArn pulumi.StringOutput,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (*iam.Role, *iam.InstanceProfile, []pulumi.Resource, error) {
	path := cmp.Or(args.IamPath, "/")
	roleArgs := &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(trustPolicy("ec2.amazonaws.com")),
		Path:             pulumi.String(path),
		Tags:             tags,
	}
	if args.PermissionsBoundaryArn != nil {
		roleArgs.PermissionsBoundary = args.PermissionsBoundaryArn
	}
	if args.NamePrefix != "" {
		roleArgs.NamePrefix = pulumi.String(args.NamePrefix)
	}
	role, err := iam.NewRole(ctx, name+"-instance-role", roleArgs, child...)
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
	waits := []pulumi.Resource{role, read, logs}
	if args.SsmSessions {
		attachment, err := iam.NewRolePolicyAttachment(ctx, name+"-instance-role-policy-0", &iam.RolePolicyAttachmentArgs{
			Role: role.Name, PolicyArn: pulumi.String(string(iam.ManagedPolicyAmazonSSMManagedInstanceCore)),
		}, child...)
		if err != nil {
			return nil, nil, nil, err
		}
		waits = append(waits, attachment)
	}
	profile, err := iam.NewInstanceProfile(ctx, name+"-instance-profile", &iam.InstanceProfileArgs{
		Role: role.Name, Path: pulumi.String(path), Tags: tags,
	}, child...)
	if err != nil {
		return nil, nil, nil, err
	}
	return role, profile, append(waits, profile), nil
}
