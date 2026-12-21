package secrets

import (
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/url"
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

// SlackLoginValue is a slack-login secret's value: one Slack OAuth sign-in as it was made, the
// seed of the refresh chain the broker keeps beside it (SlackLogin). ClientID is the OAuth client
// the sign-in was made with, and ClientSecret its secret, empty for a client that signed in with
// PKCE and refreshes with none. TokenURL is the Slack method the chain is refreshed at, and
// Resource the RFC 8707 resource the sign-in asked for, which each refresh asks for again, empty
// for none. RefreshToken is the sign-in's refresh token, and AccessToken the access token handed
// over with it, which lasts until Expires; a value that names no access token leaves both zero,
// and its first release refreshes. TeamID is the Slack workspace the sign-in was made in and
// UserID the Slack user who made it, each an id of Slack's (SlackID): the broker serves the
// sign-in only in a workspace its deployment expects (SlackLogin.Teams), and `agent-secrets secret
// show` names the user, so the owner can tell whose Slack account the secret holds.
type SlackLoginValue struct {
	ClientID     string
	ClientSecret string
	TokenURL     string
	Resource     string
	RefreshToken string
	AccessToken  string
	Expires      time.Time
	TeamID       string
	UserID       string
}

// githubAppSecret, githubAppKMSSecret, googleLoginSecret, googleServiceAccountSecret,
// azureLoginSecret, anthropicFederationSecret and slackLoginSecret are the JSON objects each type
// stores, as ParseValue decodes them. githubAppKMSSecret's PrivateKey is read only to refuse a
// value that holds one, under its name in any case, as encoding/json matches a field.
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
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret,omitempty"`
		TokenURL     string `json:"token_url"`
		Resource     string `json:"resource,omitempty"`
		RefreshToken string `json:"refresh_token"`
		AccessToken  string `json:"access_token,omitempty"`
		ExpiresAt    string `json:"expires_at,omitempty"`
		TeamID       string `json:"team_id"`
		UserID       string `json:"user_id"`
	}
)

// ParseValue is the one reader of a type secret's stored value: it decodes value as type stores
// it and refuses every value that type's minter cannot mint from. The seven minters call it
// before anything else they do with the value, and agent-secrets calls it before it writes one,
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
//   - slack-login: a JSON object naming a client_id, a token_url that is a method under
//     https://slack.com/api/, a refresh_token, and the team_id and user_id of the Slack workspace
//     and user the sign-in was made in and by, each an id of Slack's (SlackID), with an
//     access_token and its expires_at, an RFC 3339 time, together or not at all, a resource that is
//     an absolute https URL when it names one, and a client_secret when the client has one.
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
	default:
		return Value{}, fmt.Errorf("%w: %q is no type a minter reads", ErrMintStoredValue, secretType)
	}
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

// parseSlackLogin is ParseValue for a slack-login value. The token_url is held to Slack's Web
// API, https://slack.com/api/<method>: each refresh posts the chain's refresh token there, so a
// value naming another host would have the broker send a credential, in a request of the
// writer's choosing, wherever the value says.
func parseSlackLogin(value string) (SlackLoginValue, error) {
	var secret slackLoginSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return SlackLoginValue{}, fmt.Errorf("%w: decode Slack login secret: not a JSON object of its fields", ErrMintStoredValue)
	}
	if strings.TrimSpace(secret.ClientID) == "" || secret.TokenURL == "" || strings.TrimSpace(secret.RefreshToken) == "" {
		return SlackLoginValue{}, fmt.Errorf("%w: Slack login secret needs a client_id, a token_url and a refresh_token", ErrMintStoredValue)
	}
	if !slackMethod(secret.TokenURL) {
		return SlackLoginValue{}, fmt.Errorf("%w: Slack login secret's token_url must be a method of https://slack.com/api/", ErrMintStoredValue)
	}
	if !SlackID(secret.TeamID) || !SlackID(secret.UserID) {
		return SlackLoginValue{}, fmt.Errorf("%w: Slack login secret needs the team_id and user_id of the Slack workspace and user it was made in, each an id of Slack's: a capital letter, then capital letters and digits", ErrMintStoredValue)
	}
	var expires time.Time
	if secret.AccessToken != "" || secret.ExpiresAt != "" {
		parsed, err := time.Parse(time.RFC3339, secret.ExpiresAt)
		if secret.AccessToken == "" || err != nil {
			return SlackLoginValue{}, fmt.Errorf("%w: Slack login secret names an access_token and its expires_at, an RFC 3339 time, together or not at all", ErrMintStoredValue)
		}
		expires = parsed
	}
	if resource, err := url.Parse(secret.Resource); secret.Resource != "" && (err != nil || resource.Scheme != "https" || resource.Host == "" || resource.User != nil) {
		return SlackLoginValue{}, fmt.Errorf("%w: Slack login secret's resource, when it names one, is an absolute https URL", ErrMintStoredValue)
	}
	return SlackLoginValue{
		ClientID: secret.ClientID, ClientSecret: secret.ClientSecret, TokenURL: secret.TokenURL, Resource: secret.Resource,
		RefreshToken: secret.RefreshToken, AccessToken: secret.AccessToken, Expires: expires, TeamID: secret.TeamID, UserID: secret.UserID,
	}, nil
}

// SlackID reports whether id has the shape of Slack's ids of workspaces and users, such as
// T012AB3C4 and U012AB3C4: a capital letter, then one to 31 capital letters and digits. It is
// what a value's team_id and user_id hold, and what BROKER_SLACK_TEAMS lists, so either can be
// printed and compared as it is.
func SlackID(id string) bool {
	if len(id) < 2 || len(id) > 32 || id[0] < 'A' || id[0] > 'Z' {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '0' || r > '9') })
}

// slackMethod reports whether raw is a method of Slack's Web API: https://slack.com/api/ and a
// method's name, with no credentials, query or fragment.
func slackMethod(raw string) bool {
	method, err := url.Parse(raw)
	return err == nil && method.Scheme == "https" && method.Host == "slack.com" && method.User == nil &&
		strings.HasPrefix(method.Path, "/api/") && len(method.Path) > len("/api/") && method.RawQuery == "" && method.Fragment == ""
}

// EncodeSlackLogin is the stored value of the sign-in v, in the form ParseValue reads, which it
// refuses in ParseValue's words where ParseValue would: what agent-secrets stores for a sign-in it
// made. The expiry is written in UTC to the second, as RFC 3339 holds it.
func EncodeSlackLogin(v SlackLoginValue) (string, error) {
	secret := slackLoginSecret{
		ClientID: v.ClientID, ClientSecret: v.ClientSecret, TokenURL: v.TokenURL, Resource: v.Resource,
		RefreshToken: v.RefreshToken, AccessToken: v.AccessToken, TeamID: v.TeamID, UserID: v.UserID,
	}
	if v.AccessToken != "" {
		secret.ExpiresAt = v.Expires.UTC().Format(time.RFC3339)
	}
	encoded, err := json.Marshal(secret)
	if err != nil {
		return "", fmt.Errorf("%w: encode Slack login secret", ErrMintStoredValue)
	}
	if _, err := parseSlackLogin(string(encoded)); err != nil {
		return "", err
	}
	return string(encoded), nil
}
