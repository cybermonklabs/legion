package main

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
)

type binaryValue struct{ *awstest.Local }

func (b binaryValue) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return &secretsmanager.GetSecretValueOutput{SecretBinary: []byte{0xff}}, nil
}

func TestStoreReadFailuresExitOne(t *testing.T) {
	tags := map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent}
	startGCP := func(t *testing.T) (*gcptest.FakeSecretManager, *testStores) {
		t.Helper()
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
		settings := gcpTestSettings()
		startSecretBrokerWith(t, settings, gcpServedBy(fake, settings))
		return fake, stores
	}
	for _, c := range []struct {
		name string
		run  func(t *testing.T) (stderr string, code int)
	}{
		{
			name: "gcp: a list whose read of one secret's version fails",
			run: func(t *testing.T) (string, int) {
				fake, stores := startGCP(t)
				gcpTypeStore{fake: fake}.put(t, "HELD_KEY", tags, "v1")
				fake.Mu.Lock()
				fake.RefuseMethods = map[string]codes.Code{"GetSecretVersion": codes.PermissionDenied}
				fake.Mu.Unlock()
				_, stderr, code := runSecretOn(t, stores, "list")
				return stderr, code
			},
		},
		{
			name: "aws: a retag whose value read finds no text",
			run: func(t *testing.T) (string, int) {
				local := awstest.NewLocal(awstest.Secret("HELD_KEY", "ada@example.com", policy.TierAgent, "v1"))
				startSecretBroker(t, servedBy(local))
				stores := newTestStores(t)
				awstest.Use(t, &stores.aws, binaryValue{local}, testAccount, adaSignIn)
				_, stderr, code := runSecretOn(t, stores, "retag", "HELD_KEY", "--type", policy.TypeGoogleLogin)
				return stderr, code
			},
		},
		{
			name: "gcp: a retag whose value read finds no UTF-8",
			run: func(t *testing.T) (string, int) {
				fake, stores := startGCP(t)
				gcpTypeStore{fake: fake}.put(t, "HELD_KEY", tags, "\xff\xfe")
				_, stderr, code := runSecretOn(t, stores, "retag", "HELD_KEY", "--type", policy.TypeGoogleLogin)
				return stderr, code
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if stderr, code := c.run(t); code != 1 {
				t.Fatalf("exit %d, stderr %q; want exit 1", code, stderr)
			}
		})
	}
}
