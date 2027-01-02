package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ebs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
)

type eventStoreMachine struct {
	name   string
	eni    *ec2.NetworkInterface
	volume *ebs.Volume
}

func newEventStoreMachine(ctx *pulumi.Context, name, description string, subnet, zone, group, snapshot pulumi.StringInput,
	size int, tags pulumi.StringMap, child []pulumi.ResourceOption,
) (eventStoreMachine, error) {
	eni, err := ec2.NewNetworkInterface(ctx, name+"-eni", &ec2.NetworkInterfaceArgs{
		SubnetId:       subnet,
		SecurityGroups: pulumi.StringArray{group},
		Description:    pulumi.String(description),
		Tags:           tags,
	}, child...)
	if err != nil {
		return eventStoreMachine{}, err
	}
	volume, err := ebs.NewVolume(ctx, name+"-data", &ebs.VolumeArgs{
		AvailabilityZone: zone,
		Size:             pulumi.Int(size),
		Type:             pulumi.String("gp3"),
		Encrypted:        pulumi.Bool(true),
		SnapshotId:       snapshot,
		Tags:             tags,
	}, withOpts(child, pulumi.Protect(true), pulumi.RetainOnDelete(true), pulumi.IgnoreChanges([]string{"snapshotId"}))...)
	if err != nil {
		return eventStoreMachine{}, err
	}
	return eventStoreMachine{name, eni, volume}, nil
}

func (m eventStoreMachine) start(ctx *pulumi.Context, instanceType string, ami pulumi.StringInput, profile pulumi.StringPtrInput,
	defaultAMI bool, tags pulumi.StringMap, child []pulumi.ResourceOption, waits []pulumi.Resource,
) (*ec2.Instance, *ec2.VolumeAttachment, error) {
	ignored := []string{"userDataBase64"}
	var userData pulumi.StringPtrInput
	if defaultAMI {
		ignored = append(ignored, "ami")
		encoded, err := eventStoreUserData(eventStoreBootstrap)
		if err != nil {
			return nil, nil, err
		}
		userData = pulumi.String(encoded)
	}
	instanceOpts := withOpts(child, pulumi.DependsOn(waits), pulumi.DeleteBeforeReplace(true), pulumi.IgnoreChanges(ignored))
	instance, err := ec2.NewInstance(ctx, m.name+"-instance", &ec2.InstanceArgs{
		Ami:                ami,
		InstanceType:       pulumi.String(instanceType),
		IamInstanceProfile: profile,
		PrimaryNetworkInterface: ec2.InstancePrimaryNetworkInterfaceArgs{
			NetworkInterfaceId: m.eni.ID(),
		},
		MetadataOptions: ec2.InstanceMetadataOptionsArgs{
			HttpEndpoint: pulumi.String("enabled"), HttpTokens: pulumi.String("required"), HttpPutResponseHopLimit: pulumi.Int(1),
		},
		MaintenanceOptions: ec2.InstanceMaintenanceOptionsArgs{AutoRecovery: pulumi.String("default")},
		RootBlockDevice: ec2.InstanceRootBlockDeviceArgs{
			VolumeType: pulumi.String("gp3"), VolumeSize: pulumi.Int(eventStoreRootGb), Encrypted: pulumi.Bool(true),
			DeleteOnTermination: pulumi.Bool(true), Tags: tags,
		},
		UserDataBase64:          userData,
		UserDataReplaceOnChange: pulumi.Bool(true),
		Tags:                    tags,
	}, instanceOpts...)
	if err != nil {
		return nil, nil, err
	}
	attachment, err := ec2.NewVolumeAttachment(ctx, m.name+"-data-attachment", &ec2.VolumeAttachmentArgs{
		DeviceName:                  pulumi.String(eventStoreDataDevice),
		InstanceId:                  instance.ID(),
		VolumeId:                    m.volume.ID(),
		StopInstanceBeforeDetaching: pulumi.Bool(true),
	}, withOpts(child, pulumi.DeleteBeforeReplace(true))...)
	return instance, attachment, err
}

