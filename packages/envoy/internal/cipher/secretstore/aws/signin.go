package aws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	sdkconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/logging"

	"github.com/cybermonklabs/legion/packages/envoy/awsbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

type STSAPI interface {
	GetCallerIdentity(ctx context.Context, in *sts.GetCallerIdentityInput, o ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

func loadClients(ctx context.Context, region string) (WriterAPI, STSAPI, []aws.CredentialSource, error) {
	return loadClientsWith(ctx, region, nil)
}

func loadClientsWith(ctx context.Context, region string, endpointRetryer func() aws.Retryer) (WriterAPI, STSAPI, []aws.CredentialSource, error) {
	options := sdkLoadOptions(region, endpointRetryer)
	if file := awsWebIdentityTokenFile(); file != "" {
		if _, err := file.GetIdentityToken(); err != nil {
			return nil, nil, nil, fmt.Errorf("load your AWS sign-in: %w", err)
		}
		options = append(options, sdkconfig.WithWebIdentityRoleCredentialOptions(func(o *stscreds.WebIdentityRoleOptions) {
			o.TokenRetriever = file
		}))
	}
	cfg, err := sdkconfig.LoadDefaultConfig(ctx, options...)
	var missing sdkconfig.SharedConfigProfileNotExistError
	if errors.As(err, &missing) && missing.Profile != "" && missing.Profile == os.Getenv("AWS_PROFILE") {
		return nil, nil, nil, missingAWSProfile("AWS_PROFILE")
	}
	if err != nil {
		return nil, nil, nil, awsSignInFailure("load your AWS sign-in", err)
	}
	if named := os.Getenv("AWS_DEFAULT_PROFILE"); named != "" && os.Getenv("AWS_PROFILE") == "" && !loadedProfile(cfg) {
		return nil, nil, nil, missingAWSProfile("AWS_DEFAULT_PROFILE")
	}
	var sources []aws.CredentialSource
	if provider, ok := cfg.Credentials.(aws.CredentialProviderSource); ok {
		sources = provider.ProviderSources()
	}
	writer, caller := writerClientsOn(cfg)
	return writer, caller, sources, nil
}

func sdkLoadOptions(region string, endpointRetryer func() aws.Retryer) []func(*sdkconfig.LoadOptions) error {
	options := []func(*sdkconfig.LoadOptions) error{sdkconfig.WithRegion(region), sdkconfig.WithLogger(logging.Nop{})}
	if endpointRetryer != nil {
		options = append(options, sdkconfig.WithEndpointCredentialOptions(func(o *endpointcreds.Options) {
			o.Retryer = endpointRetryer()
		}))
	}
	return options
}

func writerClientsOn(cfg aws.Config) (*secretsmanager.Client, *sts.Client) {
	return secretsmanager.NewFromConfig(cfg, func(o *secretsmanager.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) }),
		sts.NewFromConfig(cfg, func(o *sts.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) })
}

type webIdentityToken string

func (f webIdentityToken) GetIdentityToken() ([]byte, error) {
	data, err := os.ReadFile(string(f))
	if err != nil {
		return nil, fmt.Errorf("read the web identity token file AWS_WEB_IDENTITY_TOKEN_FILE names: %w", redact.File(err))
	}
	return data, nil
}

func awsWebIdentityTokenFile() webIdentityToken {
	idVar, _ := firstSet("AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY")
	secretVar, _ := firstSet("AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY")
	if idVar != "" && secretVar != "" {
		return ""
	}
	return webIdentityToken(os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE"))
}

func loadedProfile(cfg aws.Config) bool {
	for _, source := range cfg.ConfigSources {
		if shared, ok := source.(sdkconfig.SharedConfig); ok && shared.Profile != "" {
			return true
		}
	}
	return false
}

var ssoRole = regexp.MustCompile(`^arn:aws[a-z-]*:sts::[0-9]{12}:assumed-role/AWSReservedSSO_[^/]+/(.+)$`)

func requireAccount(ctx context.Context, st STSAPI, settings writerSettings, another string) (arn string, err error) {
	id, err := st.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", awsSignInFailure("read your AWS sign-in", err)
	}
	arn, account := aws.ToString(id.Arn), aws.ToString(id.Account)
	if account != settings.AWSAccountID {
		return "", fmt.Errorf("your AWS sign-in %s is in account %s, but the agent secrets are in account %s: sign in to account %s; %s",
			arn, account, settings.AWSAccountID, settings.AWSAccountID, another)
	}
	return arn, nil
}

