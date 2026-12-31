package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const apiTokenLength = 64

type apiToken struct {
	secretArn pulumi.StringOutput
	version   *secretsmanager.SecretVersion
}

func newAPIToken(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption) (apiToken, error) {
	value, err := random.NewRandomPassword(ctx, name+"-api-token-value", &random.RandomPasswordArgs{
		Length:  pulumi.Int(apiTokenLength),
		Special: pulumi.Bool(false),
	}, child...)
	if err != nil {
		return apiToken{}, err
	}
	secret, err := secretsmanager.NewSecret(ctx, name+"-api-token", &secretsmanager.SecretArgs{
		Description: pulumi.String("The API token of the Envoy listener " + name),
		Tags:        tags,
	}, child...)
	if err != nil {
		return apiToken{}, err
	}
	version, err := secretsmanager.NewSecretVersion(ctx, name+"-api-token-version", &secretsmanager.SecretVersionArgs{
		SecretId:     secret.ID(),
		SecretString: pulumi.ToSecret(value.Result).(pulumi.StringOutput),
	}, child...)
	if err != nil {
		return apiToken{}, err
	}
	return apiToken{secretArn: secret.Arn, version: version}, nil
}
