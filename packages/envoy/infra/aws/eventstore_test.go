package aws_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	eventStoreType       = "envoy-infra:aws:EventStore"
	ebsVolumeType        = "aws:ebs/volume:Volume"
	networkInterfaceType = "aws:ec2/networkInterface:NetworkInterface"

	// What the mocks answer for the store: its data volume's id, its interface's address, the
	// subnet's zone and the default AMI.
	storeVolumeID  = "vol-0123456789abcdef0"
	storeAddress   = "10.0.0.10"
	storeZone      = providerRegion + "a"
	storeLatestAmi = "ami-0123456789abcdef0"

	storeSeedArn = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/event-store/nats-seed-AbCdEf"
)

// newStoreMocks are newMocks with what the store reads back, its volume's id, its interface's
// address, its log group's ARN and its instance profile's name, and the reads it makes through its
// aws provider: a subnet's zone, an instance type's architectures and the Amazon Linux parameter.
func newStoreMocks() *pulumitest.Mocks {
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		switch args.TypeToken {
		case ebsVolumeType:
			return storeVolumeID, nil
		case networkInterfaceType:
			return "", resource.PropertyMap{"privateIp": resource.NewProperty(storeAddress)}
		case logGroupType:
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name)}
		case "aws:iam/instanceProfile:InstanceProfile":
			return "", resource.PropertyMap{"name": resource.NewProperty(args.Name + "-autonamed")}
		}
		return computed(args)
	}
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		switch args.Token {
		case "aws:ec2/getSubnet:getSubnet":
			return resource.PropertyMap{
				"id": args.Args["id"], "vpcId": resource.NewProperty(subnetsVpc), "availabilityZone": resource.NewProperty(storeZone),
			}, nil
		case "aws:ec2/getInstanceType:getInstanceType":
			return resource.PropertyMap{
				"instanceType":           args.Args["instanceType"],
				"supportedArchitectures": resource.NewProperty([]resource.PropertyValue{resource.NewProperty("arm64")}),
			}, nil
		case "aws:ssm/getParameter:getParameter":
			// The provider marks value sensitive and answers the same text as insecureValue.
			ami := resource.NewProperty(storeLatestAmi + "@" + args.Args["name"].StringValue())
			return resource.PropertyMap{"name": args.Args["name"], "value": resource.MakeSecret(ami), "insecureValue": ami}, nil
		}
		return mockAnswer(args)
	}
	return m
}

// latestArm64Ami is what the mocks answer for the latest Amazon Linux 2023 AMI of arm64: the AMI,
// with the parameter it was read from, so a test sees which parameter the component read.
const latestArm64Ami = storeLatestAmi + "@/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"

// exampleStoreArgs are a store on a named network, admitting Dispatch's group, with its NATS
// service's group named.
func exampleStoreArgs() *envoyaws.EventStoreArgs {
	return &envoyaws.EventStoreArgs{
		Image:               "example.registry/clickhouse-server@sha256:" + strings.Repeat("1", 64),
		ReaderImage:         "example.registry/connect@sha256:" + strings.Repeat("2", 64),
		NatsUrls:            pulumi.StringArray{pulumi.String("nats://example-bus.example-namespace.internal.example:4222")},
		NatsSeedSecretArn:   pulumi.String(storeSeedArn),
		NatsSecurityGroupId: pulumi.String("example-nats-sg"),
		VpcId:               pulumi.String("example-vpc"),
		SubnetId:            pulumi.String("example-subnet-a"),
		Clients:             []envoyaws.TaskClientArgs{{Key: "dispatch", SecurityGroupId: pulumi.String("example-dispatch-sg")}},
		Region:              "example-region-1",
		BaseTags:            map[string]string{"project": "example-project", "env": "example-env"},
	}
}

