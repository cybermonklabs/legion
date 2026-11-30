package awstest

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
)

// STS answers GetCallerIdentity with Account and ARN, the sign-in a writer's RequireAccount reads.
type STS struct{ Account, ARN string }

func (f STS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(f.Account), Arn: aws.String(f.ARN)}, nil
}

// signInVariables are the variables the AWS SDK chooses a sign-in by, which Use empties so the
// machine running the test chooses none.
var signInVariables = []string{
	"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY",
	"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
}

// Use makes o, the options an AWS writer of t opens with, write sm, signed in as arn in account,
// with no credential source named, and empties the variables that would choose a sign-in.
func Use(t *testing.T, o *awsstore.Options, sm awsstore.WriterAPI, account, arn string) {
	t.Helper()
	for _, name := range signInVariables {
		t.Setenv(name, "")
	}
	o.Clients = func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		return sm, STS{Account: account, ARN: arn}, nil, nil
	}
}

// UseSources makes the clients o opens an AWS writer with report sources as the credential sources
// the SDK resolved, over the Clients o holds now.
func UseSources(o *awsstore.Options, sources []aws.CredentialSource) {
	inner := o.Clients
	o.Clients = func(ctx context.Context, region string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		sm, st, _, err := inner(ctx, region)
		return sm, st, sources, err
	}
}

// UseSDKLoading makes o load the AWS SDK's own sign-in, for a test of that loading itself, which
// points every service the SDK reaches at a stand-in through its environment: the production
// default, with the pause between the attempts of the SDK's container-credentials endpoint client
// taken away (endpointRetryer, given as awsstore.Options.CredentialsEndpointRetryer), and every
// other client on the SDK's own retryer. Of the rows of cmd/cipher's
// TestTheAWSSDKsSignInFailurePrintsNoSetting (secret_aws_printed_test.go) that set an
// AWS_CONTAINER_* variable, only "AWS_CONTAINER_CREDENTIALS_FULL_URI with a token in its query"
// sends that client a request: its address drops each connection, so the client makes all its
// attempts, which the SDK's own backoff would hold seconds apart.
// "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE names no file" builds the client but fails reading the
// token file before any request, and "AWS_CONTAINER_CREDENTIALS_FULL_URI that does not parse"
// fails before the SDK builds it.
func UseSDKLoading(o *awsstore.Options) {
	o.Clients = awsstore.Options{CredentialsEndpointRetryer: endpointRetryer}.WithDefaults().Clients
}

// endpointRetryer is the retryer the AWS SDK's container-credentials endpoint client builds for
// itself where it is given none (credentials/endpointcreds/internal/client.New): the standard
// retryer, its attempts and retryable errors, 429 among them, with no backoff between attempts.
func endpointRetryer() aws.Retryer {
	return retry.NewStandard(func(o *retry.StandardOptions) {
		o.Retryables = append(o.Retryables, retry.RetryableHTTPStatusCode{
			Codes: map[int]struct{}{
				http.StatusTooManyRequests: {},
			},
		})
		o.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
	})
}

// Failing are options whose every collaborator fails t on first use, as a test's defaults: a writer
// a test opens without arming its fakes reaches no real AWS, and the test says which call came.
func Failing(t testing.TB) awsstore.Options {
	return awsstore.Options{Clients: func(context.Context, string) (awsstore.WriterAPI, awsstore.STSAPI, []aws.CredentialSource, error) {
		t.Errorf("an AWS writer loaded its clients from options the test did not arm (awstest.Failing): no fake arrived")
		return nil, nil, nil, errUnarmed
	}}
}

// errUnarmed is the failure of a collaborator Failing stands in for.
var errUnarmed = errors.New("the test armed no fake for this AWS collaborator")

// SignInOnly leaves t with no AWS source but static keys and no address setting, and one attempt
// per call: each test that calls it sets the source and the address it tests.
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
