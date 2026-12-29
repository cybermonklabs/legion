package aws

import (
	"context"
	"fmt"
	"strings"

	sdkaws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/cybermonklabs/legion/packages/envoy/awsbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/awssdk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

type Backend struct{}

func (Backend) Name() string { return Name }
func (Backend) ID() string   { return "aws" }

func (Backend) ServiceSDKs() []string {
	return []string{
		"github.com/aws/aws-sdk-go-v2/service/secretsmanager",
		"github.com/aws/aws-sdk-go-v2/service/kms",
		"github.com/aws/aws-sdk-go-v2/service/sts",
		"github.com/aws/aws-sdk-go-v2/service/sso",
		"github.com/aws/aws-sdk-go-v2/service/ssooidc",
	}
}

func (Backend) Development() bool             { return false }
func (Backend) RereadBudget() ratelimit.Limit { return secretstore.DefaultRereadBudget }
func (Backend) Variables() []string           { return []string{keyVariable} }

func (Backend) OpenVariables() []string { return nil }
func (Backend) ParseOpen(cfg secretstore.Config, _ func(string) string) (secretstore.Config, error) {
	return cfg, nil
}

func (Backend) OpenStore(ctx context.Context, cfg secretstore.Config, _ secretstore.OpenEnv) (secretstore.Opened, error) {
	awsCfg, err := awssdk.LoadConfig(ctx)
	if err != nil {
		return secretstore.Opened{}, fmt.Errorf("load the AWS configuration: %w", err)
	}
	return secretstore.Opened{Store: storeOn(awsCfg, cfg.(config).keyARN), Credentials: "aws-sdk"}, nil
}

func storeOn(awsCfg sdkaws.Config, keyARN string) Store {
	return Store{
		Client: secretsmanager.NewFromConfig(awsCfg, func(o *secretsmanager.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) }),
		KMS:    kms.NewFromConfig(awsCfg, func(o *kms.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) }),
		KeyARN: keyARN,
	}
}

func (Backend) Kind() string { return "AWS Secrets Manager" }

func (Backend) Place(s secretstore.Settings) string {
	settings := settingsOf(s)
	var place []string
	if settings.AWSAccountID != "" {
		place = append(place, "account "+settings.words(settings.AWSAccountID))
	}
	if settings.AWSRegion != "" {
		place = append(place, "in "+settings.words(settings.AWSRegion))
	}
	return strings.Join(place, " ")
}

func (Backend) OpenWriter(ctx context.Context, s secretstore.Settings, opts secretstore.WriterOptions) (secretstore.Writer, error) {
	own, err := secretstore.OptionsFor[Options](opts)
	if err != nil {
		return nil, err
	}
	settings := settingsOf(s)
	if err := checkSettingsKeyARN(settings); err != nil {
		return nil, err
	}
	sm, st, sources, err := own.WithDefaults().Clients(ctx, settings.AWSRegion)
	if err != nil {
		return nil, err
	}
	return newWriter(settings, sm, st, sources, opts.CallDeadline), nil
}

func (Backend) HelpRows() []secretstore.HelpRow {
	return []secretstore.HelpRow{
		{Variable: "AWS_PROFILE", Lines: []string{
			"the AWS profile the secret forms sign in with, against a broker on",
			"AWS; access keys in AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, and",
			"AWS_WEB_IDENTITY_TOKEN_FILE, outrank it, as in the AWS CLI, and",
			"without it the AWS SDK's default credential chain signs in; every",
			"secret form needs a sign-in in the broker's account, and the",
			"store's IAM decides what it may do there",
		}},
		{Variable: "AWS_DEFAULT_PROFILE", Lines: []string{
			"the AWS profile the secret forms sign in with where AWS_PROFILE is",
			"unset; a profile either names that the AWS config does not hold",
			"stops the command",
		}},
	}
}

func (Backend) ProfileHint() (secretstore.ProfileHint, bool) {
	return secretstore.ProfileHint{Rank: 20, Clause: "on AWS set AWS_PROFILE, which access keys in AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, and AWS_WEB_IDENTITY_TOKEN_FILE, outrank when set, as in the AWS CLI"}, true
}
