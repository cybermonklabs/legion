package secrets

import (
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubappjwt"
)

const (
	typeGitHubApp            = "github-app"
	typeGitHubAppKMS         = "github-app-kms"
	typeGitHubInstallations  = "github-installations"
	typeGoogleLogin          = "google-login"
	typeGoogleServiceAccount = "google-service-account"
	typeGoogleSession        = "google-session"
	typeAzureLogin           = "azure-login"
	typeAnthropicFederation  = "anthropic-federation"
	typeTailscaleFederation  = "tailscale-federation"
	typeSlackLogin           = "slack-login"
	typeUserData             = "userdata"
)

type Value struct {
	GitHubApp            GitHubAppValue
	GitHubAppKMS         GitHubAppKMSValue
	GitHubInstallations  GitHubInstallationsValue
	GoogleLogin          GoogleLoginValue
	GoogleServiceAccount GoogleServiceAccountValue
	GoogleSession        GoogleSessionValue
	AzureLogin           AzureLoginValue
	AnthropicFederation  AnthropicFederationValue
	TailscaleFederation  TailscaleFederationValue
	SlackLogin           SlackLoginValue
	UserData             UserDataValue
}

type GitHubAppValue struct {
	AppID string
	Key   *rsa.PrivateKey
}

type GitHubAppKMSValue struct {
	AppID      string
	KeyVersion string
}

type GoogleLoginValue struct {
	ClientID     string
	ClientSecret string
	RefreshToken string
}

type GoogleServiceAccountValue struct {
	ServiceAccount string
}

type GoogleSessionValue struct {
	KeyVersion string              `json:"kms_key_version"`
	Issuer     string              `json:"issuer"`
	Audience   string              `json:"audience"`
	Kid        string              `json:"kid"`
	Accounts   map[string][]string `json:"accounts"`
}

type AzureLoginValue struct {
	TenantID string
	ClientID string
}

type AnthropicFederationValue struct {
	OrganizationID   string
	FederationRuleID string
	ServiceAccountID string
	ServiceAccount   string
	WorkspaceID      string
}

type TailscaleFederationValue struct {
	ClientID string
}

type SlackLoginValue struct{ ClientID, TokenURL, Resource, RefreshToken, ClientSecret string }

const (
	slackUserTokenURL = "https://slack.com/api/oauth.v2.user.access"
	slackTokenURL     = "https://slack.com/api/oauth.v2.access"
)

var slackLoginKeyRule = &keyRule{keys: []string{"client_id", "token_url", "resource", "refresh_token", "client_secret"}}

type UserDataValue struct {
	ServiceAccount string
	Bucket         string
	Domain         string
}

// githubAppSecret, githubAppKMSSecret, googleLoginSecret, googleServiceAccountSecret,
// azureLoginSecret, anthropicFederationSecret, tailscaleFederationSecret, slackLoginSecret and
// userDataSecret are the JSON objects each type stores, as ParseValue decodes them.
// githubAppKMSSecret's PrivateKey is read only to refuse a value that holds one, under its name in
// any case, as encoding/json matches a field.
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
	tailscaleFederationSecret struct {
		ClientID string `json:"client_id"`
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
	case typeGoogleSession:
		parsed, err := parseGoogleSession(value)
		return Value{GoogleSession: parsed}, err
	case typeAzureLogin:
		parsed, err := parseAzureLogin(value)
		return Value{AzureLogin: parsed}, err
	case typeAnthropicFederation:
		parsed, err := parseAnthropicFederation(value)
		return Value{AnthropicFederation: parsed}, err
	case typeTailscaleFederation:
		parsed, err := parseTailscaleFederation(value)
		return Value{TailscaleFederation: parsed}, err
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

func ValidKMSKeyVersion(version string) bool {
	return kmsKeyVersionPattern.MatchString(version)
}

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

func validGitHubAppID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool { return r < '0' || r > '9' })
}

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

// GoogleSessionVMAccountPrefix begins the account slug of a VM: the Cloud project of the
// verified Compute Engine credential follows it. The broker builds the slug with it
// (requests.Machine.googleSessionRuntime) and googleSessionAccount admits it: a slug built to a
// rule the stored policy does not admit refuses every release, and names neither side in saying so.
const GoogleSessionVMAccountPrefix = "dev-box-"

