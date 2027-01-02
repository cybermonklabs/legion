package aws_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	eventStoreType       = "envoy-infra:aws:EventStore"
	ebsVolumeType        = "aws:ebs/volume:Volume"
	networkInterfaceType = "aws:ec2/networkInterface:NetworkInterface"

	storeVolumeID   = "vol-0123456789abcdef0"
	storeSnapshotID = "snap-0123456789abcdef0"
	storeAddress    = "10.0.0.10"
	storeZone       = providerRegion + "a"
	storeLatestAmi  = "ami-0123456789abcdef0"

	storeSeedArn         = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/event-store/nats-seed-AbCdEf"
	storeNatsAudience    = "example-nats-audience"
	storeRoleName        = "example-store-reader"
	storeRoleArn         = "arn:aws:iam::000000000000:role/envoy/" + storeRoleName
	storeReplicaRoleName = "example-store-copy-reader"
	storeReplicaRoleArn  = "arn:aws:iam::000000000000:role/envoy/" + storeReplicaRoleName
)

var storePasswordFixtures = map[string]string{
	"schema": "schema-fixture", "connect": "connect-fixture", "read": "read-fixture", "dispatch": "dispatch-fixture",
}

func newStoreMocks() *pulumitest.Mocks {
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if strings.HasSuffix(args.Name, "-seed-role") {
			return args.Name, resource.PropertyMap{
				"arn":      resource.NewProperty("arn:aws:iam::000000000000:role/" + args.Name),
				"name":     resource.NewProperty(args.Name),
				"uniqueId": resource.NewProperty("AROASEEDSCOPEFIXTURE1"),
			}
		}
		switch args.TypeToken {
		case ebsVolumeType:
			return storeVolumeID, nil
		case "aws:lambda/function:Function":
			return "", resource.PropertyMap{
				"arn":  resource.NewProperty("arn:aws:lambda:example-region-1:000000000000:function:" + args.Name),
				"name": resource.NewProperty(args.Name),
			}
		case "aws:lambda/invocation:Invocation":
			return "", resource.PropertyMap{"result": resource.NewProperty(`{"snapshotId":"` + storeSnapshotID + `"}`)}
		case randomPasswordType:
			for login, password := range storePasswordFixtures {
				if strings.HasSuffix(args.Name, "-"+login+"-password-value") {
					return "", resource.PropertyMap{"result": resource.NewProperty(password)}
				}
			}
		case networkInterfaceType:
			return "", resource.PropertyMap{"privateIp": resource.NewProperty(storeAddress)}
		case "aws:ec2/instance:Instance":
			return "", resource.PropertyMap{
				"arn": resource.NewProperty("arn:aws:ec2:example-region-1:000000000000:instance/" + args.Name + "-id"),
			}
		case "aws:s3/bucket:Bucket":
			return "", resource.PropertyMap{
				"arn":                      resource.NewProperty("arn:aws:s3:::example-event-archives"),
				"bucketRegionalDomainName": resource.NewProperty("example-event-archives.s3.example-region-1.amazonaws.com"),
			}
		case logGroupType:
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name)}
		case "aws:iam/instanceProfile:InstanceProfile":
			return "", resource.PropertyMap{"name": resource.NewProperty(args.Name + "-autonamed")}
		case "aws:ssm/document:Document":
			return "", resource.PropertyMap{"latestVersion": resource.NewProperty("7")}
		}
		return computed(args)
	}
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		switch args.Token {
		case "aws:ebs/getDefaultKmsKey:getDefaultKmsKey":
			return resource.PropertyMap{"keyArn": resource.NewProperty("alias/aws/ebs")}, nil
		case "aws:kms/getKey:getKey":
			if args.Args["keyId"].StringValue() == "alias/aws/ebs" {
				return resource.PropertyMap{"arn": resource.NewProperty("arn:aws:kms:example-region-1:000000000000:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")}, nil
			}
		case "aws:ec2/getSubnet:getSubnet":
			return resource.PropertyMap{
				"id": args.Args["id"], "vpcId": resource.NewProperty(subnetsVpc), "availabilityZone": resource.NewProperty(storeZone),
			}, nil
		case "aws:ec2/getInstanceType:getInstanceType":
			return resource.PropertyMap{
				"instanceType":           args.Args["instanceType"],
				"supportedArchitectures": resource.NewProperty([]resource.PropertyValue{resource.NewProperty("arm64")}),
			}, nil
		case "aws:iam/getRole:getRole":
			name := args.Args["name"].StringValue()
			return resource.PropertyMap{"name": args.Args["name"], "arn": resource.NewProperty("arn:aws:iam::000000000000:role/envoy/" + name)}, nil
		case "aws:ssm/getParameter:getParameter":
			ami := resource.NewProperty(storeLatestAmi + "@" + args.Args["name"].StringValue())
			return resource.PropertyMap{"name": args.Args["name"], "value": resource.MakeSecret(ami), "insecureValue": ami}, nil
		}
		return mockAnswer(args)
	}
	return m
}

const latestArm64Ami = storeLatestAmi + "@/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"

func exampleStoreArgs() *envoyaws.EventStoreArgs {
	return &envoyaws.EventStoreArgs{
		Image:               "example.registry/clickhouse-server@sha256:" + strings.Repeat("1", 64),
		ReaderImage:         "example.registry/connect@sha256:" + strings.Repeat("2", 64),
		EnvoyImage:          "example.registry/envoy@sha256:" + strings.Repeat("5", 64),
		NatsUrls:            pulumi.StringArray{pulumi.String("nats://example-bus.example-namespace.internal.example:4222")},
		NatsAudience:        storeNatsAudience,
		InstanceRoleArn:     pulumi.String(storeRoleArn),
		NatsSecurityGroupId: pulumi.String("example-nats-sg"),
		VpcId:               pulumi.String("example-vpc"),
		SubnetId:            pulumi.String("example-subnet-a"),
		Clients:             []envoyaws.TaskClientArgs{{Key: "dispatch", SecurityGroupId: pulumi.String("example-dispatch-sg")}},
		Region:              "example-region-1",
		BaseTags:            map[string]string{"project": "example-project", "env": "example-env"},
	}
}

