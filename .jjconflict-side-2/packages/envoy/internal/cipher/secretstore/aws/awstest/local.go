package awstest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

type Local struct {
	mu      sync.Mutex
	secrets map[string]LocalSecret
	aliases map[string][]string
	version map[string]uint64
	serial  uint64
	now     func() time.Time
}

type LocalSecret struct {
	Name      string
	KmsKeyID  string
	Tags      map[string]string
	Value     string
	DeletedAt *time.Time
	CreatedAt *time.Time
}

func ARN(name string) string {
	return "arn:aws:secretsmanager:local:000000000000:secret:" + name
}

const KeyARN = "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"

const currentStage = "AWSCURRENT"

func NewLocal(secrets ...LocalSecret) *Local {
	l := &Local{
		secrets: map[string]LocalSecret{},
		aliases: map[string][]string{},
		version: map[string]uint64{},
		now:     func() time.Time { return time.Now().UTC() },
	}
	for _, s := range secrets {
		l.hold(s)
	}
	return l
}

func (l *Local) hold(s LocalSecret) {
	l.number(l.secrets[s.Name], s)
	l.secrets[s.Name] = s
}

func (l *Local) number(held, next LocalSecret) {
	if _, numbered := l.version[next.Name]; !numbered || held.Value != next.Value {
		l.serial++
		l.version[next.Name] = l.serial
	}
}

func (l *Local) versionID(name string) string {
	return "local-" + strconv.FormatUint(l.version[name], 10)
}

func (l *Local) Put(secret LocalSecret) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hold(secret)
}

func (l *Local) Delete(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.secrets, name)
	delete(l.version, name)
}

func (l *Local) Alias(keyARN, alias string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.aliases[keyARN] = append(l.aliases[keyARN], alias)
}

func (l *Local) ListSecrets(_ context.Context, in *secretsmanager.ListSecretsInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := &secretsmanager.ListSecretsOutput{}
	for _, s := range l.secrets {
		if (s.DeletedAt != nil && !aws.ToBool(in.IncludePlannedDeletion)) || !matchesNameFilters(s.Name, in.Filters) {
			continue
		}
		out.SecretList = append(out.SecretList, types.SecretListEntry{
			Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name)), KmsKeyId: s.kmsKeyID(),
			Tags: s.awsTags(), SecretVersionsToStages: l.versionsToStages(s), DeletedDate: s.DeletedAt, CreatedDate: s.CreatedAt,
		})
	}
	return out, nil
}

func (l *Local) DescribeSecret(_ context.Context, in *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.held(in.SecretId)
	if err != nil {
		return nil, err
	}
	return &secretsmanager.DescribeSecretOutput{
		Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name)), KmsKeyId: s.kmsKeyID(),
		Tags: s.awsTags(), VersionIdsToStages: l.versionsToStages(s), DeletedDate: s.DeletedAt, CreatedDate: s.CreatedAt,
	}, nil
}

func (l *Local) held(id *string) (LocalSecret, error) {
	s, ok := l.secrets[strings.TrimPrefix(aws.ToString(id), ARN(""))]
	if !ok {
		return LocalSecret{}, &types.ResourceNotFoundException{Message: aws.String("Secrets Manager can't find the specified secret.")}
	}
	return s, nil
}

func (l *Local) changeable(id *string) (LocalSecret, error) {
	s, err := l.held(id)
	if err != nil {
		return LocalSecret{}, err
	}
	if s.DeletedAt != nil {
		return LocalSecret{}, &types.InvalidRequestException{Message: aws.String("You can't perform this operation on the secret because it was marked for deletion.")}
	}
	return s, nil
}

func (s LocalSecret) kmsKeyID() *string {
	if s.KmsKeyID == "" {
		return nil
	}
	return aws.String(s.KmsKeyID)
}

func (s LocalSecret) awsTags() []types.Tag {
	list := make([]types.Tag, 0, len(s.Tags))
	for _, key := range slices.Sorted(maps.Keys(s.Tags)) {
		list = append(list, types.Tag{Key: aws.String(key), Value: aws.String(s.Tags[key])})
	}
	return list
}

func (l *Local) versionsToStages(s LocalSecret) map[string][]string {
	if s.Value == "" {
		return nil
	}
	return map[string][]string{l.versionID(s.Name): {currentStage}}
}

func matchesNameFilters(name string, filters []types.Filter) bool {
	for _, f := range filters {
		if f.Key != types.FilterNameStringTypeName {
			continue
		}
		matched := false
		for _, v := range f.Values {
			matched = matched || strings.HasPrefix(name, v)
		}
		if !matched {
			return false
		}
	}
	return true
}

func (l *Local) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.changeable(in.SecretId)
	if err != nil {
		return nil, err
	}
	if s.Value == "" {
		return nil, &types.ResourceNotFoundException{Message: aws.String("Secrets Manager can't find the specified secret value for staging label: AWSCURRENT")}
	}
	return &secretsmanager.GetSecretValueOutput{Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name)), SecretString: aws.String(s.Value)}, nil
}

