package aws_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	awsstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
)

type stubSMAPI struct {
	*awstest.Local
	out *secretsmanager.GetSecretValueOutput
	err error
}

func (s stubSMAPI) GetSecretValue(_ context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return s.out, s.err
}

type stagedSecrets struct {
	*awstest.Local
	stages map[string][]string
}

func (s stagedSecrets) ListSecrets(context.Context, *secretsmanager.ListSecretsInput, ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	return &secretsmanager.ListSecretsOutput{SecretList: []types.SecretListEntry{{Name: aws.String("dev/key"), ARN: aws.String(awstest.ARN("dev/key")), SecretVersionsToStages: s.stages}}}, nil
}

func (s stagedSecrets) DescribeSecret(context.Context, *secretsmanager.DescribeSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	return &secretsmanager.DescribeSecretOutput{Name: aws.String("dev/key"), ARN: aws.String(awstest.ARN("dev/key")), VersionIdsToStages: s.stages}, nil
}

func TestAWSListingNamesTheVersionGetSecretValueReads(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		stages map[string][]string
		want   string
	}{
		{map[string][]string{"v-old": {"AWSPREVIOUS"}, "v-new": {"AWSPENDING", "AWSCURRENT"}}, "v-new"},
		{map[string][]string{"v-pending": {"AWSPENDING"}}, ""},
		{nil, ""},
	} {
		store := awsstore.Store{Client: stagedSecrets{Local: awstest.NewLocal(), stages: tc.stages}}
		listed, err := store.List(ctx, "dev/", secretstore.ReadOptions{})
		if err != nil || len(listed) != 1 || listed[0].Version != tc.want {
			t.Fatalf("List over stages %v = %+v, %v; want one listing of version %q", tc.stages, listed, err, tc.want)
		}
		if described, err := store.Describe(ctx, "dev/key", secretstore.ReadOptions{}); err != nil || described.Version != tc.want {
			t.Fatalf("Describe over stages %v = %+v, %v; want version %q", tc.stages, described, err, tc.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAWSListingIsUnfilledOnlyForATaggedSecretWithNoVersion(t *testing.T) {
	ctx := context.Background()
	tagged := awstest.LocalSecret{Name: "dev/tagged-empty", Tags: map[string]string{secretstore.CreateLabel: "0123456789abcdef0123456789abcdef"}}
	untagged := awstest.LocalSecret{Name: "dev/untagged-empty", Tags: map[string]string{}}
	filled := awstest.LocalSecret{Name: "dev/tagged-filled", Tags: map[string]string{secretstore.CreateLabel: "0123456789abcdef0123456789abcdef"}, Value: "v1"}
	store := awsstore.Store{Client: awstest.NewLocal(tagged, untagged, filled)}
	listed, err := store.List(ctx, "dev/", secretstore.ReadOptions{})
	if err != nil || len(listed) != 3 {
		t.Fatalf("List = %+v, %v; want three listings", listed, err)
	}
	for _, ls := range listed {
		described, err := store.Describe(ctx, ls.ID, secretstore.ReadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := ls.ID == "dev/tagged-empty"
		if ls.Unfilled != want || described.Unfilled != want {
			t.Errorf("%s: listed Unfilled %t, described %t; want %t", ls.ID, ls.Unfilled, described.Unfilled, want)
		}
	}
}

func TestAWSReadReturnsErrNotFoundOnResourceNotFoundException(t *testing.T) {
	r := awsstore.Store{Client: stubSMAPI{err: &types.ResourceNotFoundException{}}}
	_, err := r.Read(context.Background(), "arn:aws:secretsmanager:us-east-1:1:secret:missing", secretstore.ReadOptions{})
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestAWSReadReturnsErrNotFoundForASecretScheduledForDeletion(t *testing.T) {
	scheduled := &types.InvalidRequestException{Message: aws.String("You can't perform this operation on the secret because it was marked for deletion.")}
	if _, err := (awsstore.Store{Client: stubSMAPI{err: scheduled}}).Read(context.Background(), "arn:aws:secretsmanager:us-east-1:1:secret:deleting", secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("Read(InvalidRequestException) = %v, want ErrNotFound", err)
	}
	deleting := awstest.LocalSecret{Name: "dev/agent-secrets/deleting", Value: "v", DeletedAt: new(time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC))}
	if v, err := (awsstore.Store{Client: awstest.NewLocal(deleting)}).Read(context.Background(), deleting.Name, secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) || v != "" {
		t.Fatalf("Read(a Local secret scheduled for deletion) = %q, %v; want ErrNotFound and no value", v, err)
	}
}

func TestEarliestPurgeIsTheOnePlaceDeletedDateIsRead(t *testing.T) {
	live := awstest.LocalSecret{Name: "dev/agent-secrets/live", Value: "v"}
	deleting := awstest.LocalSecret{Name: "dev/agent-secrets/deleting", Value: "v", DeletedAt: new(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))}
	store := awsstore.Store{Client: awstest.NewLocal(live, deleting)}
	if ls, err := store.Describe(context.Background(), live.Name, secretstore.ReadOptions{}); err != nil || !ls.EarliestPurge.IsZero() {
		t.Fatalf("Describe(live) EarliestPurge = %v, %v; want none: the secret is not scheduled for deletion", ls.EarliestPurge, err)
	}
	ls, err := store.Describe(context.Background(), deleting.Name, secretstore.ReadOptions{IncludeDeleted: true})
	if err != nil || !ls.EarliestPurge.Equal(time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("Describe(deleting) EarliestPurge = %v, %v; want the delete's time plus 7 days", ls.EarliestPurge, err)
	}
}

func TestAWSReadOfAValueThatIsNotTextIsErrValueNotText(t *testing.T) {
	for name, out := range map[string]*secretsmanager.GetSecretValueOutput{
		"binary": {SecretBinary: []byte{0xff, 0x00}},
		"empty":  {SecretString: aws.String("")},
	} {
		_, err := (awsstore.Store{Client: stubSMAPI{out: out}}).Read(context.Background(), "arn:aws:secretsmanager:us-east-1:1:secret:"+name, secretstore.ReadOptions{})
		if !errors.Is(err, secretstore.ErrValueNotText) || errors.Is(err, secretstore.ErrNotFound) || strings.Contains(err.Error(), "\xff") {
			t.Fatalf("Read(a %s value) = %v; want ErrValueNotText, never quoting the bytes", name, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAWSReadWrapsGenericErrorInsteadOfMappingToErrNotFound(t *testing.T) {
	boom := errors.New("boom")
	r := awsstore.Store{Client: stubSMAPI{err: boom}}
	source := "arn:aws:secretsmanager:us-east-1:1:secret:present"
	_, err := r.Read(context.Background(), source, secretstore.ReadOptions{})
	if errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("a generic error must not be mapped to ErrNotFound, got %v", err)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("expected the generic error to be wrapped, got %v", err)
	}
	if !strings.Contains(err.Error(), source) {
		t.Fatalf("expected the error to name the source %q, got %q", source, err.Error())
	}
	if strings.Contains(err.Error(), "shh") {
		t.Fatalf("error message must not contain a secret value, got %q", strings.ReplaceAll(err.Error(), "shh", "[REDACTED]"))
	}
}
