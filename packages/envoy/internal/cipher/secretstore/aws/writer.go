package aws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

type WriterAPI interface {
	secretsmanager.ListSecretsAPIClient
	DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
	CreateSecret(ctx context.Context, in *secretsmanager.CreateSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error)
	PutSecretValue(ctx context.Context, in *secretsmanager.PutSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
	TagResource(ctx context.Context, in *secretsmanager.TagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error)
	UntagResource(ctx context.Context, in *secretsmanager.UntagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.UntagResourceOutput, error)
	DeleteSecret(ctx context.Context, in *secretsmanager.DeleteSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error)
	RestoreSecret(ctx context.Context, in *secretsmanager.RestoreSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error)
}

var (
	_ WriterAPI = (*secretsmanager.Client)(nil)
	_ STSAPI    = (*sts.Client)(nil)
)

type writerSettings struct {
	SecretsPrefix, KMSKeyARN, AWSAccountID, AWSRegion string
	answer                                            func(string) string
}

func settingsOf(s secretstore.Settings) writerSettings {
	return writerSettings{
		SecretsPrefix: s.Prefix, KMSKeyARN: s.Fields["kms_key_arn"], AWSAccountID: s.Fields["aws_account_id"],
		AWSRegion: s.Fields["aws_region"], answer: s.Print,
	}
}

func (s writerSettings) words(text string) string { return s.answer(text) }

func checkSettingsKeyARN(settings writerSettings) error {
	if !ValidKeyARN(settings.KMSKeyARN) {
		return fmt.Errorf("the broker's settings name an invalid KMS key ARN %s (expected arn:aws:kms:<region>:<account>:key/<key id>)", settings.words(strconv.Quote(settings.KMSKeyARN)))
	}
	region, account := KeyARNParts(settings.KMSKeyARN)
	if settings.AWSAccountID != account {
		return fmt.Errorf("the broker's settings name account %s, but its KMS key ARN %s is in account %s: the broker's settings are inconsistent", settings.words(settings.AWSAccountID), settings.words(settings.KMSKeyARN), settings.words(account))
	}
	if settings.AWSRegion != region {
		return fmt.Errorf("the broker's settings name region %s, but its KMS key ARN %s is in region %s: the broker's settings are inconsistent", settings.words(settings.AWSRegion), settings.words(settings.KMSKeyARN), settings.words(region))
	}
	return nil
}

func isAccessDenied(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "AccessDeniedException"
}

type writer struct {
	Store
	settings writerSettings
	sm       WriterAPI
	st       STSAPI
	source   awsSource
	arn      string
	deadline secretstore.CallDeadline
}

func newWriter(settings writerSettings, sm WriterAPI, st STSAPI, sources []aws.CredentialSource, deadline secretstore.CallDeadline) *writer {
	worded := awsStore{sm}
	return &writer{
		Store:    Store{Client: worded, KeyARN: settings.KMSKeyARN, Words: secretstore.ClientWords{}},
		settings: settings, sm: worded, st: st, source: awsSourceOf(sources), deadline: deadline,
	}
}

func (b *writer) agentSecrets(words ...string) string {
	return shellword.Command(b.RerunPrefix(), words...)
}

func (b *writer) displayName(id string) string {
	return policy.DisplayName(b.settings.SecretsPrefix, id)
}

func (b *writer) PrepareCreate(id string, tags map[string]string) secretstore.Create {
	return &newSecret{b: b, id: id, tags: tags}
}

type newSecret struct {
	b     *writer
	id    string
	tags  map[string]string
	begun atomic.Bool
}

func (*newSecret) Begin(context.Context) (secretstore.DiscardOutcome, error) {
	return secretstore.MadeNothing, nil
}

func (n *newSecret) Store(ctx context.Context, value string) error {
	n.begun.Store(true)
	ctx, cancel := n.b.deadline.Bound(ctx)
	defer cancel()
	var attempts awsAttempts
	_, err := n.b.sm.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
		Name:         aws.String(n.id),
		KmsKeyId:     aws.String(n.b.settings.KMSKeyARN),
		SecretString: aws.String(value),
		Tags:         TagList(n.tags),
	}, attempts.record)
	switch {
	case err == nil:
		return nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w; Secrets Manager did not answer within %s, so %s", err, n.b.deadline, n.Unsettled())
	case attempts.definiteRefusal(err):
		return fmt.Errorf("%w; Secrets Manager refused the create before acting on it, so nothing was stored", err)
	}
	return fmt.Errorf("%w; Secrets Manager's answer leaves open whether it made the secret, so %s", err, n.Unsettled())
}

type awsAttempts struct {
	mu   sync.Mutex
	errs []error
}

func (a *awsAttempts) record(o *secretsmanager.Options) {
	o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
		return stack.Finalize.Insert(middleware.FinalizeMiddlewareFunc("agentSecretsAttempts", func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			out, md, err := next.HandleFinalize(ctx, in)
			a.mu.Lock()
			a.errs = append(a.errs, err)
			a.mu.Unlock()
			return out, md, err
		}), "Retry", middleware.After)
	})
}

func (a *awsAttempts) definiteRefusal(err error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.errs) == 0 {
		return awsDefiniteRefusal(err)
	}
	return !slices.ContainsFunc(a.errs, func(e error) bool { return !awsDefiniteRefusal(e) })
}

var awsDefiniteRefusals = []string{
	"AccessDeniedException", "ResourceExistsException", "InvalidRequestException", "InvalidParameterException",
	"LimitExceededException", "MalformedPolicyDocumentException", "PreconditionNotMetException",
	"ResourceNotFoundException", "EncryptionFailure", "DecryptionFailure", "ValidationException",
	"UnrecognizedClientException", "InvalidClientTokenId", "ExpiredTokenException", "IncompleteSignature",
	"InvalidSignatureException", "MissingAuthenticationToken", "NotAuthorized", "RequestExpired", "OptInRequired",
}

