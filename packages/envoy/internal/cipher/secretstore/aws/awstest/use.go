package awstest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
)

type STS struct{ Account, ARN string }

func (f STS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(f.Account), Arn: aws.String(f.ARN)}, nil
}

var signInVariables = []string{
	"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY",
	"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
}

func Use(t *testing.T, o *awsstore.Options, sm awsstore.WriterAPI, account, arn string) {
	t.Helper()
	for _, name := range signInVariables {
		t.Setenv(name, "")
	}
	o.Clients = func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		return sm, STS{Account: account, ARN: arn}, nil, nil
	}
}

func UseSources(o *awsstore.Options, sources []aws.CredentialSource) {
	inner := o.Clients
	o.Clients = func(ctx context.Context, region string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		sm, st, _, err := inner(ctx, region)
		return sm, st, sources, err
	}
}

func UseSDKLoading(o *awsstore.Options) {
	o.Clients = awsstore.Options{CredentialsEndpointRetryer: endpointRetryer}.WithDefaults().Clients
}

func Failing(t testing.TB) awsstore.Options {
	return awsstore.Options{Clients: func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		t.Errorf("an AWS writer loaded its clients from options the test did not arm (awstest.Failing): no fake arrived")
		return nil, nil, nil, errUnarmed
	}}
}

var errUnarmed = errors.New("the test armed no fake for this AWS collaborator")

func SignInOnly(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"AWS_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS",
		"AWS_ENDPOINT_URL_SECRETS_MANAGER", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	} {
		t.Setenv(name, "")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AWS_CONFIG_FILE", empty)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", empty)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA"+"EXAMPLEKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "not-a-"+"secret")
}
