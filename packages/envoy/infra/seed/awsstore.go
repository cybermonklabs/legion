package seed

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyendpoints "github.com/aws/smithy-go/endpoints"
	"github.com/aws/smithy-go/logging"

	"github.com/sjawhar/envoy/awsbody"
	"github.com/sjawhar/envoy/internal/bus"
)

// AWSSecretsManager is the --store value of AWS Secrets Manager.
const AWSSecretsManager = "aws-secrets-manager"

// AWS is the store type --store aws-secrets-manager names.
var AWS = StoreType{
	Open: OpenAWS,
	Help: "AWS Secrets Manager. --name is the secret's name or ARN; --region overrides the region the AWS " +
		"configuration names; pass --expect-account whenever you name a secret.",
}

const awsCurrent = "AWSCURRENT"

const firstVersionToken = "037f74cb-0e19-4a2d-b95f-6fba44b44b4d"

var awsAccountID = regexp.MustCompile(`^[0-9]{12}$`)

// OpenAWS opens Secrets Manager under the caller's own AWS configuration (the environment, then the
// shared files), in region when it is not "". Before any client is built or any credential
// retrieved, it refuses a seed anywhere that configuration carries one (checkedAWSConfig); then a
// seed in the endpoints the command sends to, as the two clients resolve them (endpointSeed), and
// a configured Secrets Manager endpoint a seed would cross a network to in plain text
// (endpointCheck); then credentials it cannot retrieve, naming the fix. Building a client sends
// nothing: the first request is the credentials' own. With account, it then refuses unless
// sts:GetCallerIdentity answers that account; Describe holds the secret itself to that account
// too, so a seed never lands in, or is read from, another account's secret of the same name.
func OpenAWS(ctx context.Context, region, account string) (Store, error) {
	if account != "" && !awsAccountID.MatchString(account) {
		return nil, refuse("--expect-account is a 12-digit AWS account id")
	}
	cfg, err := checkedAWSConfig(ctx, region)
	if err != nil {
		return nil, err
	}
	if cfg.Region == "" {
		return nil, refuse("no AWS region: pass --region, or name one in AWS_REGION or the profile")
	}
	client := secretsmanager.NewFromConfig(cfg, func(o *secretsmanager.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) })
	identity := sts.NewFromConfig(cfg, func(o *sts.Options) { o.HTTPClient = awsbody.Client(o.HTTPClient) })
	if source := endpointSeed(ctx, client.Options(), identity.Options()); source != "" {
		return nil, awsConfigSeed(source)
	}
	if err := endpointCheck(client.Options().BaseEndpoint); err != nil {
		return nil, err
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		if name, ok := errorName(err); ok {
			return nil, refuse("no usable AWS credentials (%s); log in or set AWS_PROFILE", name)
		}
		return nil, refuse("no usable AWS credentials; log in or set AWS_PROFILE")
	}
	if account != "" {
		answer, err := identity.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			return nil, refuse("sts get-caller-identity failed: %s", errorClass(err))
		}
		if got := aws.ToString(answer.Account); got != account {
			return nil, refuse("these credentials are for account %s, but --expect-account is %s; use that account's credentials", got, account)
		}
	}
	return &awsStore{client: client, region: cfg.Region, account: account}, nil
}

func checkedAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	if bus.HoldsSeed(region) {
		return aws.Config{}, awsConfigSeed("--region")
	}
	if name := awsEnvironmentSeed(); name != "" {
		return aws.Config{}, awsConfigSeed(name)
	}
	for _, file := range []struct{ source, path string }{
		{"the shared config file's default path", config.DefaultSharedConfigFilename()},
		{"the shared credentials file's default path", config.DefaultSharedCredentialsFilename()},
	} {
		if bus.HoldsSeed(file.path) {
			return aws.Config{}, awsConfigSeed(file.source)
		}
	}
	cfg, err := loadAWSConfig(ctx, region)
	if err != nil {
		if source := failedLoadSeed(ctx); source != "" {
			return aws.Config{}, awsConfigSeed(source)
		}
		var missing config.SharedConfigProfileNotExistError
		switch {
		case errors.As(err, &missing) && bus.HoldsSeed(missing.Profile):
			return aws.Config{}, awsConfigSeed("a profile the shared config names")
		case bus.HoldsSeed(err.Error()):
			return aws.Config{}, awsConfigSeed("a value the shared config or credentials file holds")
		}
		return aws.Config{}, refuse("load the AWS configuration: %v", err)
	}
	if source := configSeed(cfg); source != "" {
		return aws.Config{}, awsConfigSeed(source)
	}
	return cfg, nil
}