func minimalStoreArgs() *envoyaws.EventStoreArgs {
	full := exampleStoreArgs()
	return &envoyaws.EventStoreArgs{
		Image: full.Image, ReaderImage: full.ReaderImage, EnvoyImage: full.EnvoyImage, NatsUrls: full.NatsUrls,
		NatsAudience: full.NatsAudience, InstanceRoleArn: full.InstanceRoleArn,
	}
}

func replicatedStoreArgs() *envoyaws.EventStoreArgs {
	args := exampleStoreArgs()
	args.ReplicaSubnetIds = []pulumi.StringInput{pulumi.String("example-subnet-b"), pulumi.String("example-subnet-c")}
	args.ReplicaInstanceRoleArn = pulumi.String(storeReplicaRoleArn)
	return args
}

type storeOutput struct {
	value  string
	secret bool
}

func runStore(t *testing.T, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput, error) {
	t.Helper()
	return runStoreOn(t, newStoreMocks(), args)
}

func runStoreOn(t *testing.T, m *pulumitest.Mocks, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput, error) {
	t.Helper()
	return runStoreNamedOn(t, m, "example-store", args)
}

func runStoreNamedOn(t *testing.T, m *pulumitest.Mocks, name string, args *envoyaws.EventStoreArgs) (map[string]pulumitest.Registration, map[string]storeOutput, error) {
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
		s, err := envoyaws.NewEventStore(ctx, name, args, pulumi.Providers(prov, rnd))
		if err != nil {
			return err
		}
		for name, o := range map[string]pulumi.StringOutput{
			"httpUrl": s.HttpUrl, "nativeAddress": s.NativeAddress,
			"schemaUser": s.SchemaUser, "schemaPassword": s.SchemaPassword, "schemaPasswordSecretArn": s.SchemaPasswordSecretArn,
			"readerUser": s.ReaderUser, "readerPassword": s.ReaderPassword,
			"dispatchReaderUser": s.DispatchReaderUser, "dispatchReaderPassword": s.DispatchReaderPassword,
			"instanceId": s.InstanceId, "roleArn": s.RoleArn,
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

func TestEventStoreUserDataMatchesItsGolden(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	require.Equal(t, strings.TrimSpace(readGolden(t, "eventstore-user-data.gz.b64.golden")),
		inputsOf(t, children, "example-store-instance")["userDataBase64"])
	require.NotContains(t, inputsOf(t, children, "example-store-instance"), "userData")
}

func TestEventStoreUserDataHoldsNoPassword(t *testing.T) {
	logins := []struct{ suffix, secretID, digest, passwordOutput, userOutput string }{
		{"schema", "fixture-34", "7db1c7de4ba3e5ef37df44ceafc5acfec439aa49591471ab2cc846556e1d3774", "schemaPassword", "schemaUser"},
		{"connect", "fixture-91", "022125950f2aba0bbd736f8028cc38e432afeb4bba1a4082c2ba95bb559c0c36", "", ""},
		{"read", "fixture-46", "7f64d67a3022f7e2372855eb9f01bbf68936356b3ad45d599dd6bcec54ca695e", "readerPassword", "readerUser"},
		{"dispatch", "fixture-72", "78d5e55a0fe7b9d2540d2caa26ad9b669c6c47406016f1ff11486a820078bde8", "dispatchReaderPassword", "dispatchReaderUser"},
	}
	m := newStoreMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, state := computed(args)
		if args.TypeToken == secretType {
			for _, login := range logins {
				if args.Name == "example-store-"+login.suffix+"-password" {
					return login.secretID, state
				}
			}
		}
		return id, state
	}
	children, outputs, err := runStoreOn(t, m, exampleStoreArgs())
	require.NoError(t, err)
	require.False(t, children["example-store-instance"].Inputs["userDataBase64"].IsSecret(),
		"the instance bootstrap is visible in previews")
	userData := storeCloudConfig(t, children)
	document := children["example-store-config"].Inputs["content"]
	require.False(t, document.IsSecret())
	files, _ := eventStoreHostFiles(t, children, "example-store")
	var config struct {
		Users struct {
			Logins []struct {
				XMLName xml.Name
				Digest  string `xml:"password_sha256_hex"`
			} `xml:",any"`
		} `xml:"users"`
	}
	raw := files["/etc/event-store/users.d/users.xml"]
	require.NoError(t, xml.Unmarshal([]byte(raw), &config))
	usersByDigest := map[string]string{}
	for _, user := range config.Users.Logins {
		if user.Digest != "" {
			require.NotContains(t, usersByDigest, user.Digest, "the credential must match a single login")
			usersByDigest[user.Digest] = user.XMLName.Local
		}
	}
	_, userLine, found := strings.Cut(files["/etc/event-store/reader.env"], "\nLEGION_READER_CLICKHOUSE_USER=")
	require.True(t, found, "the bus reader must have a ClickHouse login")
	busUser, _, _ := strings.Cut(userLine, "\n")
	for _, login := range logins {
		password := storePasswordFixtures[login.suffix]
		require.NotContains(t, userData, password, "%s password must stay out of instance user data", login.suffix)
		require.NotContains(t, raw, password)
		user := usersByDigest[login.digest]
		require.NotEmpty(t, user, "no ClickHouse login matches the %s credential", login.suffix)
		secretResource := children["example-store-"+login.suffix+"-password"]
		require.Equal(t, secretType, secretResource.Type)
		version := children[secretResource.Name+"-version"]
		require.Equal(t, secretVersionType, version.Type)
		dependencies := version.RPC.GetPropertyDependencies()["secretId"].GetUrns()
		require.Len(t, dependencies, 1)
		require.Equal(t, secretResource.Name, resource.URN(dependencies[0]).Name())
		require.Equal(t, login.secretID, version.Inputs["secretId"].StringValue(), user)
		secret, wrapped := pulumitest.Plain(version.Inputs["secretString"])
		require.True(t, wrapped, "%s's secret string is a secret", user)
		require.Equal(t, password, secret.StringValue(), user)
		if login.passwordOutput != "" {
			require.Equal(t, storeOutput{password, true}, outputs[login.passwordOutput])
			require.Equal(t, storeOutput{user, false}, outputs[login.userOutput])
		} else {
			require.Equal(t, user, busUser)
		}
	}
}

func TestEventStoreKeepsItsDataVolume(t *testing.T) {
	args := exampleStoreArgs()
	args.DiskSizeGb = pulumi.IntRef(137)
	children, _ := mustRunStore(t, args)
	volume := children["example-store-data"]
	require.Equal(t, ebsVolumeType, volume.Type)
	require.True(t, volume.RPC.GetProtect(), "the data volume is protected")
	require.True(t, volume.RPC.GetRetainOnDelete(), "the data volume is kept on delete")
	require.Equal(t, float64(137), inputsOf(t, children, "example-store-data")["size"])
	require.Equal(t, true, inputsOf(t, children, "example-store-data")["encrypted"], "retained event data stays encrypted at rest")
	require.Equal(t, tags("example-store"), inputsOf(t, children, "example-store-data")["tags"])
	attached := inputsOf(t, children, "example-store-data-attachment")
	require.Equal(t, storeVolumeID, attached["volumeId"])
	require.False(t, children["example-store-data-attachment"].RPC.GetRetainOnDelete(), "the attachment can be removed while the data survives")
	require.False(t, children["example-store-instance"].RPC.GetRetainOnDelete(), "storage survives on the same instance during an upgrade")
}

func TestEventStoreCreatesItsDataVolumeFromPreparedMedia(t *testing.T) {
	args := replicatedStoreArgs()
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	source := children["example-store-data-seed"]
	uploader := children["example-store-data-seed-function"]
	require.Equal(t, "aws:lambda/invocation:Invocation", source.Type)
	require.Equal(t, uploader.Name, source.Inputs["functionName"].StringValue())
	require.Equal(t, "CREATE_ONLY", source.Inputs["lifecycleScope"].StringValue())
	require.True(t, source.RPC.GetDeleteBeforeReplace(), "replace the invocation registration before creating another")
	start := children["example-store-data-seed-start"]
	require.Equal(t, "aws:lambda/invocation:Invocation", start.Type,
		"the provider must know the allocated snapshot ID before it grants the writer access")
	require.Equal(t, "CREATE_ONLY", start.Inputs["lifecycleScope"].StringValue())
	scope := start.Inputs["triggers"].ObjectValue()["seedScope"].StringValue()
	require.Regexp(t, `^Envoy EventStore seed [0-9a-f]{64}$`, scope)
	require.Equal(t, scope, source.Inputs["triggers"].ObjectValue()["seedScope"].StringValue())
	for function, policy := range map[string]string{
		"example-store-data-seed-start-function": "example-store-data-seed-access",
		"example-store-data-seed-function":       "example-store-data-seed-upload-access",
	} {
		var dependencies []string
		for _, urn := range children[function].RPC.GetDependencies() {
			dependencies = append(dependencies, resource.URN(urn).Name())
		}
		require.Contains(t, dependencies, policy)
	}
	input := source.Inputs["input"].StringValue()
	require.Contains(t, input, storeSnapshotID, "the upload must be called for the exact started snapshot")
	inputDependencies := source.RPC.GetPropertyDependencies()["input"].GetUrns()
	require.Len(t, inputDependencies, 1)
	require.Equal(t, start.Name, resource.URN(inputDependencies[0]).Name())
	grant := children["example-store-data-seed-upload-access"]
	require.Equal(t, "aws:iam/rolePolicy:RolePolicy", grant.Type)
	var uploadPolicy struct{ Statement taskIAMStatements }
	require.NoError(t, json.Unmarshal([]byte(grant.Inputs["policy"].StringValue()), &uploadPolicy))
	snapshot := "arn:aws:ec2:example-region-1::snapshot/" + storeSnapshotID
	var exercised []string
	for _, request := range runEventStoreSnapshotUpload(t, uploader, input) {
		exercised = append(exercised, request.Action)
		t.Run(request.Action, func(t *testing.T) {
			require.Equal(t, storeSnapshotID, request.SnapshotID)
			require.Equal(t, "example-region-1", request.Region)
			region := map[string][]string{"aws:RequestedRegion": {request.Region}}
			rules := uploadPolicy.Statement
			require.True(t, rules.allows(t, request.Action, snapshot, region))
			require.False(t, rules.allows(t, request.Action, "arn:aws:ec2:example-region-1::snapshot/snap-11111111111111111", region))
			require.False(t, rules.allows(t, request.Action, snapshot, map[string][]string{"aws:RequestedRegion": {"example-region-2"}}))
			require.False(t, rules.allows(t, request.Action, snapshot, nil))
		})
	}
	require.NotEmpty(t, exercised, "the snapshot upload made no EBS requests")
	var granted []string
	for _, rule := range uploadPolicy.Statement {
		require.Equal(t, snapshot, rule.Resource, "the uploader grant must name the allocated snapshot")
		for _, action := range iamValues(rule.Action) {
			require.False(t, strings.ContainsAny(action, "*?"), "the grant must name individual operations")
			granted = append(granted, action)
		}
	}
	require.ElementsMatch(t, exercised, granted, "the uploader grant must match the observed EBS operations")
	region := map[string][]string{"aws:RequestedRegion": {"example-region-1"}}
	require.False(t, uploadPolicy.Statement.allows(t, "ebs:StartSnapshot", snapshot, region), "allocation has its own grant")
	require.False(t, uploadPolicy.Statement.allows(t, "ec2:DeleteSnapshot", snapshot, region))
	for _, name := range []string{
		"example-store-data", "example-store-replica-data",
		"example-store-keeper-1-data", "example-store-keeper-2-data", "example-store-keeper-3-data",
	} {
		volume := children[name]
		require.Equal(t, storeSnapshotID, inputsOf(t, children, name)["snapshotId"],
			"a new data volume must have a prepared filesystem before the first boot")
		require.Contains(t, volume.RPC.GetIgnoreChanges(), "snapshotId",
			"changing the preparation source must not replace a retained data volume")
		dependencies := volume.RPC.GetPropertyDependencies()["snapshotId"].GetUrns()
		require.Len(t, dependencies, 1)
		require.Equal(t, source.Name, resource.URN(dependencies[0]).Name())
	}
}

type eventStoreSnapshotRequest struct {
	Action     string
	SnapshotID string
	Region     string
}

func runEventStoreSnapshotUpload(t *testing.T, function pulumitest.Registration, event string) []eventStoreSnapshotRequest {
	t.Helper()
	dir := t.TempDir()
	code := function.Inputs["code"]
	require.True(t, code.IsArchive())
	archive, err := code.ArchiveValue().Open()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, archive.Close()) })
	for {
		name, blob, err := archive.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		require.Equal(t, filepath.Base(name), name)
		data, err := io.ReadAll(blob)
		require.NoError(t, err)
		require.NoError(t, blob.Close())
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	python := os.Getenv("LEGION_TEST_PYTHON")
	if python == "" {
		python = "python3"
	}
	cmd := exec.CommandContext(ctx, python, "-I", "-S", "-B", "-c", eventStoreSnapshotAWS, function.Inputs["handler"].StringValue(), event)
	cmd.Dir = dir
	cmd.Env = []string{}
	for name, value := range function.Inputs["environment"].ObjectValue()["variables"].ObjectValue() {
		cmd.Env = append(cmd.Env, string(name)+"="+value.StringValue())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	require.NoError(t, err, "%s", stderr.String())
	var observed struct {
		SnapshotID string
		Requests   []eventStoreSnapshotRequest
	}
	require.NoError(t, json.Unmarshal(output, &observed), "%s", output)
	require.Equal(t, storeSnapshotID, observed.SnapshotID)
	return observed.Requests
}

const eventStoreSnapshotAWS = `
import base64
from contextlib import redirect_stdout
import gzip
import hashlib
import io
import json
import os
import runpy
import sys
from threading import Lock
from types import ModuleType, SimpleNamespace

snapshot = "snap-0123456789abcdef0"
account = "000000000000"
region = "example-region-1"
block_size = 512 * 1024
blocks = {}
requests = set()
completed = False
lock = Lock()

def checksum(data):
    return base64.b64encode(hashlib.sha256(data).digest()).decode("ascii")

class EC2:
    def describe_snapshots(self, *, OwnerIds, SnapshotIds):
        assert OwnerIds == ["self"] and SnapshotIds == [snapshot]
        return {"Snapshots": [{
            "SnapshotId": snapshot, "OwnerId": account, "Encrypted": True, "VolumeSize": 1,
            "Description": os.environ["EVENTSTORE_SEED_DESCRIPTION"],
            "KmsKeyId": os.environ["EVENTSTORE_SEED_KEY_ARN"],
            "State": "completed" if completed else "pending",
        }]}

class EBS:
    def put_snapshot_block(self, *, SnapshotId, BlockIndex, DataLength, BlockData, Checksum, ChecksumAlgorithm):
        assert not completed and DataLength == len(BlockData) == block_size
        assert ChecksumAlgorithm == "SHA256" and Checksum == checksum(BlockData)
        data = gzip.compress(BlockData, compresslevel=1, mtime=0)
        with lock:
            assert BlockIndex not in blocks
            blocks[BlockIndex] = data
        return {"Checksum": Checksum, "ChecksumAlgorithm": ChecksumAlgorithm}

    def complete_snapshot(self, *, SnapshotId, ChangedBlocksCount):
        global completed
        assert not completed and ChangedBlocksCount == len(blocks)
        completed = True
        return {"Status": "completed"}

    def list_snapshot_blocks(self, *, SnapshotId, MaxResults, NextToken=None):
        assert completed
        start = int(NextToken or 0)
        end = start + MaxResults
        page = {"BlockSize": block_size, "VolumeSize": 1, "Blocks": [
            {"BlockIndex": index, "BlockToken": str(index)} for index in sorted(blocks)[start:end]
        ]}
        if end < len(blocks):
            page["NextToken"] = str(end)
        return page

    def get_snapshot_block(self, *, SnapshotId, BlockIndex, BlockToken):
        assert completed and BlockToken == str(BlockIndex)
        data = gzip.decompress(blocks[BlockIndex])
        return {"BlockData": io.BytesIO(data), "DataLength": len(data),
                "ChecksumAlgorithm": "SHA256", "Checksum": checksum(data)}

class ObservedEBS:
    def __init__(self, region):
        self.region = region
        self.ebs = EBS()

    def __getattr__(self, name):
        operation = getattr(self.ebs, name)
        action = "ebs:" + "".join(word.capitalize() for word in name.split("_"))

        def call(**request):
            with lock:
                requests.add((action, request["SnapshotId"], self.region))
            assert request["SnapshotId"] == snapshot
            return operation(**request)

        return call

def client(service, *, region_name, config):
    assert region_name == region
    return {"ec2": EC2, "ebs": lambda: ObservedEBS(region_name)}[service]()

class ClientError(Exception):
    pass

for name in ("boto3", "botocore", "botocore.config", "botocore.exceptions"):
    sys.modules[name] = ModuleType(name)
sys.modules["boto3"].client = client
sys.modules["botocore.config"].Config = SimpleNamespace
sys.modules["botocore.exceptions"].ClientError = ClientError

module, handler = sys.argv[1].rsplit(".", 1)
context = SimpleNamespace(
    invoked_function_arn=f"arn:aws:lambda:{region}:{account}:function:fixture-writer",
    get_remaining_time_in_millis=lambda: 600_000,
)
with redirect_stdout(sys.stderr):
    result = runpy.run_path(module + ".py")[handler](json.loads(sys.argv[2]), context)
result["requests"] = [
    {"action": action, "snapshotId": snapshot_id, "region": requested_region}
    for action, snapshot_id, requested_region in sorted(requests)
]
print(json.dumps(result))
`

func TestEventStoreFitsSeedLambdaNamesForLongComponentNames(t *testing.T) {
	name := "deployment-with-a-long-existing-event-store"
	args := exampleStoreArgs()
	args.NamePrefix = "trial-"
	children, _, err := runStoreNamedOn(t, newStoreMocks(), name, args)
	require.NoError(t, err)
	start := children[name+"-data-seed-start-function"].Inputs["name"].StringValue()
	upload := children[name+"-data-seed-function"].Inputs["name"].StringValue()
	require.Regexp(t, `^[A-Za-z0-9_-]{1,64}$`, start)
	require.Regexp(t, `^[A-Za-z0-9_-]{1,64}$`, upload)
	require.NotEqual(t, start, upload)
}

func TestEventStoreRefusesAVolumeWithoutAVerifiedSeed(t *testing.T) {
	args := replicatedStoreArgs()
	m := zonedStoreMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if args.Name == "example-store-data-seed" {
			return "", resource.PropertyMap{"result": resource.NewProperty(`{}`)}
		}
		return computed(args)
	}
	_, _, err := runStoreOn(t, m, args)
	require.ErrorContains(t, err, "the EventStore snapshot writer returned no snapshot ID")
	for _, registration := range m.Registrations() {
		require.NotEqual(t, ebsVolumeType, registration.Type, "a volume consumed the allocation before verified upload")
	}
}

