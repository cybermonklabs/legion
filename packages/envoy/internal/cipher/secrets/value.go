package secrets

import (
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// The types ParseValue reads, as policy.Types names them. This package cannot import policy, which
// imports it, so it names them again here; policy's own test holds every entry of policy.Types to
// a value ParseValue decodes, so the two lists cannot drift apart.
const (
	typeGitHubApp            = "github-app"
	typeGitHubAppKMS         = "github-app-kms"
	typeGitHubInstallations  = "github-installations"
	typeGoogleLogin          = "google-login"
	typeGoogleServiceAccount = "google-service-account"
	typeAzureLogin           = "azure-login"
	typeAnthropicFederation  = "anthropic-federation"
	typeSlackLogin           = "slack-login"
	typeUserData             = "userdata"
)

// Value is a type secret's stored value as ParseValue decodes it: the field of the type it was
// decoded as holds its fields, and every other field is zero.
type Value struct {
	GitHubApp            GitHubAppValue
	GitHubAppKMS         GitHubAppKMSValue
	GitHubInstallations  GitHubInstallationsValue
	GoogleLogin          GoogleLoginValue
	GoogleServiceAccount GoogleServiceAccountValue
	AzureLogin           AzureLoginValue
	AnthropicFederation  AnthropicFederationValue
	SlackLogin           SlackLoginValue
	UserData             UserDataValue
}

// GitHubAppValue is a github-app secret's value: the App's id, a run of ASCII digits, and its
// private key, parsed, which has signed one JWT.
type GitHubAppValue struct {
	AppID string
	Key   *rsa.PrivateKey
}

// GitHubAppKMSValue is a github-app-kms secret's value: the App's id, a run of ASCII digits, and the
// full resource name of the Cloud KMS key version that holds the App's private key
// (projects/…/cryptoKeyVersions/<n>). It holds no key: only Cloud KMS signs with it.
type GitHubAppKMSValue struct {
	AppID      string
	KeyVersion string
}

// GoogleLoginValue is a google-login secret's value: an authorized_user credential's three fields.
type GoogleLoginValue struct {
	ClientID     string
	ClientSecret string
	RefreshToken string
}

// GoogleServiceAccountValue is a google-service-account secret's value: the one service account
// it names, an address ValidServiceAccountEmail accepts.
type GoogleServiceAccountValue struct {
	ServiceAccount string
}

// AzureLoginValue is an azure-login secret's value: the Entra tenant and client ids, neither
// empty nor white space alone. It certifies those fields and never that a mint succeeds, since
// the mint also needs a federated token the value cannot carry: the broker's projected token for
// the secret BROKER_AZURE_LOGIN_SECRET names, and its own ServiceAccount's token from the
// cluster for any other.
type AzureLoginValue struct {
	TenantID string
	ClientID string
}

// AnthropicFederationValue is an anthropic-federation secret's value: the Anthropic
// organization's UUID, the federation rule (fdrl_...) the exchange asks Anthropic to evaluate, the
// rule's target Anthropic service account (svac_...), the Google service account whose identity
// token the exchange presents (an address ValidServiceAccountEmail accepts), and the workspace
// (wrkspc_...) to scope the token to, empty where the rule is enabled for one workspace alone, in
// which case the exchange names none (Anthropic's WIF reference, "Token exchange request").
type AnthropicFederationValue struct {
	OrganizationID   string
	FederationRuleID string
	ServiceAccountID string
	ServiceAccount   string
	WorkspaceID      string
}

// SlackLoginValue is the seed of a Slack refresh chain. It holds no access token.
type SlackLoginValue struct{ ClientID, TokenURL, Resource, RefreshToken, ClientSecret string }

const (
	slackUserTokenURL = "https://slack.com/api/oauth.v2.user.access"
	slackTokenURL     = "https://slack.com/api/oauth.v2.access"
)

var slackLoginKeyRule = &keyRule{keys: []string{"client_id", "token_url", "resource", "refresh_token", "client_secret"}}

// UserDataValue is a userdata secret's value: the Google service account whose token the broker
// downscopes (an address ValidServiceAccountEmail accepts), the Cloud Storage bucket that holds a
// prefix for each person (userDataBucket), and the domain whose people get one (userDataDomain).
// A person's prefix is users/<their email>/ (userDataPrefix).
type UserDataValue struct {
	ServiceAccount string
	Bucket         string
	Domain         string
}

// githubAppSecret, githubAppKMSSecret, googleLoginSecret, googleServiceAccountSecret,
// azureLoginSecret, anthropicFederationSecret, slackLoginSecret and userDataSecret are the JSON
// objects each type stores, as ParseValue decodes them. githubAppKMSSecret's PrivateKey is read
// only to refuse a value that holds one, under its name in any case, as encoding/json matches a
// field.
type (
	githubAppSecret struct {
		AppID      string `json:"app_id"`
		PrivateKey string `json:"private_key"`
	}
	githubAppKMSSecret struct {
		AppID      string           `json:"app_id"`
		KeyVersion string           `json:"kms_key_version"`
		PrivateKey *json.RawMessage `json:"private_key"`
	}
	googleLoginSecret struct {
		Type         string `json:"type"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		RefreshToken string `json:"refresh_token"`
	}
	googleServiceAccountSecret struct {
		ServiceAccount string `json:"service_account"`
	}
	azureLoginSecret struct {
		TenantID string `json:"tenant_id"`
		ClientID string `json:"client_id"`
	}
	anthropicFederationSecret struct {
		OrganizationID   string `json:"organization_id"`
		FederationRuleID string `json:"federation_rule_id"`
		ServiceAccountID string `json:"service_account_id"`
		ServiceAccount   string `json:"service_account"`
		WorkspaceID      string `json:"workspace_id"`
	}
	slackLoginSecret struct {
		ClientID     string          `json:"client_id"`
		TokenURL     string          `json:"token_url"`
		Resource     json.RawMessage `json:"resource"`
		RefreshToken string          `json:"refresh_token"`
		ClientSecret json.RawMessage `json:"client_secret"`
	}
	userDataSecret struct {
		ServiceAccount string `json:"service_account"`
		Bucket         string `json:"bucket"`
		Domain         string `json:"domain"`
	}
)

// ParseValue is the one reader of a type secret's stored value: it decodes value as type stores
// it and refuses every value that type's minter cannot mint from. The minters call it before
// anything else they do with the value, and agent-secrets calls it before it writes one,
// so a value one refuses the other refuses too, in the same words.
//
//   - github-app: a JSON object whose app_id is a run of ASCII digits and whose private_key
//     githubappjwt.ParseKey reads and githubappjwt.Sign signs a JWT with.
//   - github-app-kms: one JSON object of exactly app_id, a run of ASCII digits, and
//     kms_key_version, a Cloud KMS key version's full resource name, and of no private key
//     (parseGitHubAppKMS).
//   - github-installations: a JSON object of installations, each an installation token a minter
//     stored under its account's GitHub login (parseGitHubInstallations).
//   - google-login: a JSON object of type authorized_user, naming its client_id, client_secret
//     and refresh_token.
//   - google-service-account: a JSON object whose service_account is one account
//     ValidServiceAccountEmail accepts.
//   - azure-login: a JSON object naming a tenant_id and a client_id that are not white space alone.
//   - anthropic-federation: a JSON object whose organization_id is a UUID, whose
//     federation_rule_id is an fdrl_ id and service_account_id an svac_ id, whose service_account
//     is one account ValidServiceAccountEmail accepts, and whose workspace_id, when it names one,
//     is a wrkspc_ id.
//   - slack-login: a JSON object with a client_id, a Slack token_url and an xoxe- refresh_token.
//     It can also name an HTTPS resource and a client_secret.
//   - userdata: a JSON object whose service_account is one account ValidServiceAccountEmail
//     accepts, whose bucket is one bucket name userDataBucket matches, and whose domain is one
//     domain name userDataDomain matches.
//
// Any other type is refused. Every error wraps ErrMintStoredValue and never holds a byte of the
// value: encoding/json's syntax errors quote the byte they stopped at, so no decode's own error
// is wrapped.
func ParseValue(secretType, value string) (Value, error) {
	switch secretType {
	case typeGitHubApp:
		parsed, err := parseGitHubApp(value)
		return Value{GitHubApp: parsed}, err
	case typeGitHubAppKMS:
		parsed, err := parseGitHubAppKMS(value)
		return Value{GitHubAppKMS: parsed}, err
	case typeGitHubInstallations:
		parsed, err := parseGitHubInstallations(value)
		return Value{GitHubInstallations: parsed}, err
	case typeGoogleLogin:
		parsed, err := parseGoogleLogin(value)
		return Value{GoogleLogin: parsed}, err
	case typeGoogleServiceAccount:
		parsed, err := parseGoogleServiceAccount(value)
		return Value{GoogleServiceAccount: parsed}, err
	case typeAzureLogin:
		parsed, err := parseAzureLogin(value)
		return Value{AzureLogin: parsed}, err
	case typeAnthropicFederation:
		parsed, err := parseAnthropicFederation(value)
		return Value{AnthropicFederation: parsed}, err
	case typeSlackLogin:
		parsed, err := parseSlackLogin(value)
		return Value{SlackLogin: parsed}, err
	case typeUserData:
		parsed, err := parseUserData(value)
		return Value{UserData: parsed}, err
	default:
		return Value{}, fmt.Errorf("%w: %q is no type a minter reads", ErrMintStoredValue, secretType)
	}
}

func parseSlackLogin(value string) (SlackLoginValue, error) {
	refuse := func(why string) (SlackLoginValue, error) {
		return SlackLoginValue{}, fmt.Errorf("%w: decode Slack login secret: %s", ErrMintStoredValue, why)
	}
	var seed *slackLoginSecret
	if json.Unmarshal([]byte(value), &seed) != nil || seed == nil {
		return refuse("not a JSON object of its fields")
	}
	if why := walkKeys(json.NewDecoder(strings.NewReader(value)), slackLoginKeyRule); why != "" {
		return refuse(why)
	}
	if strings.TrimSpace(seed.ClientID) == "" || !strings.HasPrefix(seed.RefreshToken, "xoxe-") {
		return refuse("needs a client_id and a refresh_token starting with xoxe-")
	}
	if seed.TokenURL != slackUserTokenURL && seed.TokenURL != slackTokenURL {
		return refuse("token_url must be a supported Slack token endpoint")
	}
	got := SlackLoginValue{ClientID: seed.ClientID, TokenURL: seed.TokenURL, RefreshToken: seed.RefreshToken}
	if seed.Resource != nil && (json.Unmarshal(seed.Resource, &got.Resource) != nil || !strings.HasPrefix(got.Resource, "https://")) {
		return refuse("resource must start with https://")
	}
	if seed.ClientSecret != nil && (json.Unmarshal(seed.ClientSecret, &got.ClientSecret) != nil || strings.TrimSpace(got.ClientSecret) == "") {
		return refuse("client_secret must not be empty")
	}
	return got, nil
}

// parseGitHubApp is ParseValue for a github-app value. The JWT it signs proves the key signs
// and is thrown away: Mint signs its own, at its own clock's now.
func parseGitHubApp(value string) (GitHubAppValue, error) {
	var secret githubAppSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return GitHubAppValue{}, fmt.Errorf("%w: decode GitHub App secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	if !validGitHubAppID(secret.AppID) || secret.PrivateKey == "" {
		return GitHubAppValue{}, fmt.Errorf("%w: GitHub App secret needs an app_id and private_key", ErrMintStoredValue)
	}
	key, err := githubappjwt.ParseKey(secret.PrivateKey)
	if err != nil {
		return GitHubAppValue{}, fmt.Errorf("%w: parse GitHub App private key: %w", ErrMintStoredValue, err)
	}
	if _, err := githubappjwt.Sign(secret.AppID, key, time.Now()); err != nil {
		return GitHubAppValue{}, fmt.Errorf("%w: sign GitHub App JWT: %w", ErrMintStoredValue, err)
	}
	return GitHubAppValue{AppID: secret.AppID, Key: key}, nil
}

var githubAppKMSRule = &keyRule{keys: []string{"app_id", "kms_key_version"}}

var kmsKeyVersionPattern = regexp.MustCompile(`^projects/[A-Za-z0-9_-]+/locations/[A-Za-z0-9_-]+/keyRings/[A-Za-z0-9_-]+/cryptoKeys/[A-Za-z0-9_-]+/cryptoKeyVersions/[1-9][0-9]*$`)

// ValidKMSKeyVersion reports whether version is a Cloud KMS key version's full resource name, the
// form a github-app-kms value's kms_key_version must hold. The broker's binding of those secrets
// (BROKER_KMS_APP_SECRETS) is held to it too, so the binding never names a version no value can.
func ValidKMSKeyVersion(version string) bool {
	return kmsKeyVersionPattern.MatchString(version)
}

// parseGitHubAppKMS is ParseValue for a github-app-kms value. A value holding a private key is
// refused before anything else is read of it: the type exists so that no stored value holds the
// App's key, and a key written into one beside the version would be read by every reader of the
// secret while the minter signed with Cloud KMS alone. Its errors name no field's value, the key
// version's included, which a malformed value could make something else.
func parseGitHubAppKMS(value string) (GitHubAppKMSValue, error) {
	var secret githubAppKMSSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return GitHubAppKMSValue{}, fmt.Errorf("%w: decode GitHub App KMS secret: not one JSON object of app_id and kms_key_version", ErrMintStoredValue)
	}
	if secret.PrivateKey != nil {
		return GitHubAppKMSValue{}, fmt.Errorf("%w: a GitHub App KMS secret holds no private key: Cloud KMS holds the App's key, and the value names its key version alone", ErrMintStoredValue)
	}
	if why := walkKeys(json.NewDecoder(strings.NewReader(value)), githubAppKMSRule); why != "" {
		return GitHubAppKMSValue{}, fmt.Errorf("%w: GitHub App KMS secret holds app_id and kms_key_version alone, each as written, and each once: %s", ErrMintStoredValue, why)
	}
	if !validGitHubAppID(secret.AppID) || secret.KeyVersion == "" {
		return GitHubAppKMSValue{}, fmt.Errorf("%w: GitHub App KMS secret needs an app_id and a kms_key_version", ErrMintStoredValue)
	}
	if !ValidKMSKeyVersion(secret.KeyVersion) {
		return GitHubAppKMSValue{}, fmt.Errorf("%w: GitHub App KMS secret's kms_key_version is no Cloud KMS key version's name, projects/<project>/locations/<location>/keyRings/<key ring>/cryptoKeys/<key>/cryptoKeyVersions/<number>", ErrMintStoredValue)
	}
	return GitHubAppKMSValue{AppID: secret.AppID, KeyVersion: secret.KeyVersion}, nil
}

// validGitHubAppID reports whether id is a non-empty run of ASCII digits.
func validGitHubAppID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool { return r < '0' || r > '9' })
}

// parseGoogleLogin is ParseValue for a google-login value.
func parseGoogleLogin(value string) (GoogleLoginValue, error) {
	var secret googleLoginSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return GoogleLoginValue{}, fmt.Errorf("%w: decode Google login secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	if secret.Type != "authorized_user" || secret.ClientID == "" || secret.ClientSecret == "" || secret.RefreshToken == "" {
		return GoogleLoginValue{}, fmt.Errorf("%w: Google login secret must be an authorized_user credential", ErrMintStoredValue)
	}
	return GoogleLoginValue{ClientID: secret.ClientID, ClientSecret: secret.ClientSecret, RefreshToken: secret.RefreshToken}, nil
}

// parseGoogleServiceAccount is ParseValue for a google-service-account value.
func parseGoogleServiceAccount(value string) (GoogleServiceAccountValue, error) {
	var secret googleServiceAccountSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return GoogleServiceAccountValue{}, fmt.Errorf("%w: decode Google service account secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	if !ValidServiceAccountEmail(secret.ServiceAccount) {
		return GoogleServiceAccountValue{}, fmt.Errorf("%w: Google service account secret must name one <id>@<project>.iam.gserviceaccount.com account in service_account", ErrMintStoredValue)
	}
	return GoogleServiceAccountValue{ServiceAccount: secret.ServiceAccount}, nil
}

// parseAzureLogin is ParseValue for an azure-login value.
func parseAzureLogin(value string) (AzureLoginValue, error) {
	var secret azureLoginSecret
	if json.Unmarshal([]byte(value), &secret) != nil || strings.TrimSpace(secret.TenantID) == "" || strings.TrimSpace(secret.ClientID) == "" {
		return AzureLoginValue{}, fmt.Errorf("%w: Azure login secret must name tenant_id and client_id", ErrMintStoredValue)
	}
	return AzureLoginValue{TenantID: secret.TenantID, ClientID: secret.ClientID}, nil
}

// The shapes of an anthropic-federation value's Anthropic ids: the organization's UUID, and the
// tagged ids of a federation rule, a service account and a workspace, each its prefix and then
// ASCII letters and digits. A workspace_id of "default", which Anthropic still takes for the
// Default Workspace, is refused: Anthropic's reference names it deprecated and asks for the
// workspace's own wrkspc_ id.
var (
	anthropicOrganizationID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	anthropicRuleID         = regexp.MustCompile(`^fdrl_[A-Za-z0-9]+$`)
	anthropicServiceAccount = regexp.MustCompile(`^svac_[A-Za-z0-9]+$`)
	anthropicWorkspaceID    = regexp.MustCompile(`^wrkspc_[A-Za-z0-9]+$`)
)

// parseAnthropicFederation is ParseValue for an anthropic-federation value.
func parseAnthropicFederation(value string) (AnthropicFederationValue, error) {
	var secret anthropicFederationSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return AnthropicFederationValue{}, fmt.Errorf("%w: decode Anthropic federation secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	switch {
	case !anthropicOrganizationID.MatchString(secret.OrganizationID):
		return AnthropicFederationValue{}, fmt.Errorf("%w: Anthropic federation secret must name its organization's UUID in organization_id", ErrMintStoredValue)
	case !anthropicRuleID.MatchString(secret.FederationRuleID):
		return AnthropicFederationValue{}, fmt.Errorf("%w: Anthropic federation secret must name one fdrl_ rule in federation_rule_id", ErrMintStoredValue)
	case !anthropicServiceAccount.MatchString(secret.ServiceAccountID):
		return AnthropicFederationValue{}, fmt.Errorf("%w: Anthropic federation secret must name one svac_ service account in service_account_id", ErrMintStoredValue)
	case !ValidServiceAccountEmail(secret.ServiceAccount):
		return AnthropicFederationValue{}, fmt.Errorf("%w: Anthropic federation secret must name one <id>@<project>.iam.gserviceaccount.com account in service_account", ErrMintStoredValue)
	case secret.WorkspaceID != "" && !anthropicWorkspaceID.MatchString(secret.WorkspaceID):
		return AnthropicFederationValue{}, fmt.Errorf("%w: Anthropic federation secret's workspace_id, when it names one, is one wrkspc_ workspace", ErrMintStoredValue)
	}
	return AnthropicFederationValue{
		OrganizationID: secret.OrganizationID, FederationRuleID: secret.FederationRuleID,
		ServiceAccountID: secret.ServiceAccountID, ServiceAccount: secret.ServiceAccount, WorkspaceID: secret.WorkspaceID,
	}, nil
}

// userDataBucket is a Cloud Storage bucket name without dots: 3 to 63 lowercase letters, digits,
// hyphens and underscores, which starts and ends with a letter or a digit (Cloud Storage's bucket
// naming rules). It holds no quote, backslash or slash, so the name goes into the access
// boundary's condition and resource name as it is.
var userDataBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,61}[a-z0-9]$`)

// userDataDomain is a lowercase domain name of two labels or more, each 1 to 63 letters, digits
// and hyphens that starts and ends with a letter or a digit. It holds no quote or backslash, so a
// person's address in it goes into the access boundary's condition as it is.
var userDataDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// parseUserData is ParseValue for a userdata value.
func parseUserData(value string) (UserDataValue, error) {
	var secret userDataSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return UserDataValue{}, fmt.Errorf("%w: decode user data secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	switch {
	case !ValidServiceAccountEmail(secret.ServiceAccount):
		return UserDataValue{}, fmt.Errorf("%w: user data secret must name one <id>@<project>.iam.gserviceaccount.com account in service_account", ErrMintStoredValue)
	case !userDataBucket.MatchString(secret.Bucket):
		return UserDataValue{}, fmt.Errorf("%w: user data secret must name one Cloud Storage bucket, with no dot, in bucket", ErrMintStoredValue)
	case !userDataDomain.MatchString(secret.Domain):
		return UserDataValue{}, fmt.Errorf("%w: user data secret must name one lowercase domain in domain", ErrMintStoredValue)
	}
	return UserDataValue{ServiceAccount: secret.ServiceAccount, Bucket: secret.Bucket, Domain: secret.Domain}, nil
}
