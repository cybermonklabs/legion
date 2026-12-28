package aws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdkconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	"github.com/aws/smithy-go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

func missingAWSProfile(variable string) error {
	held := "none"
	if profiles := heldAWSProfiles(); len(profiles) > 0 {
		held = strings.Join(profiles, ", ")
	}
	return fmt.Errorf("load your AWS sign-in: %s names a profile the shared config and credentials files do not hold (not printed); they hold: %s", variable, held)
}

var awsProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$`)

func heldAWSProfiles() []string {
	configFile, credentialsFile := os.Getenv("AWS_CONFIG_FILE"), os.Getenv("AWS_SHARED_CREDENTIALS_FILE")
	if configFile == "" {
		configFile = sdkconfig.DefaultSharedConfigFilename()
	}
	if credentialsFile == "" {
		credentialsFile = sdkconfig.DefaultSharedCredentialsFilename()
	}
	var held []string
	for _, file := range []struct {
		path   string
		config bool
	}{{configFile, true}, {credentialsFile, false}} {
		data, err := os.ReadFile(file.path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			section, ok := strings.CutPrefix(strings.TrimSpace(line), "[")
			if section, ok = strings.CutSuffix(section, "]"); !ok {
				continue
			}
			name := strings.TrimSpace(section)
			if file.config && name != "default" {
				if name, ok = strings.CutPrefix(name, "profile "); !ok {
					continue
				}
				name = strings.TrimSpace(name)
			}
			if awsProfileName.MatchString(name) {
				held = append(held, name)
			}
		}
	}
	slices.Sort(held)
	return slices.Compact(held)
}

func awsSignInFailure(what string, err error) error {
	return fmt.Errorf("%s: %w", what, redact.Masked(err, awsWords(err, "the AWS SDK could not sign in from this environment")))
}

type awsStore struct{ api WriterAPI }

func (s awsStore) ListSecrets(ctx context.Context, in *secretsmanager.ListSecretsInput, o ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	out, err := s.api.ListSecrets(ctx, in, o...)
	return out, awsStoreFailure("ListSecrets", err)
}

func (s awsStore) DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	out, err := s.api.DescribeSecret(ctx, in, o...)
	return out, awsStoreFailure("DescribeSecret", err)
}

func (s awsStore) GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	out, err := s.api.GetSecretValue(ctx, in, o...)
	return out, awsStoreFailure("GetSecretValue", err)
}

func (s awsStore) CreateSecret(ctx context.Context, in *secretsmanager.CreateSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	out, err := s.api.CreateSecret(ctx, in, o...)
	return out, awsStoreFailure("CreateSecret", err)
}

func (s awsStore) PutSecretValue(ctx context.Context, in *secretsmanager.PutSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	out, err := s.api.PutSecretValue(ctx, in, o...)
	return out, awsStoreFailure("PutSecretValue", err)
}

func (s awsStore) TagResource(ctx context.Context, in *secretsmanager.TagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	out, err := s.api.TagResource(ctx, in, o...)
	return out, awsStoreFailure("TagResource", err)
}

func (s awsStore) UntagResource(ctx context.Context, in *secretsmanager.UntagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.UntagResourceOutput, error) {
	out, err := s.api.UntagResource(ctx, in, o...)
	return out, awsStoreFailure("UntagResource", err)
}

func (s awsStore) DeleteSecret(ctx context.Context, in *secretsmanager.DeleteSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	out, err := s.api.DeleteSecret(ctx, in, o...)
	return out, awsStoreFailure("DeleteSecret", err)
}

func (s awsStore) RestoreSecret(ctx context.Context, in *secretsmanager.RestoreSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error) {
	out, err := s.api.RestoreSecret(ctx, in, o...)
	return out, awsStoreFailure("RestoreSecret", err)
}

func awsStoreFailure(operation string, err error) error {
	if err == nil {
		return nil
	}
	return redact.Masked(err, "Secrets Manager "+operation+": "+awsWords(err, "the call failed"))
}

func awsAPIWords(err error) (string, bool) {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return "", false
	}
	words := "AWS refused it: an AWS error (its code is none this client names, and AWS's message is not printed)"
	if code := api.ErrorCode(); awsCodes[code] {
		words = "AWS refused it: " + code + " (AWS's message is not printed)"
		if permission := awsMissingPermission(api.ErrorMessage()); permission != "" {
			words = "AWS refused it: " + code + " (missing permission: " + permission + "; AWS's message is not printed)"
		}
	}
	return words, true
}

var awsPermission = regexp.MustCompile(`[Nn]ot authorized to perform:? ([a-z0-9-]{1,64}:[A-Z][A-Za-z0-9]{0,127})(?:[\s.,;)]|$)`)

var awsCallPermissions = map[string][]string{
	"ListSecrets":               {"secretsmanager:ListSecrets"},
	"DescribeSecret":            {"secretsmanager:DescribeSecret"},
	"GetSecretValue":            {"secretsmanager:GetSecretValue", "kms:Decrypt"},
	"CreateSecret":              {"secretsmanager:CreateSecret", "secretsmanager:TagResource", "kms:GenerateDataKey", "kms:Decrypt"},
	"PutSecretValue":            {"secretsmanager:PutSecretValue", "kms:GenerateDataKey", "kms:Decrypt"},
	"TagResource":               {"secretsmanager:TagResource"},
	"UntagResource":             {"secretsmanager:UntagResource"},
	"DeleteSecret":              {"secretsmanager:DeleteSecret"},
	"RestoreSecret":             {"secretsmanager:RestoreSecret"},
	"GetCallerIdentity":         {"sts:GetCallerIdentity"},
	"AssumeRole":                {"sts:AssumeRole"},
	"AssumeRoleWithWebIdentity": {"sts:AssumeRoleWithWebIdentity"},
}

var awsPermissions = secretstore.PermissionsOf(awsCallPermissions)

func awsMissingPermission(message string) string {
	match := awsPermission.FindStringSubmatch(message)
	switch {
	case match == nil:
		return ""
	case awsPermissions[match[1]]:
		return match[1]
	}
	return secretstore.PermissionNotNamed
}

var awsCodes = func() map[string]bool {
	codes := map[string]bool{}
	for _, code := range append(slices.Clone(awsDefiniteRefusals),
		"AccessDenied", "ExpiredToken", "InvalidIdentityToken", "IDPCommunicationError", "IDPRejectedClaim",
		"ValidationError", "InvalidParameterValue", "MissingParameter",
		"RegionDisabledException", "SignatureDoesNotMatch", "MalformedPolicyDocument", "PackedPolicyTooLarge",
		"ThrottlingException", "Throttling", "TooManyRequestsException", "RequestLimitExceeded",
		"KMSAccessDeniedException", "KMSDisabledException", "KMSInvalidStateException", "KMSNotFoundException",
		"InternalServiceError", "InternalFailure", "InternalServiceErrorException", "ServiceUnavailable", "ServiceUnavailableException",
		"InvalidGrantException", "InvalidClientException", "UnauthorizedException", "UnauthorizedClientException",
	) {
		codes[code] = true
	}
	return codes
}()

func awsWords(err error, failed string) string {
	if words, ok := awsSSOWords(err); ok {
		return words
	}
	if sdkSaid(err, awsRoleARNNotSet) {
		return "the web identity sign-in names no role to assume: set AWS_ROLE_ARN, or role_arn in the profile, beside its token file"
	}
	if words, ok := awsAPIWords(err); ok {
		return words
	}
	var load sdkconfig.SharedConfigLoadError
	var path *fs.PathError
	var request *url.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded" + awsAddressesSet()
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.As(err, &load):
		return "read " + awsFileName(load.Filename) + ": " + awsFileReason(load.Filename)
	case errors.As(err, &path):
		return "read " + awsFileName(path.Path) + ": " + redact.File(err).Error()
	case errors.As(err, &request):
		return "a request the AWS SDK made failed: " + redact.Class(err).Error() + awsAddressesSet()
	}
	if setting := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); setting != "" {
		if _, err := os.ReadFile(setting); err != nil {
			return "read the file AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE names: " + redact.File(err).Error()
		}
	}
	check := "the AWS_* variables"
	if named := awsSettingsNamed(err); len(named) > 0 {
		check = strings.Join(named, ", ")
	}
	return failed + " (its message is not printed: it can quote an AWS setting's value); check " + check + " and ~/.aws/config"
}

const awsRoleARNNotSet = "role ARN is not set"

const ssoCannotRefresh = "cached SSO token is expired, or not present, and cannot be refreshed"

var ssoSessionCodes = map[string]bool{
	"InvalidGrantException": true, "ExpiredTokenException": true, "InvalidClientException": true,
	"UnauthorizedClientException": true, "UnauthorizedException": true,
}

func awsSSOWords(err error) (string, bool) {
	const expired, login = "the IAM Identity Center (SSO) session has expired or is invalid", ": run `aws sso login` again"
	const check = "; check the profile's sso_account_id and sso_role_name"
	var invalid *ssocreds.InvalidTokenError
	if errors.As(err, &invalid) || sdkSaid(err, ssoCannotRefresh) {
		return expired + login, true
	}
	for _, link := range errorChain(err) {
		op, ok := link.(*smithy.OperationError)
		if !ok || (op.Service() != ssooidc.ServiceID && op.Service() != sso.ServiceID) {
			continue
		}
		var api smithy.APIError
		if !errors.As(op, &api) {
			return "", false
		}
		switch code := api.ErrorCode(); {
		case ssoSessionCodes[code]:
			return expired + " (IAM Identity Center answered " + code + ")" + login, true
		case awsCodes[code]:
			return "IAM Identity Center refused it: " + code + " (its message is not printed)" + check, true
		}
		return "IAM Identity Center refused it: an AWS error (its code is none this client names, and its message is not printed)" + check, true
	}
	return "", false
}

func sdkSaid(err error, words string) bool {
	for _, link := range errorChain(err) {
		switch link.(type) {
		case smithy.APIError, interface{ Unwrap() error }, interface{ Unwrap() []error }:
			continue
		}
		if link.Error() == words {
			return true
		}
	}
	return false
}

func errorChain(err error) []error {
	if err == nil {
		return nil
	}
	chain := []error{err}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		chain = append(chain, errorChain(wrapped.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			chain = append(chain, errorChain(each)...)
		}
	}
	return chain
}

var awsVariableName = regexp.MustCompile(`\bAWS_[A-Z0-9_]{1,64}\b`)

func awsSettingsNamed(err error) []string {
	var named []string
	for _, name := range append(awsVariableName.FindAllString(err.Error(), -1), awsAddressSettings...) {
		if os.Getenv(name) != "" && !slices.Contains(named, name) {
			named = append(named, name)
		}
	}
	return named
}

func awsFileReason(path string) string {
	if _, err := os.ReadFile(path); err != nil {
		return redact.File(err).Error()
	}
	return "it does not parse as an AWS config or credentials file (the SDK's message is not printed: it can quote the file's lines)"
}

func awsFileName(path string) string {
	for _, setting := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", "AWS_WEB_IDENTITY_TOKEN_FILE"} {
		if value := os.Getenv(setting); value != "" && value == path {
			return "the file " + setting + " names"
		}
	}
	if cached, err := ssocreds.StandardCachedTokenFilepath("x"); err == nil && filepath.Dir(path) == filepath.Dir(cached) {
		return "the IAM Identity Center sign-in's cached token (run `aws sso login` to make it)"
	}
	if path == sdkconfig.DefaultSharedConfigFilename() {
		return "~/.aws/config"
	}
	if path == sdkconfig.DefaultSharedCredentialsFilename() {
		return "~/.aws/credentials"
	}
	return "a file the AWS SDK reads"
}

var awsAddressSettings = []string{"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS", "AWS_ENDPOINT_URL_SECRETS_MANAGER", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"}

func awsAddressesSet() string {
	var set []string
	for _, setting := range awsAddressSettings {
		if os.Getenv(setting) != "" {
			set = append(set, setting)
		}
	}
	if len(set) == 0 {
		return ""
	}
	return " (the address is not printed; " + strings.Join(set, ", ") + " is set)"
}