func TestEventStoreReplacesItsInstanceAroundTheVolumeAndInterface(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	instance := inputsOf(t, children, "example-store-instance")
	require.Contains(t, children["example-store-instance"].RPC.GetIgnoreChanges(), "userDataBase64")
	require.True(t, children["example-store-instance"].RPC.GetDeleteBeforeReplace())
	primary := instance["primaryNetworkInterface"].(map[string]any)
	require.Equal(t, "example-store-eni-id", primary["networkInterfaceId"])
	require.NotContains(t, primary, "deleteOnTermination", "the AWS provider computes the primary interface's deletion flag")
	require.Equal(t, map[string]any{
		"deviceName": "/dev/sdf", "instanceId": "example-store-instance-id", "volumeId": storeVolumeID, "stopInstanceBeforeDetaching": true,
	}, inputsOf(t, children, "example-store-data-attachment"))
	require.True(t, children["example-store-data-attachment"].RPC.GetDeleteBeforeReplace())
	require.Equal(t, map[string]any{
		"subnetId": "example-subnet-a", "securityGroups": []any{"example-store-sg-id"},
		"description": "The event store example-store", "tags": tags("example-store"),
	}, inputsOf(t, children, "example-store-eni"))
	require.Equal(t, map[string]any{"httpEndpoint": "enabled", "httpTokens": "required", "httpPutResponseHopLimit": float64(1)},
		instance["metadataOptions"])
	require.Equal(t, "example-store-instance-profile-autonamed", instance["iamInstanceProfile"])
}