type awsSource struct {
	phrase, another, prefix string
}

func firstSet(names ...string) (name, value string) {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return name, value
		}
	}
	return "", ""
}

func awsSourceOf(sources []aws.CredentialSource) awsSource {
	profileVar, profile := firstSet("AWS_PROFILE", "AWS_DEFAULT_PROFILE")
	outranks := func(verb string) string {
		if profileVar == "" {
			return ""
		}
		return ", which " + verb + " " + profileVar
	}
	idVar, _ := firstSet("AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY")
	secretVar, _ := firstSet("AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY")
	switch {
	case idVar != "" && secretVar != "":
		keys := idVar + " and " + secretVar
		return awsSource{
			phrase:  "the access keys in " + keys + outranks("outrank"),
			another: "choose another by unsetting " + keys + ", which outrank AWS_PROFILE, or by exporting other keys",
		}
	case os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE") != "":
		prefix := ""
		for _, name := range []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN"} {
			if value := os.Getenv(name); value != "" {
				prefix += name + "=" + shellword.Word(value) + " "
			}
		}
		return awsSource{
			phrase:  "the web identity token file AWS_WEB_IDENTITY_TOKEN_FILE names" + outranks("outranks"),
			another: "choose another by unsetting AWS_WEB_IDENTITY_TOKEN_FILE, which outranks AWS_PROFILE, or by naming another token file and role in it and AWS_ROLE_ARN",
			prefix:  prefix,
		}
	case profileVar != "":
		source := awsSource{
			phrase:  "the AWS profile " + profile + " (" + profileVar + ")",
			another: "choose another with AWS_PROFILE",
			prefix:  profileVar + "=" + shellword.Word(profile) + " ",
		}
		if profileVar == "AWS_DEFAULT_PROFILE" {
			source.another += ", which outranks AWS_DEFAULT_PROFILE"
		}
		if fell := profileFellThrough(sources); fell != "" {
			source.phrase += ", which holds no credential, so " + fell + " signed in"
			source.another += ", naming a profile that holds a credential"
		}
		return source
	}
	return awsSource{phrase: "the AWS SDK's default credential chain", another: "choose another with AWS_PROFILE"}
}

func profileFellThrough(sources []aws.CredentialSource) string {
	if len(sources) == 0 {
		return ""
	}
	switch sources[0] {
	case aws.CredentialSourceHTTP:
		if variable, _ := firstSet("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI"); variable != "" {
			return "the container credentials endpoint " + variable + " names"
		}
		return "the container credentials endpoint"
	case aws.CredentialSourceIMDS:
		return "this machine's instance role"
	}
	return ""
}

func (b *writer) RequireAccount(ctx context.Context) error {
	arn, err := requireAccount(ctx, b.st, b.settings, b.source.another)
	b.arn = arn
	return err
}

func (b *writer) PersonEmail(context.Context) (string, error) {
	m := ssoRole.FindStringSubmatch(b.arn)
	if m == nil {
		return "", fmt.Errorf("%s is no IAM Identity Center sign-in, so it names no person", b.arn)
	}
	return strings.ToLower(m[1]), nil
}

func (b *writer) Identity() string { return b.source.phrase + ": " + b.arn }

func (b *writer) ChooseAnother() string { return b.source.another }

func (b *writer) RerunPrefix() string { return b.source.prefix }
