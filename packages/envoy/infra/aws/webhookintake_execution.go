package aws

import (
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/distribution/reference"
	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

var (
	intakeRegistryHost = regexp.MustCompile(`^([0-9]{12})\.(dkr\.ecr(?:-fips)?|dkr-ecr)\.([a-z][a-z0-9-]*-[0-9]+)\.(.+)$`)
	intakeSecretName   = regexp.MustCompile(`^secret:[A-Za-z0-9/_+=.@-]+-[A-Za-z0-9]{6}$`)
	intakeAccountID    = regexp.MustCompile(`^[0-9]{12}$`)
	intakeRegionName   = regexp.MustCompile(`^[a-z][a-z0-9-]*-[0-9]+$`)
)

func intakeSigningSecrets(github, slack string) ([]string, error) {
	for _, item := range []struct{ field, value string }{
		{"githubWebhookSecretArn", github}, {"slackSigningSecretArn", slack},
	} {
		parsed, err := arn.Parse(item.value)
		if err != nil || parsed.Partition == "" || parsed.Service != "secretsmanager" ||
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

func intakeExecutionDocument(logGroupArn string, secrets []string, repository string) string {
	statements := []core.Object{
		allow([]string{"logs:CreateLogStream", "logs:PutLogEvents"}, logGroupArn+":log-stream:"+intakeReceiverContainer+"/*"),
		allow("secretsmanager:GetSecretValue", secrets),
	}
	if repository != "" {
		statements = append(statements,
			allow("ecr:GetAuthorizationToken", "*"),
			allow([]string{"ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"}, repository),
		)
	}
	return policyDocument(statements...)
}
