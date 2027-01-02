package aws

import (
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/distribution/reference"
	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

var (
	intakeRegistryHost = regexp.MustCompile(`^([0-9]{12})\.(dkr\.ecr(?:-fips)?|dkr-ecr)\.([a-z][a-z0-9-]*-[0-9]+)\.(.+)$`)
	intakeSecretName   = regexp.MustCompile(`^secret:[A-Za-z0-9/_+=.@-]+-[A-Za-z0-9]{6}$`)
	intakeAccountID    = regexp.MustCompile(`^[0-9]{12}$`)
	intakeRegionName   = regexp.MustCompile(`^[a-z][a-z0-9-]*-[0-9]+$`)
	intakePartition    = regexp.MustCompile(`^aws(-[a-z0-9]+)*$`)
	intakeKeyResource  = regexp.MustCompile(`^key/([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|mrk-[0-9a-f]{32})$`)
)

func intakeSigningSecrets(github, slack string) ([]string, error) {
	for _, item := range []struct{ field, value string }{
		{"githubWebhookSecretArn", github}, {"slackSigningSecretArn", slack},
	} {
		parsed, err := arn.Parse(item.value)
		if err != nil || !intakePartition.MatchString(parsed.Partition) || parsed.Service != "secretsmanager" ||
			!intakeAccountID.MatchString(parsed.AccountID) || !intakeRegionName.MatchString(parsed.Region) || !intakeSecretName.MatchString(parsed.Resource) {
			return nil, core.InputErrorf(item.field, "%s must be the full Secrets Manager ARN of a signing secret stored as a raw string, without a JSON key or version selector", item.field)
		}
	}
	if github == slack {
		return nil, core.InputErrorf("slackSigningSecretArn", "slackSigningSecretArn must name a different secret from githubWebhookSecretArn")
	}
	return []string{github, slack}, nil
}

func intakeImageRepository(ctx *pulumi.Context, image reference.Named, invoke pulumi.InvokeOption) pulumi.StringOutput {
	registry := intakeRegistryHost.FindStringSubmatch(reference.Domain(image))
	if registry == nil {
		return pulumi.String("").ToStringOutput()
	}
	return awssdk.GetPartitionOutput(ctx, awssdk.GetPartitionOutputArgs{}, invoke).ApplyT(func(p awssdk.GetPartitionResult) string {
		account, endpoint, region, suffix := registry[1], registry[2], registry[3], registry[4]
		if endpoint == "dkr-ecr" {
			if suffix != "on.aws" || p.DnsSuffix != "amazonaws.com" {
				return ""
			}
		} else if suffix != p.DnsSuffix {
			return ""
		}
		return (arn.ARN{
			Partition: p.Partition, Service: "ecr", Region: region, AccountID: account, Resource: "repository/" + reference.Path(image),
		}).String()
	}).(pulumi.StringOutput)
}

func intakeExecutionDocument(logGroupArn string, secrets []string, repository string, githubKey, slackKey *string) (string, error) {
	statements := []core.Object{
		allow([]string{"logs:CreateLogStream", "logs:PutLogEvents"}, logGroupArn+":log-stream:"+intakeReceiverContainer+"/*"),
		allow("secretsmanager:GetSecretValue", secrets),
	}
	for _, item := range []struct {
		field, secret string
		key           *string
	}{
		{"githubWebhookSecretKeyArn", secrets[0], githubKey},
		{"slackSigningSecretKeyArn", secrets[1], slackKey},
	} {
		if item.key == nil {
			continue
		}
		statement, err := intakeSigningKeyStatement(item.field, item.secret, *item.key)
		if err != nil {
			return "", err
		}
		statements = append(statements, statement)
	}
	if repository != "" {
		statements = append(statements,
			allow("ecr:GetAuthorizationToken", "*"),
			allow([]string{"ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"}, repository),
		)
	}
	return policyDocument(statements...), nil
}

func intakeSigningKeyStatement(field, secretARN, keyARN string) (core.Object, error) {
	secret, secretErr := arn.Parse(secretARN)
	key, keyErr := arn.Parse(keyARN)
	if secretErr != nil || keyErr != nil || key.Service != "kms" || key.Partition != secret.Partition ||
		key.Region != secret.Region || !intakePartition.MatchString(key.Partition) ||
		!intakeAccountID.MatchString(key.AccountID) || !intakeKeyResource.MatchString(key.Resource) {
		return nil, core.InputErrorf(field, "%s must be a full KMS key ARN in the signing secret's region and partition", field)
	}
	return append(allow("kms:Decrypt", keyARN), core.Field{
		Key: "Condition", Value: core.Object{{Key: "StringEquals", Value: core.Object{
			{Key: "kms:EncryptionContext:SecretARN", Value: secretARN},
			// KMS uses amazonaws.com in ViaService even in other partitions.
			{Key: "kms:ViaService", Value: "secretsmanager." + secret.Region + ".amazonaws.com"},
		}}},
	}), nil
}