var (
	googleSessionRule = &keyRule{keys: []string{"kms_key_version", "issuer", "audience", "kid", "accounts"}}
	// googleSessionAccount is the grammar of one account slug a stored value may list: a VM's
	// project under GoogleSessionVMAccountPrefix, or a Legion worker pod's Kubernetes service
	// account name.
	googleSessionAccount = regexp.MustCompile(`^(` + GoogleSessionVMAccountPrefix + `[a-z0-9]+(-[a-z0-9]+)*|legion-[a-z0-9]+(-[a-z0-9]+)*-worker)$`)
	// googleSessionService is the grammar of a broker service a stored value lists accounts for.
	// It is googleSessionOwner itself rather than a copy of it, and on purpose: a session that
	// acts for no person is minted an assertion owned by its service's own name (googlesession.go),
	// so a service name this admitted and that refused could be listed and never minted for.
	googleSessionService = googleSessionOwner
)

func parseGoogleSession(value string) (GoogleSessionValue, error) {
	refuse := func(why string) (GoogleSessionValue, error) {
		return GoogleSessionValue{}, fmt.Errorf("%w: decode Google session secret: %s", ErrMintStoredValue, why)
	}
	var parsed GoogleSessionValue
	if json.Unmarshal([]byte(value), &parsed) != nil {
		return refuse("expected one JSON object of kms_key_version, issuer, audience, kid and accounts")
	}
	if why := walkKeys(json.NewDecoder(strings.NewReader(value)), googleSessionRule); why != "" {
		return refuse(why)
	}
	if !ValidKMSKeyVersion(parsed.KeyVersion) {
		return refuse("kms_key_version must be a full Cloud KMS key version name")
	}
	issuer, err := url.Parse(parsed.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.ForceQuery || strings.Contains(parsed.Issuer, "#") {
		return refuse("issuer must be an HTTPS URL without user information, a query or a fragment")
	}
	if strings.TrimSpace(parsed.Audience) == "" || strings.TrimSpace(parsed.Kid) == "" {
		return refuse("audience and kid must both be set")
	}
	if len(parsed.Accounts) == 0 {
		return refuse("accounts must list the Google account slugs of at least one broker service")
	}
	for service, accounts := range parsed.Accounts {
		if !googleSessionService.MatchString(service) || len(accounts) == 0 {
			return refuse("accounts must give each broker service a nonempty list of account slugs")
		}
		for _, account := range accounts {
			if !googleSessionAccount.MatchString(account) {
				return refuse("account slugs must be " + GoogleSessionVMAccountPrefix + "<project> or legion-<project>-worker")
			}
		}
	}
	return parsed, nil
}

func parseAzureLogin(value string) (AzureLoginValue, error) {
	var secret azureLoginSecret
	if json.Unmarshal([]byte(value), &secret) != nil || strings.TrimSpace(secret.TenantID) == "" || strings.TrimSpace(secret.ClientID) == "" {
		return AzureLoginValue{}, fmt.Errorf("%w: Azure login secret must name tenant_id and client_id", ErrMintStoredValue)
	}
	return AzureLoginValue{TenantID: secret.TenantID, ClientID: secret.ClientID}, nil
}

var (
	anthropicOrganizationID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	anthropicRuleID         = regexp.MustCompile(`^fdrl_[A-Za-z0-9]+$`)
	anthropicServiceAccount = regexp.MustCompile(`^svac_[A-Za-z0-9]+$`)
	anthropicWorkspaceID    = regexp.MustCompile(`^wrkspc_[A-Za-z0-9]+$`)
)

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

var (
	tailscaleFederationRule = &keyRule{keys: []string{"client_id"}}
	tailscaleClientID       = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// tailscaleKeyPrefix opens each secret Tailscale issues, an OAuth client's among them:
// https://tailscale.com/docs/reference/key-prefixes
const tailscaleKeyPrefix = "tskey-"

func ValidTailscaleClientID(id string) bool {
	return tailscaleClientID.MatchString(id) && !strings.HasPrefix(id, tailscaleKeyPrefix)
}

func parseTailscaleFederation(value string) (TailscaleFederationValue, error) {
	var secret tailscaleFederationSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return TailscaleFederationValue{}, fmt.Errorf("%w: decode Tailscale federation secret: not one JSON object of client_id", ErrMintStoredValue)
	}
	if why := walkKeys(json.NewDecoder(strings.NewReader(value)), tailscaleFederationRule); why != "" {
		return TailscaleFederationValue{}, fmt.Errorf("%w: Tailscale federation secret holds client_id alone, as written, and once: %s", ErrMintStoredValue, why)
	}
	if !ValidTailscaleClientID(secret.ClientID) {
		return TailscaleFederationValue{}, fmt.Errorf("%w: Tailscale federation secret must name its federated identity's client id, which is no tskey- key, in client_id", ErrMintStoredValue)
	}
	return TailscaleFederationValue{ClientID: secret.ClientID}, nil
}

var userDataBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,61}[a-z0-9]$`)

var userDataDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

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