func awsEnvironmentSeed() string {
	var names []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_") || name == "_X_AMZN_TRACE_ID" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if bus.HoldsSeed(os.Getenv(name)) {
			return name
		}
	}
	return ""
}

func configSeed(cfg aws.Config) string {
	for _, source := range cfg.ConfigSources {
		if shared, ok := source.(config.SharedConfig); ok {
			if where := sharedConfigSeed(shared); where != "" {
				return where
			}
		}
	}
	if path, ok := seedPath(reflect.ValueOf(cfg)); ok {
		return "the resolved AWS configuration's " + path
	}
	return ""
}

func failedLoadSeed(ctx context.Context) string {
	env, err := config.NewEnvConfig()
	if err != nil {
		return ""
	}
	profile := env.SharedConfigProfile
	if profile == "" {
		profile = config.DefaultSharedConfigProfile
	}
	shared, err := config.LoadSharedConfigProfile(ctx, profile, func(o *config.LoadSharedConfigOptions) {
		if env.SharedConfigFile != "" {
			o.ConfigFiles = []string{env.SharedConfigFile}
		}
		if env.SharedCredentialsFile != "" {
			o.CredentialsFiles = []string{env.SharedCredentialsFile}
		}
		o.Logger = logging.Nop{}
	})
	if err != nil {
		return ""
	}
	return sharedConfigSeed(shared)
}

func sharedConfigSeed(shared config.SharedConfig) string {
	for level := &shared; level != nil; level = level.Source {
		if where := profileSeed(*level); where != "" {
			return where
		}
	}
	return ""
}

func profileSeed(c config.SharedConfig) string {
	if bus.HoldsSeed(c.Profile) {
		return "the name of a profile the shared config reads"
	}
	c.Source = nil
	path, ok := seedPath(reflect.ValueOf(c))
	if !ok {
		return ""
	}
	return fmt.Sprintf("the shared config's profile %q: %s", c.Profile, sharedConfigKey(path))
}

var sharedConfigKeys = map[string]string{
	"Credentials.AccessKeyID":     "aws_access_key_id",
	"Credentials.SecretAccessKey": "aws_secret_access_key",
	"Credentials.SessionToken":    "aws_session_token",
	"Credentials.Source":          "the path of its credentials file",
	"Credentials.AccountID":       "aws_account_id",
	"CredentialSource":            "credential_source",
	"CredentialProcess":           "credential_process",
	"WebIdentityTokenFile":        "web_identity_token_file",
	"SSOSessionName":              "sso_session",
	"SSOSession.Name":             "sso_session",
	"SSOSession.SSORegion":        "the sso_region of its sso-session",
	"SSOSession.SSOStartURL":      "the sso_start_url of its sso-session",
	"SSORegion":                   "sso_region",
	"SSOStartURL":                 "sso_start_url",
	"SSOAccountID":                "sso_account_id",
	"SSORoleName":                 "sso_role_name",
	"RoleARN":                     "role_arn",
	"ExternalID":                  "external_id",
	"MFASerial":                   "mfa_serial",
	"RoleSessionName":             "role_session_name",
	"SourceProfileName":           "source_profile",
	"Region":                      "region",
	"EC2IMDSEndpoint":             "ec2_metadata_service_endpoint",
	"CustomCABundle":              "ca_bundle",
	"AppID":                       "sdk_ua_app_id",
	"BaseEndpoint":                "endpoint_url",
	"ServicesSectionName":         "services",
	"Services.ServiceValues":      "a service its services section names",
	"AuthSchemePreference":        "auth_scheme_preference",
	"LoginSession":                "login_session",
}

func sharedConfigKey(path string) string {
	if key, ok := sharedConfigKeys[path]; ok {
		return key
	}
	if rest, ok := strings.CutPrefix(path, "Services.ServiceValues["); ok {
		service, key, _ := strings.Cut(strings.TrimSuffix(rest, "]"), "][")
		if key == "" {
			return "a key of the " + service + " section of its services section"
		}
		return "the " + service + " " + key + " of its services section"
	}
	return path
}

