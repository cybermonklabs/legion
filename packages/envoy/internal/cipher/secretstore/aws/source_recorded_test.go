package aws_test

import (
	"context"
	"testing"

	sdkaws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
)

func TestProviderSourcesSurviveLoadAndReread(t *testing.T) {
	const prefix = "example/agent-secrets/"
	const arnPrefix = "arn:aws:secretsmanager:us-east-1:123456789012:secret:"
	rows := []struct {
		slug, name, arn, source, value string
		tags                           map[string]string
	}{
		{
			slug: "deel-api-key", name: "DEEL_API_KEY",
			arn:    arnPrefix + "example/agent-secrets/deel-api-key-5mm3hd",
			source: arnPrefix + "example/agent-secrets/deel-api-key-5mm3hd",
			value:  "deel-value",
			tags:   map[string]string{"owner": "ada@example.com", "tier": "agent"},
		},
		{
			slug: "google-login", name: "GOOGLE_LOGIN",
			arn:    arnPrefix + "example/agent-secrets/google-login-lw5kf6",
			source: "mint:google-login:" + arnPrefix + "example/agent-secrets/google-login-lw5kf6",
			value:  `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`,
			tags:   map[string]string{"owner": "ada@example.com", "tier": "human", "type": "google-login"},
		},
	}
	local := awstest.NewLocal()
	ids, arns := make(map[string]string), make(map[string]string)
	for _, row := range rows {
		id := prefix + row.slug
		local.Put(awstest.LocalSecret{Name: id, KmsKeyID: awstest.KeyARN, Tags: row.tags, Value: row.value})
		ids[row.arn], arns[id] = id, row.arn
	}
	store := aws.Store{Client: suffixedARNs{local, ids, arns}, KMS: local, KeyARN: awstest.KeyARN}
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: prefix}}
	ctx := t.Context()
	list, err := store.List(ctx, prefix, secretstore.ReadOptions{})
	if err != nil || len(list) != len(rows) {
		t.Fatalf("List returned %d secrets, %v; want %d secrets", len(list), err, len(rows))
	}
	sources := make(map[string]string, len(list))
	for _, listing := range list {
		sources[listing.ID] = listing.Source
	}
	set, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, row := range rows {
		id := prefix + row.slug
		if got := sources[id]; got != row.arn {
			t.Errorf("List source of %s = %q, want %q", id, got, row.arn)
		}
		if got, ok := set.Secrets[row.name]; !ok || got.Source != row.source {
			t.Errorf("Load did not serve %s from %q", row.name, row.source)
		}
		described, err := store.Describe(ctx, id, secretstore.ReadOptions{})
		if err != nil || described.Source != row.arn {
			t.Fatalf("Describe source of %s = %q, %v; want %q", id, described.Source, err, row.arn)
		}
		lookup, err := loader.LoadOne(ctx, row.name)
		if err != nil || !lookup.Served || lookup.Secret.Source != row.source {
			t.Errorf("LoadOne did not serve %s from %q: %v", row.name, row.source, err)
		}
		if got, err := store.Read(ctx, described.Source, secretstore.ReadOptions{}); err != nil || got != row.value {
			t.Errorf("Read from Describe source of %s did not return its value: %v", id, err)
		}
	}
}

type suffixedARNs struct {
	*awstest.Local
	ids, arns map[string]string
}

func (s suffixedARNs) ListSecrets(ctx context.Context, in *secretsmanager.ListSecretsInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	out, err := s.Local.ListSecrets(ctx, in, opts...)
	if err == nil {
		for i := range out.SecretList {
			out.SecretList[i].ARN = sdkaws.String(s.arns[sdkaws.ToString(out.SecretList[i].Name)])
		}
	}
	return out, err
}

func (s suffixedARNs) DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	req := *in
	if id, ok := s.ids[sdkaws.ToString(in.SecretId)]; ok {
		req.SecretId = sdkaws.String(id)
	}
	out, err := s.Local.DescribeSecret(ctx, &req, opts...)
	if err == nil {
		out.ARN = sdkaws.String(s.arns[sdkaws.ToString(out.Name)])
	}
	return out, err
}

func (s suffixedARNs) GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	req := *in
	if id, ok := s.ids[sdkaws.ToString(in.SecretId)]; ok {
		req.SecretId = sdkaws.String(id)
	}
	return s.Local.GetSecretValue(ctx, &req, opts...)
}
