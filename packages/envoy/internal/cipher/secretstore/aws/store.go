package aws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const Name = "aws-secrets-manager"

var awsKeyARNPattern = regexp.MustCompile(`^arn:aws[a-z-]*:kms:[a-z0-9-]+:[0-9]{12}:key/[A-Za-z0-9-]+$`)

func ValidKeyARN(arn string) bool {
	return awsKeyARNPattern.MatchString(arn)
}

func KeyARNParts(arn string) (region, account string) {
	parts := strings.Split(arn, ":")
	return parts[3], parts[4]
}

const currentStage = "AWSCURRENT"

func HasCurrentVersion(versionsToStages map[string][]string) bool {
	return currentVersion(versionsToStages) != ""
}

func currentVersion(versionsToStages map[string][]string) string {
	for id, stages := range versionsToStages {
		if slices.Contains(stages, currentStage) {
			return id
		}
	}
	return ""
}

type SecretsManagerAPI interface {
	secretsmanager.ListSecretsAPIClient
	DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

type KMSAPI interface {
	kms.ListAliasesAPIClient
}

type Store struct {
	Client SecretsManagerAPI
	KMS    KMSAPI
	KeyARN string
	Words  secretstore.Words
}

func (a Store) words() secretstore.Words {
	if a.Words == nil {
		return secretstore.BrokerWords{}
	}
	return a.Words
}

const awsListLag = 5 * time.Minute

func (Store) ListLag() time.Duration { return awsListLag }

const maxSecretNameLength = 512

func (a Store) ValidName(id string) error {
	if len(id) > maxSecretNameLength {
		return fmt.Errorf("under the prefix it makes a %d-character secret name, past Secrets Manager's %d-character limit", len(id), maxSecretNameLength)
	}
	return nil
}

func (a Store) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	var listings []secretstore.Listing
	keys := a.keys()
	in := &secretsmanager.ListSecretsInput{
		Filters: []types.Filter{{Key: types.FilterNameStringTypeName, Values: []string{prefix}}},
	}
	if opts.IncludeDeleted {
		in.IncludePlannedDeletion = aws.Bool(true)
	}
	pages := secretsmanager.NewListSecretsPaginator(a.Client, in)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.words().Failed("list secrets under "+prefix, err)
		}
		for _, e := range page.SecretList {
			if !strings.HasPrefix(aws.ToString(e.Name), prefix) {
				continue
			}
			listings = append(listings, a.listing(awsSecret{
				name: e.Name, arn: e.ARN, kmsKeyID: e.KmsKeyId, tags: e.Tags, versions: e.SecretVersionsToStages,
				created: e.CreatedDate, lastChanged: e.LastChangedDate, deleted: e.DeletedDate,
			}, keys, opts))
		}
	}
	return listings, nil
}

func (a Store) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	out, err := a.Client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(id)})
	var notFound *types.ResourceNotFoundException
	switch {
	case errors.As(err, &notFound):
		return secretstore.Listing{}, a.words().Missing(err)
	case err != nil:
		return secretstore.Listing{}, a.words().Failed("describe "+id, err)
	case out.DeletedDate != nil && !opts.IncludeDeleted:
		return secretstore.Listing{}, secretstore.ErrNotFound
	}
	return a.listing(awsSecret{
		name: out.Name, arn: out.ARN, kmsKeyID: out.KmsKeyId, tags: out.Tags, versions: out.VersionIdsToStages,
		created: out.CreatedDate, lastChanged: out.LastChangedDate, deleted: out.DeletedDate,
	}, a.keys(), opts), nil
}

type awsSecret struct {
	name, arn, kmsKeyID           *string
	tags                          []types.Tag
	versions                      map[string][]string
	created, lastChanged, deleted *time.Time
}

func (a Store) listing(s awsSecret, keys *keyIdentifiers, opts secretstore.ReadOptions) secretstore.Listing {
	version := currentVersion(s.versions)
	tags := TagMap(s.tags)
	keyID := aws.ToString(s.kmsKeyID)
	ls := secretstore.Listing{
		ID: aws.ToString(s.name), Source: aws.ToString(s.arn), Tags: tags,
		KeyReference: keyID, OnKey: a.onKey(keyID, keys), HasCurrentValue: version != "", Version: version,
		Created: aws.ToTime(s.created), Unfilled: unfilled(tags, s.versions),
		LastChanged: aws.ToTime(s.lastChanged), Deleted: aws.ToTime(s.deleted),
	}
	if s.deleted != nil {
		ls.EarliestPurge = s.deleted.AddDate(0, 0, minRecoveryWindowDays)
		ls.PurgeWindow = fmt.Sprintf("Secrets Manager's %d-day minimum recovery window", minRecoveryWindowDays)
	}
	if opts.Versions {
		ls.Versions = maps.Clone(s.versions)
		if ls.Versions == nil {
			ls.Versions = map[string][]string{}
		}
	}
	return ls
}

const minRecoveryWindowDays = 7

func unfilled(tags map[string]string, versions map[string][]string) bool {
	_, labelled := tags[secretstore.CreateLabel]
	return labelled && len(versions) == 0
}

func TagMap(tags []types.Tag) map[string]string {
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		m[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return m
}

func TagList(tags map[string]string) []types.Tag {
	list := make([]types.Tag, 0, len(tags))
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, types.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return list
}

type keyIdentifiers struct {
	arn, id string
	aliases map[string]bool
}

func (a Store) keys() *keyIdentifiers {
	return &keyIdentifiers{arn: a.KeyARN, id: a.KeyARN[strings.LastIndex(a.KeyARN, "/")+1:]}
}

func (a Store) onKey(kmsKeyID string, keys *keyIdentifiers) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		switch {
		case kmsKeyID == "":
			return false, nil
		case kmsKeyID == keys.arn || kmsKeyID == keys.id:
			return true, nil
		case !strings.HasPrefix(kmsKeyID, "alias/") && !strings.Contains(kmsKeyID, ":alias/"):
			return false, nil
		}
		if keys.aliases == nil {
			aliases := map[string]bool{}
			pages := kms.NewListAliasesPaginator(a.KMS, &kms.ListAliasesInput{KeyId: aws.String(keys.arn)})
			for pages.HasMorePages() {
				page, err := pages.NextPage(ctx)
				if err != nil {
					return false, fmt.Errorf("list the aliases of %s: %w", keys.arn, err)
				}
				for _, al := range page.Aliases {
					aliases[aws.ToString(al.AliasName)] = true
					aliases[aws.ToString(al.AliasArn)] = true
				}
			}
			keys.aliases = aliases
		}
		return keys.aliases[kmsKeyID], nil
	}
}

func (a Store) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	out, err := a.Client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(source)})
	var notFound *types.ResourceNotFoundException
	var deleting *types.InvalidRequestException
	if errors.As(err, &notFound) || errors.As(err, &deleting) {
		return "", a.words().Missing(err)
	}
	if err != nil {
		return "", a.words().Failed("secrets manager "+source, err)
	}
	if out.SecretString == nil || *out.SecretString == "" {
		return "", a.words().NotText("secrets manager "+source, "a non-empty string")
	}
	return *out.SecretString, nil
}