func (l *Local) CreateSecret(_ context.Context, in *secretsmanager.CreateSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	name := aws.ToString(in.Name)
	switch {
	case name == "":
		return nil, refuse("CreateSecret names no secret")
	case in.SecretString != nil && *in.SecretString == "":
		return nil, refuse("an empty SecretString is no value Local can hold; leave it out to create a secret with no value")
	case in.SecretBinary != nil || in.ClientRequestToken != nil || in.Description != nil || len(in.AddReplicaRegions) > 0 || in.Type != nil:
		return nil, refuse("CreateSecret holds a name, a key, tags and a string value only, in one version Local names itself")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if s, ok := l.secrets[name]; ok {
		if s.DeletedAt != nil {
			return nil, &types.InvalidRequestException{Message: aws.String("You can't create this secret because a secret with this name is already scheduled for deletion.")}
		}
		return nil, &types.ResourceExistsException{Message: aws.String("The operation failed because the secret " + name + " already exists.")}
	}
	s := LocalSecret{Name: name, KmsKeyID: aws.ToString(in.KmsKeyId), Tags: withTags(nil, in.Tags), Value: aws.ToString(in.SecretString)}
	l.hold(s)
	out := &secretsmanager.CreateSecretOutput{Name: aws.String(name), ARN: aws.String(ARN(name))}
	if s.Value != "" {
		out.VersionId = aws.String(l.versionID(name))
	}
	return out, nil
}

func (l *Local) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	if aws.ToString(in.SecretString) == "" || in.SecretBinary != nil || in.ClientRequestToken != nil || in.RotationToken != nil {
		return nil, refuse("PutSecretValue takes a non-empty SecretString only, into one version Local names itself")
	}
	for _, stage := range in.VersionStages {
		if stage != "AWSCURRENT" {
			return nil, refuse("a secret's one version is labelled AWSCURRENT, not " + stage)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.changeable(in.SecretId)
	if err != nil {
		return nil, err
	}
	s.Value = *in.SecretString
	l.hold(s)
	return &secretsmanager.PutSecretValueOutput{
		Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name)), VersionId: aws.String(l.versionID(s.Name)), VersionStages: []string{currentStage},
	}, nil
}

func (l *Local) TagResource(_ context.Context, in *secretsmanager.TagResourceInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.changeable(in.SecretId)
	if err != nil {
		return nil, err
	}
	s.Tags = withTags(s.Tags, in.Tags)
	l.secrets[s.Name] = s
	return &secretsmanager.TagResourceOutput{}, nil
}

func (l *Local) UntagResource(_ context.Context, in *secretsmanager.UntagResourceInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.UntagResourceOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	secret, err := l.changeable(in.SecretId)
	if err != nil {
		return nil, err
	}
	tags := maps.Clone(secret.Tags)
	for _, key := range in.TagKeys {
		delete(tags, key)
	}
	secret.Tags = tags
	l.secrets[secret.Name] = secret
	return &secretsmanager.UntagResourceOutput{}, nil
}

func withTags(held map[string]string, tags []types.Tag) map[string]string {
	merged := make(map[string]string, len(held)+len(tags))
	maps.Copy(merged, held)
	for _, t := range tags {
		merged[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return merged
}

func (l *Local) DeleteSecret(_ context.Context, in *secretsmanager.DeleteSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	if aws.ToBool(in.ForceDeleteWithoutRecovery) {
		return nil, refuse("DeleteSecret schedules a deletion with a recovery window; ForceDeleteWithoutRecovery is not modelled")
	}
	days := int64(30)
	if in.RecoveryWindowInDays != nil {
		days = *in.RecoveryWindowInDays
		if days < 7 || days > 30 {
			return nil, &types.InvalidParameterException{Message: aws.String("The RecoveryWindowInDays value must be between 7 and 30 days (inclusive).")}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.changeable(in.SecretId)
	if err != nil {
		return nil, err
	}
	deletedAt := l.now()
	s.DeletedAt = &deletedAt
	l.secrets[s.Name] = s
	return &secretsmanager.DeleteSecretOutput{
		Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name)), DeletionDate: aws.Time(deletedAt.Add(time.Duration(days) * 24 * time.Hour)),
	}, nil
}

func (l *Local) RestoreSecret(_ context.Context, in *secretsmanager.RestoreSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.held(in.SecretId)
	if err != nil {
		return nil, err
	}
	s.DeletedAt = nil
	l.secrets[s.Name] = s
	return &secretsmanager.RestoreSecretOutput{Name: aws.String(s.Name), ARN: aws.String(ARN(s.Name))}, nil
}

func refuse(why string) error {
	return errors.New("awstest.Local: " + why)
}

func (l *Local) ListAliases(_ context.Context, in *kms.ListAliasesInput, _ ...func(*kms.Options)) (*kms.ListAliasesOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	keyARN := aws.ToString(in.KeyId)
	out := &kms.ListAliasesOutput{}
	for _, alias := range l.aliases[keyARN] {
		aliasARN := keyARN[:strings.LastIndex(keyARN, ":")+1] + alias
		out.Aliases = append(out.Aliases, kmstypes.AliasListEntry{AliasName: aws.String(alias), AliasArn: aws.String(aliasARN)})
	}
	return out, nil
}