func seedPath(v reflect.Value) (string, bool) {
	switch v.Kind() {
	case reflect.String:
		return "", bus.HoldsSeed(v.String())
	case reflect.Pointer:
		if v.IsNil() {
			return "", false
		}
		return seedPath(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if path, ok := seedPath(v.Index(i)); ok {
				return path, true
			}
		}
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		for _, key := range keys {
			if _, ok := seedPath(key); ok {
				return "", true
			}
			if path, ok := seedPath(v.MapIndex(key)); ok {
				return fieldPath("["+fmt.Sprint(key)+"]", path), true
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			if path, ok := seedPath(v.Field(i)); ok {
				return fieldPath(field.Name, path), true
			}
		}
	}
	return "", false
}

func fieldPath(name, rest string) string {
	switch {
	case rest == "":
		return name
	case strings.HasPrefix(rest, "["):
		return name + rest
	}
	return name + "." + rest
}

func endpointSeed(ctx context.Context, secrets secretsmanager.Options, identity sts.Options) string {
	holds := func(endpoint smithyendpoints.Endpoint, err error) bool {
		if err != nil {
			return false
		}
		if bus.HoldsSeed(endpoint.URI.String()) {
			return true
		}
		for _, values := range endpoint.Headers {
			if slices.ContainsFunc(values, bus.HoldsSeed) {
				return true
			}
		}
		return false
	}
	if holds(secrets.EndpointResolverV2.ResolveEndpoint(ctx, secretsmanager.EndpointParameters{
		Region:       aws.String(secrets.Region),
		UseDualStack: aws.Bool(secrets.EndpointOptions.UseDualStackEndpoint == aws.DualStackEndpointStateEnabled),
		UseFIPS:      aws.Bool(secrets.EndpointOptions.UseFIPSEndpoint == aws.FIPSEndpointStateEnabled),
		Endpoint:     secrets.BaseEndpoint,
	})) {
		return "the Secrets Manager endpoint"
	}
	for _, global := range []bool{false, true} {
		if holds(identity.EndpointResolverV2.ResolveEndpoint(ctx, sts.EndpointParameters{
			Region:            aws.String(identity.Region),
			UseDualStack:      aws.Bool(identity.EndpointOptions.UseDualStackEndpoint == aws.DualStackEndpointStateEnabled),
			UseFIPS:           aws.Bool(identity.EndpointOptions.UseFIPSEndpoint == aws.FIPSEndpointStateEnabled),
			Endpoint:          identity.BaseEndpoint,
			UseGlobalEndpoint: aws.Bool(global),
		})) {
			if global {
				return "the STS global endpoint"
			}
			return "the STS endpoint"
		}
	}
	return ""
}

func loadAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	options := []func(*config.LoadOptions) error{
		config.WithLogger(logging.Nop{}),
		config.WithClientLogMode(0),
	}
	if region != "" {
		options = append(options, config.WithRegion(region))
	}
	return config.LoadDefaultConfig(ctx, options...)
}

func awsConfigSeed(source string) error {
	return refuse("%s: an nkey seed, which is never AWS configuration (not echoed)", source)
}

func endpointCheck(endpoint *string) error {
	if endpoint == nil {
		return nil
	}
	u, err := url.Parse(*endpoint)
	if err != nil {
		return refuse("the Secrets Manager endpoint is not a URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return refuse("the Secrets Manager endpoint %s is not https, and is not this machine's loopback address: a seed is sent in plain text only to this machine", u.Redacted())
}

type awsStore struct {
	client  *secretsmanager.Client
	region  string
	account string
}

// Label is AWSCURRENT.
func (s *awsStore) Label() string { return awsCurrent }

// Describe reads DescribeSecret alone, and refuses a secret whose ARN puts it in another region than
// the client's, or, with --expect-account, in another account: STS and Secrets Manager each resolve
// their own endpoint, so the account STS answered need not be the account of this secret. Like each
// of the store's methods, it first refuses a name that holds an nkey seed (seededName), which every
// one of its errors would quote.
func (s *awsStore) Describe(ctx context.Context, name string) (Description, error) {
	if err := seededName(name); err != nil {
		return Description{}, err
	}
	out, err := s.client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(name)})
	var notFound *types.ResourceNotFoundException
	if errors.As(err, &notFound) {
		return Description{}, nil
	}
	if err != nil {
		return Description{}, failed("describe-secret", name, err)
	}
	if err := s.expected(name, aws.ToString(out.ARN)); err != nil {
		return Description{}, err
	}
	if out.DeletedDate != nil {
		return Description{Exists: true, ScheduledForDeletion: true, DeletionDate: pythonDate(*out.DeletedDate, time.Local)}, nil
	}
	d := Description{Exists: true}
	for version, stages := range out.VersionIdsToStages {
		if slices.Contains(stages, awsCurrent) {
			d.Default = &Version{ID: version}
		}
	}
	return d, nil
}

