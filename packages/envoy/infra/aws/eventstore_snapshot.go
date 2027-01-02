package aws

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ebs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lambda"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const eventStoreMediaSHA256 = "0c3dbb0dee53ef767e1c3debaea804688d04536aa692f76d6795838631636ea0"

//go:embed eventstore-empty.ext4.gz.base64
var eventStoreMedia string

//go:embed eventstore_snapshot.py
var eventStoreSnapshotHandler string

var eventStoreSnapshotID = regexp.MustCompile(`^snap-(?:[0-9a-f]{8}|[0-9a-f]{17})$`)

func newEventStoreDataSnapshot(ctx *pulumi.Context, name string, args *EventStoreArgs, tags pulumi.StringMap,
	child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (pulumi.StringOutput, error) {
	defaultKey := ebs.LookupDefaultKmsKeyOutput(ctx, ebs.LookupDefaultKmsKeyOutputArgs{}, invoke).KeyArn()
	key := kms.LookupKeyOutput(ctx, kms.LookupKeyOutputArgs{KeyId: defaultKey}, invoke).Arn()
	roleArgs := &iam.RoleArgs{
		Path:                pulumi.String(cmp.Or(args.IamPath, "/")),
		AssumeRolePolicy:    pulumi.String(trustPolicy("lambda.amazonaws.com")),
		PermissionsBoundary: args.PermissionsBoundaryArn,
		Tags:                tags,
	}
	if args.NamePrefix != "" {
		roleArgs.NamePrefix = pulumi.String(args.NamePrefix)
	}
	role, err := iam.NewRole(ctx, name+"-seed-role", roleArgs, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	description := pulumi.All(role.Arn, role.UniqueId, key).ApplyT(func(values []any) string {
		digest := sha256.Sum256([]byte(values[0].(string) + "\n" + values[1].(string) + "\n" +
			values[2].(string) + "\n" + eventStoreMediaSHA256))
		return fmt.Sprintf("Envoy EventStore seed %x", digest)
	}).(pulumi.StringOutput)
	startPolicy := pulumi.All(description, key).ApplyT(func(values []any) (string, error) {
		return eventStoreSnapshotStartPolicy(values[0].(string), values[1].(string))
	}).(pulumi.StringOutput)
	startGrant, err := newInlinePolicy(ctx, name+"-data-seed-access", role.Name, startPolicy, child)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	archive := pulumi.NewAssetArchive(map[string]any{
		"index.py":       pulumi.NewStringAsset(eventStoreSnapshotHandler),
		"ext4.gz.base64": pulumi.NewStringAsset(eventStoreMedia),
	})
	environment := &lambda.FunctionEnvironmentArgs{Variables: pulumi.StringMap{
		"EVENTSTORE_SEED_DESCRIPTION":  description,
		"EVENTSTORE_SEED_KEY_ARN":      key,
		"EVENTSTORE_SEED_MEDIA_SHA256": pulumi.String(eventStoreMediaSHA256),
	}}
	startFunctionName := name + "-data-seed-start-function"
	startFunction, err := lambda.NewFunction(ctx, startFunctionName, &lambda.FunctionArgs{
		Name: eventStoreSeedFunctionName(startFunctionName, role.UniqueId),
		Code: archive, Handler: pulumi.String("index.begin"), Role: role.Arn,
		Runtime: pulumi.String(lambda.RuntimePython3d12), MemorySize: pulumi.Int(512), Timeout: pulumi.Int(300),
		Environment: environment, Tags: tags,
	}, withOpts(child, pulumi.DependsOn([]pulumi.Resource{startGrant}))...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	start, err := lambda.NewInvocation(ctx, name+"-data-seed-start", &lambda.InvocationArgs{
		FunctionName: startFunction.Name, LifecycleScope: pulumi.String("CREATE_ONLY"),
		Input:    pulumi.Sprintf(`{"media":%q,"key":%q}`, eventStoreMediaSHA256, key),
		Triggers: pulumi.StringMap{"seedScope": description},
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	startedID := start.Result.ApplyT(eventStoreSeedSnapshotID).(pulumi.StringOutput)
	writePolicy := pulumi.All(startedID, key).ApplyT(func(values []any) (string, error) {
		return eventStoreSnapshotUploadPolicy(values[0].(string), values[1].(string))
	}).(pulumi.StringOutput)
	writeGrant, err := newInlinePolicy(ctx, name+"-data-seed-upload-access", role.Name, writePolicy, child)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	uploadFunctionName := name + "-data-seed-function"
	uploadFunction, err := lambda.NewFunction(ctx, uploadFunctionName, &lambda.FunctionArgs{
		Name: eventStoreSeedFunctionName(uploadFunctionName, role.UniqueId),
		Code: archive, Handler: pulumi.String("index.upload"), Role: role.Arn,
		Runtime: pulumi.String(lambda.RuntimePython3d12), MemorySize: pulumi.Int(512), Timeout: pulumi.Int(600),
		Environment: environment, Tags: tags,
	}, withOpts(child, pulumi.DependsOn([]pulumi.Resource{writeGrant}))...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	upload, err := lambda.NewInvocation(ctx, name+"-data-seed", &lambda.InvocationArgs{
		FunctionName: uploadFunction.Name, LifecycleScope: pulumi.String("CREATE_ONLY"),
		Input:    pulumi.Sprintf(`{"snapshotId":%q,"media":%q,"key":%q}`, startedID, eventStoreMediaSHA256, key),
		Triggers: pulumi.StringMap{"seedScope": description},
	}, withOpts(child, pulumi.DeleteBeforeReplace(true))...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return upload.Result.ApplyT(eventStoreSeedSnapshotID).(pulumi.StringOutput), nil
}

func eventStoreSeedFunctionName(logicalName string, roleID pulumi.StringOutput) pulumi.StringPtrInput {
	// The AWS provider appends a hyphen and seven random characters to an automatic name.
	if len(logicalName) <= 64-8 {
		return nil
	}
	return roleID.ApplyT(func(id string) *string {
		digest := sha256.Sum256([]byte(id + "\n" + logicalName))
		name := fmt.Sprintf("envoy-event-store-%x", digest[:16])
		return &name
	}).(pulumi.StringPtrOutput)
}

func eventStoreSeedSnapshotID(result string) (string, error) {
	var seed struct {
		SnapshotID string `json:"snapshotId"`
	}
	if err := json.Unmarshal([]byte(result), &seed); err != nil {
		return "", fmt.Errorf("read the prepared EventStore snapshot: %w", err)
	}
	if !eventStoreSnapshotID.MatchString(seed.SnapshotID) {
		return "", fmt.Errorf("the EventStore snapshot writer returned no snapshot ID")
	}
	return seed.SnapshotID, nil
}

func eventStoreSnapshotStartPolicy(description, keyARN string) (string, error) {
	key, err := arn.Parse(keyARN)
	if err != nil || key.Service != "kms" || key.Region == "" {
		return "", fmt.Errorf("the EventStore seed key must have a regional KMS ARN")
	}
	snapshotARN := fmt.Sprintf("arn:%s:ec2:%s::snapshot/*", key.Partition, key.Region)
	return policyDocument(
		append(allow("ec2:DescribeSnapshots", "*"), core.Field{Key: "Condition", Value: core.Object{
			{Key: "StringEquals", Value: core.Object{{Key: "aws:RequestedRegion", Value: key.Region}}},
		}}),
		append(allow("ebs:StartSnapshot", snapshotARN), core.Field{Key: "Condition", Value: core.Object{
			{Key: "StringEquals", Value: core.Object{
				{Key: "aws:RequestedRegion", Value: key.Region}, {Key: "ebs:Description", Value: description},
			}},
			{Key: "NumericEquals", Value: core.Object{{Key: "ebs:VolumeSize", Value: 1}}},
			{Key: "Null", Value: core.Object{{Key: "ebs:ParentSnapshot", Value: "true"}}},
		}}),
		allow([]string{"kms:DescribeKey", "kms:Decrypt", "kms:GenerateDataKeyWithoutPlaintext"}, keyARN),
		append(allow("kms:CreateGrant", keyARN), core.Field{Key: "Condition", Value: core.Object{
			{Key: "Bool", Value: core.Object{{Key: "kms:GrantIsForAWSResource", Value: true}}},
		}}),
	), nil
}

func eventStoreSnapshotUploadPolicy(snapshotID, keyARN string) (string, error) {
	key, err := arn.Parse(keyARN)
	if err != nil || key.Service != "kms" || key.Region == "" || !eventStoreSnapshotID.MatchString(snapshotID) {
		return "", fmt.Errorf("the EventStore uploader needs an exact snapshot ID and regional KMS ARN")
	}
	snapshotARN := fmt.Sprintf("arn:%s:ec2:%s::snapshot/%s", key.Partition, key.Region, snapshotID)
	return policyDocument(append(allow([]string{
		"ebs:PutSnapshotBlock", "ebs:CompleteSnapshot", "ebs:ListSnapshotBlocks", "ebs:GetSnapshotBlock",
	}, snapshotARN), core.Field{Key: "Condition", Value: core.Object{
		{Key: "StringEquals", Value: core.Object{{Key: "aws:RequestedRegion", Value: key.Region}}},
	}})), nil
}