func TestEventStoreNamingItsPlacementReadsNothing(t *testing.T) {
	args := exampleStoreArgs()
	args.AvailabilityZone = pulumi.String("example-region-1b")
	args.AmiId = pulumi.String("ami-0fedcba9876543210")
	m := newStoreMocks()
	answer := m.CallResult
	var mu sync.Mutex
	var reads []string
	m.CallResult = func(a pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if strings.HasPrefix(a.Token, "aws:") {
			mu.Lock()
			reads = append(reads, a.Token)
			mu.Unlock()
		}
		return answer(a)
	}
	children, _, err := runStoreOn(t, m, args)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"aws:ebs/getDefaultKmsKey:getDefaultKmsKey", "aws:kms/getKey:getKey", "aws:index/getCallerIdentity:getCallerIdentity", "aws:iam/getRole:getRole"}, reads,
		"explicit placement leaves only the reads for the snapshot seed's encryption key, for the account that the role ARNs must name and for the role that instanceRoleArn names")
	require.Equal(t, "example-region-1b", inputsOf(t, children, "example-store-data")["availabilityZone"])
}

func TestEventStoreAmi(t *testing.T) {
	children, _ := mustRunStore(t, minimalStoreArgs())
	require.Equal(t, latestArm64Ami, inputsOf(t, children, "example-store-instance")["ami"])
	require.Equal(t, "m7g.large", inputsOf(t, children, "example-store-instance")["instanceType"])
	require.ElementsMatch(t, []string{"ami", "userDataBase64"}, children["example-store-instance"].RPC.GetIgnoreChanges())
	checkStoreCloudInitStartsSSM(t, storeCloudConfig(t, children))
	require.False(t, children["example-store-instance"].Inputs["ami"].IsSecret(), "a public AMI id is no secret in a preview")

	args := minimalStoreArgs()
	args.AmiId = pulumi.String("ami-0fedcba9876543210")
	children, _ = mustRunStore(t, args)
	require.Equal(t, "ami-0fedcba9876543210", inputsOf(t, children, "example-store-instance")["ami"])
	require.Equal(t, []string{"userDataBase64"}, children["example-store-instance"].RPC.GetIgnoreChanges())
	require.NotContains(t, inputsOf(t, children, "example-store-instance"), "userDataBase64")
	require.NotEmpty(t, inputsOf(t, children, "example-store-config-apply")["targets"])

	args.AmiId = pulumi.String("example-image").ToStringOutput()
	_, _, err := runStore(t, args)
	require.Error(t, err)
	args.AmiId = pulumi.String("ami-0fedcba9876543210").ToStringOutput()
	children, _, err = runStore(t, args)
	require.NoError(t, err)
	require.Equal(t, "ami-0fedcba9876543210", inputsOf(t, children, "example-store-instance")["ami"])
}