func (s *awsStore) expected(name, secretARN string) error {
	parsed, err := arn.Parse(secretARN)
	switch {
	case err != nil || parsed.Service != "secretsmanager":
		return fmt.Errorf("describe-secret %s answered no Secrets Manager ARN, so the secret's account and region cannot be checked", name)
	case s.account != "" && parsed.AccountID != s.account:
		return fmt.Errorf("describe-secret %s answered a secret of account %s, but --expect-account is %s: the Secrets Manager endpoint answers for another account",
			name, parsed.AccountID, s.account)
	case parsed.Region != s.region:
		return fmt.Errorf("describe-secret %s answered a secret in region %s, but the client is in region %s", name, parsed.Region, s.region)
	}
	return nil
}

// Versions counts every version ListSecretVersionIds lists with IncludeDeprecated, across every
// page: an unlabelled version is still a seed a client may have read.
func (s *awsStore) Versions(ctx context.Context, name string) (int, error) {
	if err := seededName(name); err != nil {
		return 0, err
	}
	return countVersions("list-secret-version-ids", name, func(token string) (int, string, error) {
		in := &secretsmanager.ListSecretVersionIdsInput{SecretId: aws.String(name), IncludeDeprecated: aws.Bool(true)}
		if token != "" {
			in.NextToken = aws.String(token)
		}
		page, err := s.client.ListSecretVersionIds(ctx, in)
		if err != nil {
			return 0, "", failed("list-secret-version-ids", name, err)
		}
		n := 0
		for _, v := range page.Versions {
			if v.VersionId != nil {
				n++
			}
		}
		return n, aws.ToString(page.NextToken), nil
	})
}

// Put writes value as a SecretString under firstVersionToken, which the SDK's retries resend. A
// first version already written with another value is ResourceExistsException, a refusal: nothing
// was written. The written version must be AWSCURRENT.
func (s *awsStore) Put(ctx context.Context, name string, value []byte) (string, error) {
	if err := seededName(name); err != nil {
		return "", err
	}
	out, err := s.client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId:           aws.String(name),
		SecretString:       aws.String(string(value)),
		ClientRequestToken: aws.String(firstVersionToken),
	})
	var exists *types.ResourceExistsException
	if errors.As(err, &exists) {
		return "", refuse("%v; another generate wrote this secret's first version, with another seed", failed("put-secret-value", name, err))
	}
	if err != nil {
		return "", failed("put-secret-value", name, err)
	}
	version := aws.ToString(out.VersionId)
	if version == "" {
		return "", fmt.Errorf("put-secret-value %s answered no version id", name)
	}
	if !slices.Contains(out.VersionStages, awsCurrent) {
		return version, fmt.Errorf("version %s was written but is not %s; run check", version, awsCurrent)
	}
	return version, nil
}

// Current reads the AWSCURRENT version's SecretString. Secrets Manager answers
// ResourceNotFoundException when no version is AWSCURRENT, as just after a first write it may.
func (s *awsStore) Current(ctx context.Context, name string) (string, []byte, error) {
	if err := seededName(name); err != nil {
		return "", nil, err
	}
	out, err := s.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(name)})
	var notFound *types.ResourceNotFoundException
	if errors.As(err, &notFound) {
		return "", nil, notServed{failed("get-secret-value", name, err)}
	}
	if err != nil {
		return "", nil, failed("get-secret-value", name, err)
	}
	return aws.ToString(out.VersionId), []byte(aws.ToString(out.SecretString)), nil
}