func newEventStoreAssociation(ctx *pulumi.Context, name string, instance *ec2.Instance, role *iam.Role, content pulumi.StringInput,
	sessions bool, tags pulumi.StringMap, child []pulumi.ResourceOption, waits []pulumi.Resource,
) (*ssm.Association, error) {
	document, err := ssm.NewDocument(ctx, name+"-config", &ssm.DocumentArgs{
		Content:        content,
		DocumentFormat: pulumi.String("JSON"),
		DocumentType:   pulumi.String("Command"),
		Name:           pulumi.Sprintf("envoy-event-store-%s", instance.ID()),
		TargetType:     pulumi.String("/AWS::EC2::Instance"),
		Tags:           tags,
	}, child...)
	if err != nil {
		return nil, err
	}
	permissions := pulumi.All(instance.Arn, document.Name).ApplyT(func(values []any) (string, error) {
		return eventStoreAgentPolicy(values[0].(string), values[1].(string), sessions)
	}).(pulumi.StringOutput)
	grant, err := newInlinePolicy(ctx, name+"-instance-ssm", role.Name, permissions, child)
	if err != nil {
		return nil, err
	}
	return ssm.NewAssociation(ctx, name+"-config-apply", &ssm.AssociationArgs{
		Name:            document.Name,
		DocumentVersion: document.LatestVersion,
		Targets: ssm.AssociationTargetArray{
			ssm.AssociationTargetArgs{Key: pulumi.String("InstanceIds"), Values: pulumi.StringArray{instance.ID()}},
		},
		WaitForSuccessTimeoutSeconds: pulumi.Int(3600),
	}, withOpts(child, pulumi.DependsOn(append(slices.Clone(waits), grant)), pulumi.ReplaceOnChanges([]string{"documentVersion"}),
		pulumi.DeleteBeforeReplace(true), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "65m"}))...)
}

func eventStoreAgentPolicy(instanceARN, document string, sessions bool) (string, error) {
	instance, err := arn.Parse(instanceARN)
	if err != nil {
		return "", err
	}
	scope := fmt.Sprintf("arn:%s:ssm:%s:%s:", instance.Partition, instance.Region, instance.AccountID)
	status := allow("ssm:UpdateInstanceAssociationStatus", []string{instanceARN, scope + "association/*"})
	status = append(status, core.Field{Key: "Condition", Value: core.Object{
		{Key: "ArnEquals", Value: core.Object{{Key: "ec2:SourceInstanceARN", Value: instanceARN}}},
	}})
	statements := []core.Object{
		allow([]string{"ssm:UpdateInstanceInformation", "ssm:ListInstanceAssociations", "ssm:PutComplianceItems"}, instanceARN),
		allow("ssm:GetDocument", scope+"document/"+document),
		status,
		allow([]string{"ssmmessages:CreateControlChannel", "ssmmessages:OpenControlChannel"}, "*"),
	}
	if sessions {
		statements = append(statements,
			allow("ssmmessages:CreateDataChannel", "*"),
			allow("ssmmessages:OpenDataChannel", scope+"session/*"),
		)
	}
	return policyDocument(statements...), nil
}

type eventStorePlacement struct {
	subnet, zone pulumi.StringOutput
}

func eventStorePlacements(ctx *pulumi.Context, name string, args *EventStoreArgs, vpc pulumi.StringOutput, invoke pulumi.InvokeOption) []eventStorePlacement {
	subnets := append([]pulumi.StringInput{args.SubnetId}, args.ReplicaSubnetIds...)
	primaryZone := args.AvailabilityZone
	if primaryZone == nil {
		primaryZone = pulumi.String("")
	}
	inputs := []any{vpc, primaryZone}
	for _, id := range subnets {
		subnet := ec2.LookupSubnetOutput(ctx, ec2.LookupSubnetOutputArgs{Id: id}, invoke)
		inputs = append(inputs, id, subnet.AvailabilityZone(), subnet.VpcId())
	}
	checked := pulumi.All(inputs...).ApplyT(func(v []any) ([]string, error) {
		vpc, primaryZone := v[0].(string), v[1].(string)
		zones := map[string]bool{}
		type placement struct{ subnet, zone string }
		var resolved []placement
		for i := 2; i < len(v); i += 3 {
			id, zone, actualVPC := v[i].(string), v[i+1].(string), v[i+2].(string)
			if actualVPC != vpc || zone == "" || zones[zone] {
				return nil, fmt.Errorf("%s %s: %w", eventStoreType, name, core.InputErrorf("replicaSubnetIds",
					"subnetId and replicaSubnetIds must be in vpcId and three distinct availability zones, got subnet %q in %q in zone %q", id, actualVPC, zone))
			}
			if i == 2 && primaryZone != "" && primaryZone != zone {
				return nil, fmt.Errorf("%s %s: %w", eventStoreType, name, core.InputErrorf("availabilityZone",
					"availabilityZone %q differs from subnetId's %q", primaryZone, zone))
			}
			zones[zone] = true
			resolved = append(resolved, placement{id, zone})
		}
		slices.SortFunc(resolved[1:], func(a, b placement) int { return cmp.Compare(a.zone, b.zone) })
		var result []string
		for _, place := range resolved {
			result = append(result, place.subnet, place.zone)
		}
		return result, nil
	}).(pulumi.StringArrayOutput)
	placements := make([]eventStorePlacement, len(subnets))
	for i := range placements {
		placements[i] = eventStorePlacement{checked.Index(pulumi.Int(i * 2)), checked.Index(pulumi.Int(i*2 + 1))}
	}
	return placements
}