func awsDefiniteRefusal(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && slices.Contains(awsDefiniteRefusals, apiErr.ErrorCode())
}

func (*newSecret) Discard(context.Context) (secretstore.DiscardOutcome, error) {
	return secretstore.MadeNothing, nil
}

func (*newSecret) MadeBeforeValue() bool { return false }

func (n *newSecret) Unsettled() string {
	if !n.begun.Load() {
		return "nothing stays in the store, since Secrets Manager makes a secret only with its value"
	}
	name := n.b.displayName(n.id)
	return fmt.Sprintf("the store may hold %s, made with its value, or no %s at all: `%s` says which, and no empty secret stays to clear, since Secrets Manager makes a secret only with its value", name, name, n.b.agentSecrets("secret", "show", name))
}

func (b *writer) Set(ctx context.Context, id, value string) error {
	var attempts awsAttempts
	_, err := b.sm.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(id), SecretString: aws.String(value),
	}, attempts.record)
	return awsOutcome(err, &attempts)
}

func (b *writer) CurrentTags(ctx context.Context, id string) (secretstore.HeldTags, error) {
	held, err := b.sm.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(id)})
	if err != nil {
		return secretstore.HeldTags{}, err
	}
	return secretstore.HeldTags{Tags: TagMap(held.Tags), Source: aws.ToString(held.ARN)}, nil
}

func (b *writer) ValueReadPermission() string {
	return "secretsmanager:GetSecretValue on the secret and kms:Decrypt on its key"
}

func (b *writer) TagReadPermission() string {
	return "secretsmanager:DescribeSecret on the secret"
}

const (
	awsTagValueMax         = 256
	awsTagValuePunctuation = "_.:/=+-@"
)

func (*writer) CheckTagValues(tags map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		value := tags[key]
		if n := utf8.RuneCountInString(value); n > awsTagValueMax {
			return fmt.Errorf("the %s tag is %d characters, and AWS Secrets Manager holds at most %d in a tag value: shorten it", key, n, awsTagValueMax)
		}
		for i, r := range value {
			if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Z, r) || strings.ContainsRune(awsTagValuePunctuation, r) {
				continue
			}
			return fmt.Errorf("the %s tag holds %q at character %d, and AWS Secrets Manager takes in a tag value only Unicode letters, digits, spaces and %s: write it without that character", key, string(r), utf8.RuneCountInString(value[:i])+1, strings.Join(strings.Split(awsTagValuePunctuation, ""), " "))
		}
	}
	return nil
}

func (b *writer) SetTags(ctx context.Context, id string, _ secretstore.HeldTags, tags map[string]string, check secretstore.TagCheck) error {
	if err := b.tag(ctx, id, tags); err != nil {
		return err
	}
	return b.readBack(ctx, id, check)
}

func (b *writer) RemoveTags(ctx context.Context, id string, _ secretstore.HeldTags, keys []string, check secretstore.TagCheck) error {
	if err := b.untag(ctx, id, keys); err != nil {
		return err
	}
	return b.readBack(ctx, id, check)
}

func (b *writer) tag(ctx context.Context, id string, tags map[string]string) error {
	var attempts awsAttempts
	_, err := b.sm.TagResource(ctx, &secretsmanager.TagResourceInput{
		SecretId: aws.String(id),
		Tags:     TagList(tags),
	}, attempts.record)
	return awsOutcome(err, &attempts)
}

func (b *writer) untag(ctx context.Context, id string, keys []string) error {
	var attempts awsAttempts
	_, err := b.sm.UntagResource(ctx, &secretsmanager.UntagResourceInput{
		SecretId: aws.String(id),
		TagKeys:  keys,
	}, attempts.record)
	return awsOutcome(err, &attempts)
}

func awsOutcome(err error, attempts *awsAttempts) error {
	if err == nil || attempts.definiteRefusal(err) {
		return err
	}
	return secretstore.OutcomeUnknown{Err: err}
}

func (b *writer) readBack(ctx context.Context, id string, check secretstore.TagCheck) error {
	if check.Holds == nil {
		return nil
	}
	now, err := b.CurrentTags(ctx, id)
	if err != nil {
		return secretstore.TagsLanded{Err: fmt.Errorf("the retag was written, but reading its tags back failed, so whether %s is unknown: %w", check.What, err)}
	}
	if err := check.Holds(now.Tags); err != nil {
		return secretstore.TagsLanded{Err: err}
	}
	return nil
}

func (b *writer) Delete(ctx context.Context, id string) (time.Time, error) {
	var attempts awsAttempts
	out, err := b.sm.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
		SecretId: aws.String(id), RecoveryWindowInDays: aws.Int64(secretstore.RecoveryWindowDays),
	}, attempts.record)
	if err != nil {
		return time.Time{}, awsOutcome(err, &attempts)
	}
	return aws.ToTime(out.DeletionDate), nil
}

func (b *writer) Restore(ctx context.Context, id string) error {
	var attempts awsAttempts
	_, err := b.sm.RestoreSecret(ctx, &secretsmanager.RestoreSecretInput{SecretId: aws.String(id)}, attempts.record)
	return awsOutcome(err, &attempts)
}

func (b *writer) AccessDenied(err error) bool { return isAccessDenied(err) }

func (b *writer) DefiniteRefusal(err error) bool { return awsDefiniteRefusal(err) }

func (b *writer) Close() error { return nil }

var (
	_ secretstore.Writer       = (*writer)(nil)
	_ secretstore.AccountGuard = (*writer)(nil)
)