// minimalStoreArgs are the inputs aws:EventStore requires and nothing else.
func minimalStoreArgs() *envoyaws.EventStoreArgs {
	full := exampleStoreArgs()
	return &envoyaws.EventStoreArgs{
		Image: full.Image, ReaderImage: full.ReaderImage, NatsUrls: full.NatsUrls, NatsSeedSecretArn: full.NatsSeedSecretArn,
	}
}

// storeOutput is one of the store's outputs as the program sees it.
type storeOutput struct {
	value  string
	secret bool
}

// runStore constructs example-store from args with an aws and a random provider and returns its
// children by name, its outputs by schema name, and the run's error.
func runStore(t *testing.T, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput, error) {
	t.Helper()
	return runStoreOn(t, newStoreMocks(), args)
}

// runStoreOn is runStore on the mocks m.
func runStoreOn(t *testing.T, m *pulumitest.Mocks, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput, error) {
	t.Helper()
	outputs := map[string]storeOutput{}
	err := m.Run(func(ctx *pulumi.Context) error {
		prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		s, err := envoyaws.NewEventStore(ctx, "example-store", args, pulumi.Providers(prov, rnd))
		if err != nil {
			return err
		}
		for name, o := range map[string]pulumi.StringOutput{
			"httpUrl": s.HttpUrl, "nativeAddress": s.NativeAddress,
			"schemaUser": s.SchemaUser, "schemaPassword": s.SchemaPassword, "schemaPasswordSecretArn": s.SchemaPasswordSecretArn,
			"readerUser": s.ReaderUser, "readerPassword": s.ReaderPassword,
			"dispatchReaderUser": s.DispatchReaderUser, "dispatchReaderPassword": s.DispatchReaderPassword,
			"volumeId": s.VolumeId, "subnetId": s.SubnetId, "securityGroupId": s.SecurityGroupId,
		} {
			result, err := internals.UnsafeAwaitOutput(ctx.Context(), o)
			if err != nil {
				return err
			}
			outputs[name] = storeOutput{result.Value.(string), result.Secret}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return childrenOf(t, m), outputs, nil
}

func mustRunStore(t *testing.T, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput) {
	t.Helper()
	children, outputs, err := runStore(t, args)
	require.NoError(t, err)
	return children, outputs
}

// storeCloudConfig is the cloud-config the instance's user data holds: userDataBase64, gzipped.
func storeCloudConfig(t *testing.T, children map[string]pulumitest.Registration) string {
	t.Helper()
	gzipped, err := base64.StdEncoding.DecodeString(inputsOf(t, children, "example-store-instance")["userDataBase64"].(string))
	require.NoError(t, err)
	r, err := gzip.NewReader(bytes.NewReader(gzipped))
	require.NoError(t, err)
	config, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(config)
}

// The instance's user data is the cloud-config the golden holds, which a change reviews whole: the
// eventstore package's files, the reader's environment, the scripts and the units. Its gzipped bytes
// are pinned too: a change of them alone, as a Go release's compressor can make, replaces every
// store's instance, so it must show here first.
func TestEventStoreUserDataMatchesItsGolden(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	require.Equal(t, readGolden(t, "eventstore-user-data.golden"), storeCloudConfig(t, children))
	require.Equal(t, strings.TrimSpace(readGolden(t, "eventstore-user-data.gz.b64.golden")),
		inputsOf(t, children, "example-store-instance")["userDataBase64"])
	require.NotContains(t, inputsOf(t, children, "example-store-instance"), "userData")
}

// The user data, which anyone who may describe the instance reads, holds each password's digest
// and never a password; the passwords are the component's secret outputs and its secrets' values.
func TestEventStoreUserDataHoldsNoPassword(t *testing.T) {
	children, outputs := mustRunStore(t, exampleStoreArgs())
	require.False(t, children["example-store-instance"].Inputs["userDataBase64"].IsSecret(),
		"a preview shows whether the user data, which replaces the instance, changes")
	config := storeCloudConfig(t, children)
	password := outputs["schemaPassword"].value
	require.NotContains(t, config, password)
	require.Contains(t, config, eventstore.PasswordDigest(password))
	for _, login := range []string{"schema", "connect", "read", "dispatch"} {
		version := children["example-store-"+login+"-password-version"]
		require.Equal(t, "example-store-"+login+"-password-id", version.Inputs["secretId"].StringValue(), login)
		secret, wrapped := pulumitest.Plain(version.Inputs["secretString"])
		require.True(t, wrapped, "%s's secret string is a secret", login)
		require.Equal(t, password, secret.StringValue(), login)
	}
}

// The data volume outlives the instance: it is protected, and kept in AWS when the component no
// longer declares it, in the instance's subnet's zone.
func TestEventStoreKeepsItsDataVolume(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	volume := children["example-store-data"]
	require.Equal(t, ebsVolumeType, volume.Type)
	require.True(t, volume.RPC.GetProtect(), "the data volume is protected")
	require.True(t, volume.RPC.GetRetainOnDelete(), "the data volume is kept on delete")
	require.Equal(t, map[string]any{
		"availabilityZone": storeZone, "size": float64(100), "type": "gp3", "encrypted": true, "tags": tags("example-store"),
	}, inputsOf(t, children, "example-store-data"))
	for name, c := range children {
		if name != "example-store-data" {
			require.False(t, c.RPC.GetRetainOnDelete(), "%s is kept on delete", name)
		}
	}
}

// A changed user data takes a new instance, which cloud-init runs anew: the old one, and its
// attachment, go first, since the interface and the volume are one instance's at a time; and the
// instance is stopped before the volume is detached.
func TestEventStoreReplacesItsInstanceAroundTheVolumeAndInterface(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	instance := inputsOf(t, children, "example-store-instance")
	require.Equal(t, true, instance["userDataReplaceOnChange"])
	require.True(t, children["example-store-instance"].RPC.GetDeleteBeforeReplace())
	require.Equal(t, map[string]any{"networkInterfaceId": "example-store-eni-id", "deleteOnTermination": false}, instance["primaryNetworkInterface"])
	require.Equal(t, map[string]any{
		"deviceName": "/dev/sdf", "instanceId": "example-store-instance-id", "volumeId": storeVolumeID, "stopInstanceBeforeDetaching": true,
	}, inputsOf(t, children, "example-store-data-attachment"))
	require.True(t, children["example-store-data-attachment"].RPC.GetDeleteBeforeReplace())
	require.Equal(t, map[string]any{
		"subnetId": "example-subnet-a", "securityGroups": []any{"example-store-sg-id"},
		"description": "The event store example-store", "tags": tags("example-store"),
	}, inputsOf(t, children, "example-store-eni"))
	// IMDSv2 alone, one hop: no container on Docker's bridge takes the instance's credentials.
	require.Equal(t, map[string]any{"httpEndpoint": "enabled", "httpTokens": "required", "httpPutResponseHopLimit": float64(1)},
		instance["metadataOptions"])
	require.Equal(t, "example-store-instance-profile-autonamed", instance["iamInstanceProfile"])
}

// A store whose inputs name its network, its subnet's zone, its AMI and its region reads nothing
// through its aws provider, so a preview with no AWS credential plans it; its volume is in the
// zone given.
func TestEventStoreNamingItsPlacementReadsNothing(t *testing.T) {
	args := exampleStoreArgs()
	args.AvailabilityZone = pulumi.String("example-region-1b")
	args.AmiId = pulumi.String("ami-0fedcba9876543210")
	m := newStoreMocks()
	answer := m.CallResult
	var reads []string
	m.CallResult = func(a pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if strings.HasPrefix(a.Token, "aws:") {
			reads = append(reads, a.Token)
		}
		return answer(a)
	}
	children, _, err := runStoreOn(t, m, args)
	require.NoError(t, err)
	require.Empty(t, reads)
	require.Equal(t, "example-region-1b", inputsOf(t, children, "example-store-data")["availabilityZone"])
}

// Without amiId the instance runs the latest Amazon Linux 2023 of its type's architecture and
// ignores a later release; a given amiId is followed, and one that is no AMI id is refused once it
// resolves, as an AMI the same program makes resolves.
func TestEventStoreAmi(t *testing.T) {
	children, _ := mustRunStore(t, minimalStoreArgs())
	require.Equal(t, latestArm64Ami, inputsOf(t, children, "example-store-instance")["ami"])
	require.Equal(t, "m7g.large", inputsOf(t, children, "example-store-instance")["instanceType"])
	require.Equal(t, []string{"ami"}, children["example-store-instance"].RPC.GetIgnoreChanges())
	require.False(t, children["example-store-instance"].Inputs["ami"].IsSecret(), "a public AMI id is no secret in a preview")

	args := minimalStoreArgs()
	args.AmiId = pulumi.String("ami-0fedcba9876543210")
	children, _ = mustRunStore(t, args)
	require.Equal(t, "ami-0fedcba9876543210", inputsOf(t, children, "example-store-instance")["ami"])
	require.Empty(t, children["example-store-instance"].RPC.GetIgnoreChanges())

	args.AmiId = pulumi.String("example-image").ToStringOutput()
	_, _, err := runStore(t, args)
	require.ErrorContains(t, err, `envoy-infra:aws:EventStore example-store: amiId "example-image" is not an AMI id`)
}

// The store's group admits ClickHouse's two ports from its clients and CIDR blocks alone, never
// its VPC, even on the network it makes; and the store admits itself to NATS's group on 4222.
func TestEventStoreGroupAdmitsOnlyItsClients(t *testing.T) {
	args := exampleStoreArgs()
	args.IngressCidrBlocks = []string{"192.0.2.0/24"}
	children, _ := mustRunStore(t, args)
	var ingress []string
	for name, c := range children {
		if c.Type == ruleType && c.Inputs["type"].StringValue() == "ingress" && c.Inputs["securityGroupId"].StringValue() == "example-store-sg-id" {
			ingress = append(ingress, name)
		}
	}
	require.ElementsMatch(t, []string{
		"example-store-sg-ingress-8123-cidr-192-0-2-0-24", "example-store-sg-ingress-8123-client-dispatch",
		"example-store-sg-ingress-9000-cidr-192-0-2-0-24", "example-store-sg-ingress-9000-client-dispatch",
	}, ingress)
	require.Equal(t, map[string]any{
		"type": "ingress", "securityGroupId": "example-store-sg-id", "protocol": "tcp", "fromPort": float64(9000), "toPort": float64(9000),
		"sourceSecurityGroupId": "example-dispatch-sg",
	}, inputsOf(t, children, "example-store-sg-ingress-9000-client-dispatch"))
	require.Equal(t, map[string]any{
		"type": "ingress", "securityGroupId": "example-nats-sg", "protocol": "tcp", "fromPort": float64(4222), "toPort": float64(4222),
		"sourceSecurityGroupId": "example-store-sg-id",
	}, inputsOf(t, children, "example-store-nats-ingress"))

	children, _ = mustRunStore(t, minimalStoreArgs())
	requireRegistered(t, children, vpcType, "example-store-vpc")
	for name, c := range children {
		if c.Type == ruleType {
			require.Equal(t, "egress", c.Inputs["type"].StringValue(), "%s: a store that names no client admits nothing", name)
		}
	}
	require.Equal(t, "example-store-private-0-id", inputsOf(t, children, "example-store-eni")["subnetId"])
}

// The instance's role reads the reader's two secrets and nothing else, and writes to the store's
// log group alone; the instance starts only once those policies exist, so its first boot can read
// and log.
func TestEventStoreRoleReadsOnlyTheReadersSecrets(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	var read map[string]any
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-store-instance-secrets-read")["policy"].(string)), &read))
	require.Equal(t, []any{map[string]any{
		"Effect": "Allow", "Action": []any{"secretsmanager:GetSecretValue"},
		"Resource": []any{storeSeedArn, "arn:example:example-store-connect-password"},
	}}, read["Statement"])
	var logs map[string]any
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-store-instance-logs-write")["policy"].(string)), &logs))
	require.Equal(t, []any{map[string]any{
		"Effect": "Allow", "Action": []any{"logs:CreateLogStream", "logs:PutLogEvents"},
		"Resource": "arn:example:example-store-log-group:log-stream:*",
	}}, logs["Statement"])
	require.Contains(t, inputsOf(t, children, "example-store-instance-role")["assumeRolePolicy"], `"ec2.amazonaws.com"`)
	deps := children["example-store-instance"].RPC.GetDependencies()
	for _, policy := range []string{"example-store-instance-secrets-read", "example-store-instance-logs-write"} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+eventStoreType+"$"+rolePolicyType+"::"+policy)
	}
	requireNoneOf(t, children, rolePolicyAttachmentType)

	args := exampleStoreArgs()
	args.SsmSessions = true
	children, _ = mustRunStore(t, args)
	require.Equal(t, "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore",
		inputsOf(t, children, "example-store-instance-role-policy-0")["policyArn"])
}

// The outputs: where Dispatch and the readers reach the store, on its interface's address, which
// outlives the instance; and each login, its password a secret.
func TestEventStoreOutputs(t *testing.T) {
	_, outputs := mustRunStore(t, exampleStoreArgs())
	require.Equal(t, storeOutput{"http://" + storeAddress + ":8123", false}, outputs["httpUrl"])
	require.Equal(t, storeOutput{storeAddress + ":9000", false}, outputs["nativeAddress"])
	require.Equal(t, storeOutput{"legion_schema", false}, outputs["schemaUser"])
	require.Equal(t, storeOutput{"legion_read", false}, outputs["readerUser"])
	require.Equal(t, storeOutput{"legion_dispatch", false}, outputs["dispatchReaderUser"])
	require.Equal(t, storeOutput{"arn:example:example-store-schema-password", false}, outputs["schemaPasswordSecretArn"])
	for _, password := range []string{"schemaPassword", "readerPassword", "dispatchReaderPassword"} {
		require.True(t, outputs[password].secret, "%s is a secret", password)
	}
	require.Equal(t, storeVolumeID, outputs["volumeId"].value)
	require.Equal(t, "example-subnet-a", outputs["subnetId"].value)
	require.Equal(t, "example-store-sg-id", outputs["securityGroupId"].value)
}

// A NATS URL the reader's environment cannot carry is refused once it resolves, naming natsUrls.
func TestEventStoreRefusesANatsUrlItsReaderCannotCarry(t *testing.T) {
	args := exampleStoreArgs()
	args.NatsUrls = pulumi.StringArray{pulumi.String("nats://a:4222,nats://b:4222")}
	_, _, err := runStore(t, args)
	require.ErrorContains(t, err, "natsUrls[0] contains a comma")
}

func TestEventStoreRefusals(t *testing.T) {
	for _, tc := range []struct {
		input string
		edit  func(*envoyaws.EventStoreArgs)
	}{
		{"image", func(a *envoyaws.EventStoreArgs) { a.Image = "example.registry/clickhouse-server:26.8" }},
		{"readerImage", func(a *envoyaws.EventStoreArgs) { a.ReaderImage = "example.registry/connect:latest" }},
		{"natsUrls", func(a *envoyaws.EventStoreArgs) { a.NatsUrls = nil }},
		{"natsSeedSecretArn", func(a *envoyaws.EventStoreArgs) { a.NatsSeedSecretArn = nil }},
		{"subnetId", func(a *envoyaws.EventStoreArgs) { a.SubnetId = nil }},
		{"vpcId", func(a *envoyaws.EventStoreArgs) { a.VpcId = nil }},
		{"natsSecurityGroupId", func(a *envoyaws.EventStoreArgs) { a.VpcId, a.SubnetId = nil, nil }},
		{"clients[1].key", func(a *envoyaws.EventStoreArgs) {
			a.Clients = append(a.Clients, envoyaws.TaskClientArgs{Key: "dispatch", SecurityGroupId: pulumi.String("example-other-sg")})
		}},
		{"ingressCidrBlocks", func(a *envoyaws.EventStoreArgs) { a.IngressCidrBlocks = []string{"192.0.2.1/24"} }},
		{"availabilityZone", func(a *envoyaws.EventStoreArgs) {
			a.VpcId, a.SubnetId, a.NatsSecurityGroupId, a.AvailabilityZone = nil, nil, nil, pulumi.String("example-region-1b")
		}},
		{"amiId", func(a *envoyaws.EventStoreArgs) { a.AmiId = pulumi.String("ubuntu") }},
		{"diskSizeGb", func(a *envoyaws.EventStoreArgs) { a.DiskSizeGb = pulumi.IntRef(5) }},
		{"iamPath", func(a *envoyaws.EventStoreArgs) { a.IamPath = "store" }},
		{"baseTags", func(a *envoyaws.EventStoreArgs) { a.BaseTags = map[string]string{"service": "x"} }},
	} {
		t.Run(tc.input, func(t *testing.T) {
			args := exampleStoreArgs()
			tc.edit(args)
			_, _, err := runStore(t, args)
			requireInputError(t, err, tc.input)
		})
	}
}

// The plugin's Construct takes every Input field of the store from another resource, amiId among
// them, as a deployment's own copy of an AMI gives it, and, under preview, unknown: the instance's
// user data and AMI then depend on that resource, and are unknown rather than refused, and the
// given AMI is followed, not ignored as the default one is.
func TestEventStoreConstructTakesInputsFromAnotherResource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  func(string) property.Value
		dryRun bool
	}{{"known", fromUpstream, false}, {"unknown under preview", unknownFromUpstream, true}} {
		t.Run(tc.name, func(t *testing.T) {
			args := exampleStoreArgs()
			args.AmiId = pulumi.String("ami-0fedcba9876543210")
			m := newStoreMocks()
			_, err := pulumitest.Construct(t, m, eventStoreType, "example-store", inputs(t, args, tc.value), tc.dryRun,
				map[tokens.Package]p.ProviderReference{
					"aws":    {Urn: resource.URN(providerURN), ID: "example-aws-id"},
					"random": {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
				})
			require.NoError(t, err)
			instance := childrenOf(t, m)["example-store-instance"]
			for _, input := range []string{"userDataBase64", "ami"} {
				require.Contains(t, instance.RPC.GetPropertyDependencies()[input].GetUrns(), string(upstream), input)
				require.Equal(t, tc.dryRun, instance.Inputs[resource.PropertyKey(input)].ContainsUnknowns(), input)
			}
			require.Empty(t, instance.RPC.GetIgnoreChanges())
		})
	}
}

// The store's group admits no VPC CIDR of its own, so the CIDR of the network it makes is a block a
// consumer may name, and each port admits it.
func TestEventStoreAdmitsTheWholeVpcByItsCidr(t *testing.T) {
	args := minimalStoreArgs()
	args.IngressCidrBlocks = []string{"10.0.0.0/16"}
	children, _ := mustRunStore(t, args)
	for _, port := range []string{"8123", "9000"} {
		require.Equal(t, []any{"10.0.0.0/16"}, inputsOf(t, children, "example-store-sg-ingress-"+port+"-cidr-10-0-0-0-16")["cidrBlocks"])
	}
}