type eventStoreEnsemble struct {
	hosts   pulumi.StringArrayOutput
	replica eventStorePlacement
	waits   []pulumi.Resource
}

func newEventStoreEnsemble(ctx *pulumi.Context, name string, args *EventStoreArgs, vpc, clickHouseGroup pulumi.StringOutput,
	ami, snapshot pulumi.StringInput, s eventStoreSettings, tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (eventStoreEnsemble, error) {
	placements := eventStorePlacements(ctx, name, args, vpc, invoke)
	keeper, waits, err := newTaskSecurityGroup(ctx, name+"-keeper", "ClickHouse Keeper for "+name, vpc, taskIngress{}, tags, child)
	if err != nil {
		return eventStoreEnsemble{}, err
	}
	for _, rule := range []struct {
		name                string
		destination, source pulumi.StringOutput
		port                int
	}{
		{"keeper-client", keeper, clickHouseGroup, eventstore.KeeperPort},
		{"keeper-raft", keeper, keeper, eventstore.KeeperRaftPort},
		{"interserver", clickHouseGroup, clickHouseGroup, eventstore.InterserverHTTPPort},
	} {
		r, err := newGroupRule(ctx, name+"-"+rule.name, "ingress", rule.destination, rule.source, rule.port, child)
		if err != nil {
			return eventStoreEnsemble{}, err
		}
		waits = append(waits, r)
	}
	var machines []eventStoreMachine
	var addresses pulumi.StringArray
	for i, placement := range placements {
		machine, err := newEventStoreMachine(ctx, name+"-keeper-"+strconv.Itoa(i+1), "A ClickHouse Keeper member for "+name,
			placement.subnet, placement.zone, keeper, snapshot, eventStoreKeeperDiskGb, tags, child)
		if err != nil {
			return eventStoreEnsemble{}, err
		}
		machines = append(machines, machine)
		addresses = append(addresses, machine.eni.PrivateIp)
	}
	hosts := addresses.ToStringArrayOutput()
	var previous *ssm.Association
	for i, machine := range machines {
		id := i + 1
		config := pulumi.All(machine.volume.ID(), hosts).ApplyT(func(v []any) (string, error) {
			return keeperCommandDocument(string(v[0].(pulumi.ID)), args.Image, id, v[1].([]string))
		}).(pulumi.StringOutput)
		role, profile, roleWaits, err := newEventStoreManagedHost(ctx, machine.name, args, tags, child)
		if err != nil {
			return eventStoreEnsemble{}, err
		}
		hostWaits := append(slices.Clone(waits), roleWaits...)
		instance, attachment, err := machine.start(ctx, s.instanceType, ami, profile.Name, args.AmiId == nil, tags, child, hostWaits)
		if err != nil {
			return eventStoreEnsemble{}, err
		}
		dependencies := append(hostWaits, attachment)
		if previous != nil {
			dependencies = append(dependencies, previous)
		}
		previous, err = newEventStoreAssociation(ctx, machine.name, instance, role, config, args.SsmSessions, tags, child, dependencies)
		if err != nil {
			return eventStoreEnsemble{}, err
		}
	}
	return eventStoreEnsemble{hosts, placements[1], []pulumi.Resource{previous}}, nil
}
