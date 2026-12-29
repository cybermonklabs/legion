package aws_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	sdkaws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
)

type bodyRecorder struct {
	mu       sync.Mutex
	writeTos []bool
}

func (r *bodyRecorder) Do(request *http.Request) (*http.Response, error) {
	if request.Body != nil && request.Body != http.NoBody {
		_, writeTo := request.Body.(io.WriterTo)
		r.mu.Lock()
		r.writeTos = append(r.writeTos, writeTo)
		r.mu.Unlock()
		_, _ = io.Copy(io.Discard, request.Body)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-amz-json-1.1"}},
		Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
}

// If this test fails because it is brittle, delete it.
func TestTheStoresClientsSendEachBodyThroughAWSBody(t *testing.T) {
	recorder := &bodyRecorder{}
	store := awsstore.StoreOn(sdkaws.Config{
		Region:     "us-east-1",
		HTTPClient: recorder,
		Credentials: sdkaws.CredentialsProviderFunc(func(context.Context) (sdkaws.Credentials, error) {
			return sdkaws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret"}, nil
		}),
	}, awstest.KeyARN)
	ctx := context.Background()
	if _, err := store.Client.(*secretsmanager.Client).ListSecrets(ctx, &secretsmanager.ListSecretsInput{}); err != nil {
		t.Fatalf("ListSecrets: %v", err)
	}
	if _, err := store.KMS.(*kms.Client).ListAliases(ctx, &kms.ListAliasesInput{}); err != nil {
		t.Fatalf("ListAliases: %v", err)
	}
	if len(recorder.writeTos) != 2 {
		t.Fatalf("the stand-in saw %d request bodies, want one for each of the two calls", len(recorder.writeTos))
	}
	for i, call := range []string{"Secrets Manager's ListSecrets", "KMS's ListAliases"} {
		if recorder.writeTos[i] {
			t.Errorf("%s sent a body with a WriteTo of its own; want awsbody.Client's plain io.ReadCloser", call)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWritersClientsSendEachBodyThroughAWSBody(t *testing.T) {
	recorder := &bodyRecorder{}
	writer, caller := awsstore.WriterClientsOn(sdkaws.Config{
		Region:     "us-east-1",
		HTTPClient: recorder,
		Credentials: sdkaws.CredentialsProviderFunc(func(context.Context) (sdkaws.Credentials, error) {
			return sdkaws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret"}, nil
		}),
	})
	ctx := context.Background()
	if _, err := writer.ListSecrets(ctx, &secretsmanager.ListSecretsInput{}); err != nil {
		t.Fatalf("ListSecrets: %v", err)
	}
	_, _ = caller.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if len(recorder.writeTos) != 2 {
		t.Fatalf("the stand-in saw %d request bodies, want one for each of the two calls", len(recorder.writeTos))
	}
	for i, call := range []string{"Secrets Manager's ListSecrets", "STS's GetCallerIdentity"} {
		if recorder.writeTos[i] {
			t.Errorf("%s sent a body with a WriteTo of its own; want awsbody.Client's plain io.ReadCloser", call)
		}
	}
}