func checkStoreCloudInitStartsSSM(t *testing.T, rendered string) {
	t.Helper()
	header, _, _ := strings.Cut(rendered, "\n")
	require.Equal(t, "#cloud-config", header)
	var cloudConfig struct {
		RunCommands []yaml.Node `yaml:"runcmd"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(rendered), &cloudConfig))
	require.NotEmpty(t, cloudConfig.RunCommands, "cloud-init must have commands to bring up Systems Manager")

	dir := t.TempDir()
	effects := filepath.Join(dir, "service-state")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "systemctl"), []byte(`#!/bin/sh
set -eu
operation=
service=
start=no
for argument do
    case "$argument" in
        enable|start) test -z "$operation"; operation="$argument";;
        --now) start=yes;;
        amazon-ssm-agent.service) test -z "$service"; service="$argument";;
        *) exit 2;;
    esac
done
test -n "$operation" && test -n "$service" || exit 2
if test "$start" = yes && test "$operation" != enable; then exit 2; fi
if test "$operation" = enable; then printf 'enabled\n' >> "$SSM_EFFECTS"; fi
if test "$operation" = start || test "$start" = yes; then printf 'started\n' >> "$SSM_EFFECTS"; fi
`), 0o700))
	for _, node := range cloudConfig.RunCommands {
		var cmd *exec.Cmd
		switch node.Kind {
		case yaml.ScalarNode:
			cmd = exec.CommandContext(t.Context(), "/bin/sh", "-c", node.Value)
		case yaml.SequenceNode:
			var argv []string
			require.NoError(t, node.Decode(&argv))
			require.NotEmpty(t, argv)
			args := append([]string{"-c", `exec "$@"`, "runcmd"}, argv...)
			cmd = exec.CommandContext(t.Context(), "/bin/sh", args...)
		default:
			t.Fatalf("cloud-init runcmd entry has unexpected YAML kind %v", node.Kind)
		}
		cmd.Env = []string{"PATH=" + dir, "SSM_EFFECTS=" + effects}
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "runcmd: %s", output)
	}
	got, err := os.ReadFile(effects)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"enabled", "started"}, strings.Fields(string(got)))
}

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

func TestEventStoreRoleReadsOnlyTheReadersSecrets(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	secrets := inputsOf(t, children, "example-store-instance-secrets-read")
	require.Equal(t, storeRoleName, secrets["role"], "the grant is on the role that the caller made")
	read := secrets["policy"].(string)
	requireEventStoreGrant(t, read, "secretsmanager:GetSecretValue", "arn:example:example-store-connect-password", true)
	requireEventStoreGrant(t, read, "secretsmanager:GetSecretValue", storeSeedArn, false)
	requireEventStoreGrant(t, read, "secretsmanager:GetSecretValue", "arn:example:example-store-schema-password", false)
	requireEventStoreGrant(t, read, "secretsmanager:PutSecretValue", "arn:example:example-store-connect-password", false)
	logs := inputsOf(t, children, "example-store-instance-logs-write")["policy"].(string)
	requireEventStoreGrant(t, logs, "logs:CreateLogStream", "arn:example:example-store-log-group:log-stream:clickhouse", true)
	requireEventStoreGrant(t, logs, "logs:PutLogEvents", "arn:example:example-store-log-group:log-stream:clickhouse", true)
	requireEventStoreGrant(t, logs, "logs:PutLogEvents", "arn:example:another-log-group:log-stream:clickhouse", false)
	requireEventStoreGrant(t, logs, "logs:DeleteLogStream", "arn:example:example-store-log-group:log-stream:clickhouse", false)
	require.Equal(t, storeRoleName, inputsOf(t, children, "example-store-instance-profile")["role"])
	require.NotContains(t, children, "example-store-instance-role", "the caller makes the reader's role, so that the broker can list it")
}

func TestEventStoreRolesMintNATSTokensForTheirAudienceAlone(t *testing.T) {
	children, _, err := runStoreOn(t, zonedStoreMocks(), replicatedStoreArgs())
	require.NoError(t, err)
	for machine, role := range map[string]string{"example-store": storeRoleName, "example-store-replica": storeReplicaRoleName} {
		require.Equal(t, role, inputsOf(t, children, machine+"-instance-profile")["role"], machine)
		require.NotContains(t, children, machine+"-instance-role", machine)
		mint := inputsOf(t, children, machine+"-instance-mint-role-tokens")
		require.Equal(t, role, mint["role"], machine)
		var document struct {
			Statement []struct {
				Effect, Action, Resource string
				Condition                map[string]map[string]any
			}
		}
		require.NoError(t, json.Unmarshal([]byte(mint["policy"].(string)), &document), machine)
		require.Len(t, document.Statement, 1, machine)
		statement := document.Statement[0]
		require.Equal(t, "Allow", statement.Effect, machine)
		require.Equal(t, "sts:GetWebIdentityToken", statement.Action, machine)
		require.Equal(t, []any{storeNatsAudience}, statement.Condition["ForAllValues:StringEquals"]["sts:IdentityTokenAudience"], machine)
		require.Equal(t, "false", statement.Condition["Null"]["sts:IdentityTokenAudience"], machine)
		require.Equal(t, float64(3600), statement.Condition["NumericLessThanEquals"]["sts:DurationSeconds"], machine)
	}
	for _, keeper := range []string{"example-store-keeper-1", "example-store-keeper-2", "example-store-keeper-3"} {
		require.Contains(t, inputsOf(t, children, keeper+"-instance-role")["assumeRolePolicy"], `"ec2.amazonaws.com"`, "a keeper keeps a role of its own")
		require.NotContains(t, children, keeper+"-instance-mint-role-tokens", "a keeper signs in to no NATS")
	}
}

func TestEventStoreSSMCommandAndSessionRights(t *testing.T) {
	for _, sessions := range []bool{false, true} {
		args := exampleStoreArgs()
		args.SsmSessions = sessions
		children, _ := mustRunStore(t, args)
		const role = storeRoleName
		var policies []string
		for name, registration := range children {
			if raw, ok := registration.Inputs["role"]; !ok || !raw.IsString() || raw.StringValue() != role {
				continue
			}
			require.NotEqual(t, "aws:iam/rolePolicyAttachment:RolePolicyAttachment", registration.Type, name)
			if registration.Type == "aws:iam/rolePolicy:RolePolicy" {
				policies = append(policies, registration.Inputs["policy"].StringValue())
			}
		}
		require.NotEmpty(t, policies)
		const ssm = "arn:aws:ssm:example-region-1:000000000000:"
		const ec2 = "arn:aws:ec2:example-region-1:000000000000:"
		const instance = "example-store-instance-id"
		for _, request := range []struct {
			action, resource string
			allowed          bool
		}{
			{"ssmmessages:CreateControlChannel", "*", true},
			{"ssmmessages:OpenControlChannel", "*", true},
			{"ssm:UpdateInstanceInformation", ec2 + "instance/" + instance, true},
			{"ssm:ListInstanceAssociations", ec2 + "instance/" + instance, true},
			{"ssm:GetDocument", ssm + "document/envoy-event-store-" + instance, true},
			{"ssm:GetDocument", ssm + "document/another-store", false},
			{"ssm:GetParameter", ssm + "parameter/fixture-account-secret", false},
			{"ssm:GetParameters", ssm + "parameter/fixture-account-secret", false},
			{"ssm:GetParametersByPath", ssm + "parameter/fixture-account-secret", false},
			{"ssm:SendCommand", ec2 + "instance/" + instance, false},
			{"ssm:StartSession", ec2 + "instance/" + instance, false},
			{"ssmmessages:CreateDataChannel", "*", sessions},
			{"ssmmessages:OpenDataChannel", ssm + "session/example-operator-0123456789", sessions},
		} {
			got := false
			for _, policy := range policies {
				got = got || eventStorePolicyAllows(t, policy, request.action, request.resource, ec2+"instance/"+instance)
			}
			require.Equal(t, request.allowed, got, "ssmSessions=%t %s %s", sessions, request.action, request.resource)
		}
		status := inputsOf(t, children, "example-store-instance-ssm")["policy"].(string)
		const association = ssm + "association/12345678-2345-6789-abcd-123456789012"
		require.True(t, eventStorePolicyAllows(t, status, "ssm:UpdateInstanceAssociationStatus", association, ec2+"instance/"+instance))
		require.False(t, eventStorePolicyAllows(t, status, "ssm:UpdateInstanceAssociationStatus", association, ec2+"instance/another-store"))
		require.Contains(t, strings.Join(children["example-store-config-apply"].RPC.GetDependencies(), " "), "::example-store-instance-ssm")
	}
}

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
	require.Equal(t, storeOutput{"example-store-instance-id", false}, outputs["instanceId"])
	require.Equal(t, storeOutput{storeRoleArn, false}, outputs["roleArn"])
	require.Equal(t, storeVolumeID, outputs["volumeId"].value)
	require.Equal(t, "example-subnet-a", outputs["subnetId"].value)
	require.Equal(t, "example-store-sg-id", outputs["securityGroupId"].value)
}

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
		{"envoyImage", func(a *envoyaws.EventStoreArgs) { a.EnvoyImage = "example.registry/envoy:latest" }},
		{"natsUrls", func(a *envoyaws.EventStoreArgs) { a.NatsUrls = nil }},
		{"natsSeedSecretArn", func(a *envoyaws.EventStoreArgs) { a.NatsSeedSecretArn = pulumi.String(storeSeedArn) }},
		{"natsAudience", func(a *envoyaws.EventStoreArgs) { a.NatsAudience = "" }},
		{"instanceRoleArn", func(a *envoyaws.EventStoreArgs) { a.InstanceRoleArn = nil }},
		{"replicaInstanceRoleArn", func(a *envoyaws.EventStoreArgs) { a.ReplicaInstanceRoleArn = pulumi.String(storeReplicaRoleArn) }},
		{"alarmTopicArn", func(a *envoyaws.EventStoreArgs) {
			a.AlarmTopicArn = pulumi.String("arn:aws:sqs:example-region-1:000000000000:alarms")
		}},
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

func TestEventStoreRefusesRolesItsHostsCannotSignInWith(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		edit              func(*envoyaws.EventStoreArgs)
	}{
		{"a seed secret", "natsSeedSecretArn", "clickhouse/-/*=<role ARN>", func(a *envoyaws.EventStoreArgs) { a.NatsSeedSecretArn = pulumi.String(storeSeedArn) }},
		{"an audience with a space", "natsAudience", "no whitespace", func(a *envoyaws.EventStoreArgs) { a.NatsAudience = "example nats" }},
		{"a user in instanceRoleArn", "instanceRoleArn", "the ARN of an IAM role", func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:user/example-store-reader")
		}},
		{"no ARN in instanceRoleArn", "instanceRoleArn", "the ARN of an IAM role", func(a *envoyaws.EventStoreArgs) { a.InstanceRoleArn = pulumi.String(storeRoleName) }},
		{"a copy without its role", "replicaInstanceRoleArn", "a role of its own", func(a *envoyaws.EventStoreArgs) { a.ReplicaInstanceRoleArn = nil }},
		{"a copy with the primary's role", "replicaInstanceRoleArn", "must name another role than instanceRoleArn", func(a *envoyaws.EventStoreArgs) {
			a.ReplicaInstanceRoleArn = pulumi.String(storeRoleArn)
		}},
		{"a copy's role of the primary's name on another path", "replicaInstanceRoleArn", "must name another role than instanceRoleArn", func(a *envoyaws.EventStoreArgs) {
			a.ReplicaInstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:role/other/" + storeRoleName)
		}},
		{"a copy's role of the primary's name in capitals", "replicaInstanceRoleArn", "must name another role than instanceRoleArn", func(a *envoyaws.EventStoreArgs) {
			a.ReplicaInstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:role/envoy/" + strings.ToUpper(storeRoleName))
		}},
		{"a copy's role that is no role", "replicaInstanceRoleArn", "the ARN of an IAM role", func(a *envoyaws.EventStoreArgs) {
			a.ReplicaInstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:policy/example")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := replicatedStoreArgs()
			tc.edit(args)
			_, _, err := runStoreOn(t, zonedStoreMocks(), args)
			requireInputError(t, err, tc.input)
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, tc := range []struct {
		name, want string
		edit       func(*envoyaws.EventStoreArgs)
	}{
		{"a user in instanceRoleArn once it resolves", "instanceRoleArn must be the ARN of an IAM role", func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:user/example-store-reader").ToStringOutput()
		}},
		{"a copy with the primary's role once it resolves", "replicaInstanceRoleArn must name another role than instanceRoleArn", func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String(storeRoleArn).ToStringOutput()
			a.ReplicaInstanceRoleArn = pulumi.String(storeRoleArn).ToStringOutput()
		}},
		{"a role of another account", "instanceRoleArn must name a role of account 000000000000", func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String("arn:aws:iam::111111111111:role/envoy/" + storeRoleName)
		}},
		{"a role of another partition", "instanceRoleArn must name a role of account 000000000000", func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String("arn:aws-us-gov:iam::000000000000:role/envoy/" + storeRoleName)
		}},
		{"a copy's role of another account", "replicaInstanceRoleArn must name a role of account 000000000000", func(a *envoyaws.EventStoreArgs) {
			a.ReplicaInstanceRoleArn = pulumi.String("arn:aws:iam::111111111111:role/envoy/example-store-copy-reader")
		}},
		{"a role of this account's name on another path", "instanceRoleArn is arn:aws:iam::000000000000:role/other-team/" + storeRoleName + ", but the role of that name in this account is " + storeRoleArn, func(a *envoyaws.EventStoreArgs) {
			a.InstanceRoleArn = pulumi.String("arn:aws:iam::000000000000:role/other-team/" + storeRoleName)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := replicatedStoreArgs()
			tc.edit(args)
			_, _, err := runStoreOn(t, zonedStoreMocks(), args)
			require.ErrorContains(t, err, eventStoreType+" example-store: "+tc.want)
		})
	}
	t.Run("a recovering store without a copy's role", func(t *testing.T) {
		args := replicatedStoreArgs()
		args.ReplicaCount, args.ReplicaInstanceRoleArn = pulumi.IntRef(1), nil
		children, _, err := runStoreOn(t, zonedStoreMocks(), args)
		require.NoError(t, err, "a store that runs no copy needs no role for it")
		require.NotContains(t, children, "example-store-replica-instance")
	})
}

func TestEventStoreGivesNothingToARoleItsInputDoesNotName(t *testing.T) {
	const copyName = "example-store-copy-reader"
	for _, tc := range []struct {
		name, arn, refusal string
	}{
		{"a role of this account", "arn:aws:iam::000000000000:role/envoy/" + copyName, ""},
		{"a role of another account", "arn:aws:iam::111111111111:role/envoy/" + copyName, "replicaInstanceRoleArn must name a role of account 000000000000"},
		{"a role of this account's name on another path", "arn:aws:iam::000000000000:role/other-team/" + copyName,
			"replicaInstanceRoleArn is arn:aws:iam::000000000000:role/other-team/" + copyName + ", but the role of that name in this account is arn:aws:iam::000000000000:role/envoy/" + copyName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := replicatedStoreArgs()
			args.ReplicaInstanceRoleArn = pulumi.String(tc.arn)
			m := zonedStoreMocks()
			_, _, err := runStoreOn(t, m, args)
			var given []string
			for _, r := range m.Registrations() {
				if r.Type != "aws:iam/rolePolicy:RolePolicy" && r.Type != "aws:iam/instanceProfile:InstanceProfile" {
					continue
				}
				if role, ok := r.Inputs["role"]; ok && role.IsString() && role.StringValue() == copyName {
					given = append(given, r.Name)
				}
			}
			if tc.refusal == "" {
				require.NoError(t, err)
				require.NotEmpty(t, given, "control: the copy's role as IAM names it takes its profile and its grants")
				return
			}
			require.ErrorContains(t, err, eventStoreType+" example-store: "+tc.refusal)
			require.Empty(t, given, "the role of that name in this account takes no profile and no grant")
		})
	}
}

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
			children := childrenOf(t, m)
			for name, input := range map[string]string{"example-store-instance": "ami", "example-store-config": "content"} {
				registration := children[name]
				require.Contains(t, registration.RPC.GetPropertyDependencies()[input].GetUrns(), string(upstream), input)
				require.Equal(t, tc.dryRun, registration.Inputs[resource.PropertyKey(input)].ContainsUnknowns(), input)
			}
			require.Equal(t, []string{"userDataBase64"}, children["example-store-instance"].RPC.GetIgnoreChanges())
		})
	}
}

func TestEventStoreAdmitsTheWholeVpcByItsCidr(t *testing.T) {
	args := minimalStoreArgs()
	args.IngressCidrBlocks = []string{"10.0.0.0/16"}
	children, _ := mustRunStore(t, args)
	for _, port := range []string{"8123", "9000"} {
		require.Equal(t, []any{"10.0.0.0/16"}, inputsOf(t, children, "example-store-sg-ingress-"+port+"-cidr-10-0-0-0-16")["cidrBlocks"])
	}
}
