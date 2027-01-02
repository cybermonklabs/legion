package policy_test

import (
	"context"
	"errors"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
)

type revisionAliases struct {
	on, fail bool
	calls    int
}

func (a *revisionAliases) ListAliases(_ context.Context, in *kms.ListAliasesInput, _ ...func(*kms.Options)) (*kms.ListAliasesOutput, error) {
	a.calls++
	if a.fail {
		return nil, errors.New("fixture alias read failed")
	}
	if in.Marker == nil {
		return &kms.ListAliasesOutput{Truncated: true, NextMarker: awssdk.String("last")}, nil
	}
	aliases := []kmstypes.AliasListEntry{}
	if a.on {
		aliases = append(aliases, kmstypes.AliasListEntry{AliasName: awssdk.String("alias/policy")})
	}
	return &kms.ListAliasesOutput{Aliases: aliases}, nil
}

func sourceDigest(t *testing.T, loader policy.Loader) string {
	t.Helper()
	set, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	digest, err := policy.RevisionDigestForTest(loader, set)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func testProviderKeyEvidence(t *testing.T) {
	t.Run("aws_alias_retarget_unchanged_tags", func(t *testing.T) {
		t.Parallel()
		one, two := awstest.Secret("KEY", "ada@example.com", policy.TierAgent, "v"), awstest.Secret("OTHER", "ada@example.com", policy.TierAgent, "v")
		one.KmsKeyID, two.KmsKeyID = "alias/policy", "alias/policy"
		local := awstest.NewLocal(one, two)
		aliases := &revisionAliases{on: true}
		loader := policytest.Loader(awsstore.Store{Client: local, KMS: aliases, KeyARN: awstest.KeyARN})
		before := sourceDigest(t, loader)
		if aliases.calls != 2 {
			t.Fatalf("two aliases in one List used %d pages, want two shared pages", aliases.calls)
		}
		aliases.on = false
		after := sourceDigest(t, loader)
		if before == after {
			t.Fatal("alias retarget with unchanged KmsKeyId and tags kept the identity")
		}
		if aliases.calls != 4 {
			t.Fatalf("next List reused another observation's alias answer: calls=%d", aliases.calls)
		}
		if _, err := loader.LoadOne(t.Context(), "KEY"); err != nil {
			t.Fatal(err)
		}
		if aliases.calls != 6 {
			t.Fatalf("Describe did not have its own paginated observation: calls=%d", aliases.calls)
		}
		aliases.fail = true
		if _, err := loader.Load(t.Context()); err == nil {
			t.Fatal("lazy alias error was swallowed")
		}
		one.Tags[policy.TagTier], two.Tags[policy.TagTier] = "invalid", "invalid"
		local.Put(one)
		local.Put(two)
		beforeCalls := aliases.calls
		if _, err := loader.Load(t.Context()); err != nil {
			t.Fatalf("earlier tier refusal ran the lazy key check: %v", err)
		}
		if aliases.calls != beforeCalls {
			t.Fatal("identity requested a key check solely for its digest")
		}
	})
	for _, noVersion := range []bool{false, true} {
		name := "gcp_current_version_key"
		if noVersion {
			name = "gcp_replication_key_without_current_version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const prefix = "projects/000000000000/secrets/policy-"
			const key = "projects/fixture/locations/global/keyRings/policy/cryptoKeys/policy"
			id := prefix + "key"
			entry := gcptest.Stored{Annotations: map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent}, ReplicationKey: key + "-other", VersionKey: key + "-other", NoVersion: noVersion, State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte("v")}
			fake := gcptest.NewFake(map[string]gcptest.Stored{id: entry})
			backend := gcp.New(gcptest.Start(t, fake), key)
			loader := policy.Loader{Store: backend, Configuration: policy.Configuration{Prefix: prefix}}
			before := sourceDigest(t, loader)
			entry.ReplicationKey, entry.VersionKey = key+"-third", key+"-third"
			fake.Mu.Lock()
			fake.Secrets[id] = entry.Secret(id)
			fake.Mu.Unlock()
			after := sourceDigest(t, loader)
			if before == after {
				t.Fatal("different GCP key evidence with the same off-key result kept the identity")
			}
		})
	}
}
