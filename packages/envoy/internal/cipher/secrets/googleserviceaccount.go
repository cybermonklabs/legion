package secrets

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const GoogleIAMCredentialsURL = "https://iamcredentials.googleapis.com"

const GoogleCloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

const GoogleAccessTokenLifetime = "3600s"

var googleServiceAccountEmail = regexp.MustCompile(`^[a-z0-9-]{6,30}@[a-z0-9-]+\.iam\.gserviceaccount\.com$`)

func ValidServiceAccountEmail(account string) bool {
	return googleServiceAccountEmail.MatchString(account)
}

var serviceAgent = regexp.MustCompile(`^service-(org-|folder-)?[0-9]+@|@gcp-sa-`)

func IsServiceAgent(account string) bool {
	return serviceAgent.MatchString(account)
}

type GoogleServiceAccount struct {
	BaseURL string
	HTTP    *http.Client
	Source  oauth2.TokenSource

	// MintSources supplies a fallback for standalone minters. Broker requests carry their own.
	MintSources map[string]string

	Retry *Retry

	own OwnGoogleCredential
}

type OwnGoogleCredential struct {
	mu     sync.Mutex
	source oauth2.TokenSource
}

var errNoOwnCredential = errors.New("the broker found no Google credentials of its own")

func (c *OwnGoogleCredential) Source(ctx context.Context) (oauth2.TokenSource, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.source != nil {
		return c.source, nil
	}
	source, err := google.DefaultTokenSource(context.WithoutCancel(ctx), GoogleCloudPlatformScope)
	if err != nil {
		return nil, errNoOwnCredential
	}
	c.source = source
	return source, nil
}

func (c *OwnGoogleCredential) Token() (*oauth2.Token, error) {
	source, err := c.Source(context.Background())
	if err != nil {
		return nil, err
	}
	token, err := source.Token()
	if err != nil {
		return nil, errors.New("the broker's own Google credentials gave no token")
	}
	return token, nil
}

func ownSource(ctx context.Context, set oauth2.TokenSource, own *OwnGoogleCredential) (oauth2.TokenSource, error) {
	if set != nil {
		return set, nil
	}
	source, err := own.Source(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMintUpstream, err)
	}
	return source, nil
}

// GenerateAccessTokenAnswer is IAM's generateAccessToken answer, which this minter and the group
// reader both read.
type GenerateAccessTokenAnswer struct {
	AccessToken string `json:"accessToken"`
	// ExpireTime is RFC 3339, as Google's generateAccessToken answers it.
	ExpireTime string `json:"expireTime"`
}

// GenerateAccessTokenRequest is one generateAccessToken body: the scopes the token carries and its
// lifetime. It is marshalled per call rather than concatenated into a string, because Scope can
// come from a secret's scopes tag, and a value that held a quote or a backslash would otherwise
// break the JSON instead of being refused by Google.
type GenerateAccessTokenRequest struct {
	Scope    []string `json:"scope"`
	Lifetime string   `json:"lifetime"`
}

// boundAccount is the account the deployment binds to the stored secret req reads
// (MintRequest.BoundAccount), refused where it binds none, or another than stored, the one the
// stored value names.
func boundAccount(req MintRequest, stored string) (string, error) {
	if req.BoundAccount == "" {
		return "", fmt.Errorf("%w: secret %s: the deployment binds no Google service account to %s", ErrMintNotBound, req.named(), req.Source)
	}
	if req.BoundAccount != stored {
		return "", fmt.Errorf("%w: secret %s: the deployment binds %s to %s, which its stored value does not name", ErrMintNotBound, req.named(), req.Source, req.BoundAccount)
	}
	return req.BoundAccount, nil
}

func (m *GoogleServiceAccount) mintSource(req MintRequest) string {
	return cmp.Or(req.GoogleMintSource, m.MintSources[req.Name])
}

func (m *GoogleServiceAccount) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	secret, err := m.serviceAccount(req)
	if err != nil {
		return Minted{}, err
	}
	source, err := ownSource(ctx, m.Source, &m.own)
	if err != nil {
		return Minted{}, err
	}
	mint := m.Retry.start(req.Type)
	if account := m.mintSource(req); account != "" {
		credential, err := generateAccessToken(ctx, mint, m.HTTP, m.BaseURL, source, account, []string{GoogleCloudPlatformScope}, "300s")
		if err != nil {
			return Minted{}, fmt.Errorf("obtain the configured Google minting source: %w", err)
		}
		source = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: credential.Value, Expiry: credential.Expires})
	}
	scopes := req.GoogleScopes
	if len(scopes) == 0 {
		scopes = []string{GoogleCloudPlatformScope}
	}
	return generateAccessToken(ctx, mint, m.HTTP, m.BaseURL, source, secret.ServiceAccount, scopes, GoogleAccessTokenLifetime)
}

func generateAccessToken(ctx context.Context, mint *mintRetry, client *http.Client, base string, source oauth2.TokenSource, account string, scopes []string, lifetime string) (Minted, error) {
	const what = "mint Google service account token"
	own, err := source.Token()
	if err != nil {
		return Minted{}, fmt.Errorf("%w: the broker's own Google credentials gave no token", ErrMintUpstream)
	}
	endpoint := cmp.Or(base, GoogleIAMCredentialsURL) +
		"/v1/projects/-/serviceAccounts/" + url.PathEscape(account) + ":generateAccessToken"
	body, _ := json.Marshal(GenerateAccessTokenRequest{Scope: scopes, Lifetime: lifetime})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: create Google service account token request: %w", ErrMintUpstream, err)
	}
	own.SetAuthHeader(request)
	request.Header.Set("Content-Type", "application/json")
	payload, err := mintCall(mint, client, request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
	if err != nil {
		return Minted{}, err
	}
	var token GenerateAccessTokenAnswer
	if json.Unmarshal(payload, &token) != nil {
		return Minted{}, fmt.Errorf("%w: decode Google service account token response: not a JSON object of its fields", ErrMintUpstream)
	}
	if token.AccessToken == "" {
		return Minted{}, fmt.Errorf("%w: Google returned no access token", ErrMintUpstream)
	}
	minted := Minted{Value: token.AccessToken}
	if expires, err := time.Parse(time.RFC3339, token.ExpireTime); err == nil {
		minted.Expires = expires
	}
	return minted, nil
}

// Metadata is what Mint would release for req without minting it: the refusals Mint makes before
// it resolves any credential, of a stored value the decoder does not read and of a secret the
// deployment binds to no account or to another one than the stored value names (boundAccount).
// The release is one bare access token, so it answers nothing else, and asks Google nothing.
func (m *GoogleServiceAccount) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, err := m.serviceAccount(req); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}

// serviceAccount is the opening Mint and Metadata share: req's stored service account
// (ParseValue), held to the account the deployment binds to its secret (boundAccount), with each
// refusal either makes before any credential is resolved.
func (m *GoogleServiceAccount) serviceAccount(req MintRequest) (GoogleServiceAccountValue, error) {
	parsed, err := ParseValue(typeGoogleServiceAccount, req.Value)
	if err != nil {
		return GoogleServiceAccountValue{}, err
	}
	if _, err := boundAccount(req, parsed.GoogleServiceAccount.ServiceAccount); err != nil {
		return GoogleServiceAccountValue{}, err
	}
	if m.mintSource(req) != "" && req.NameAccount != parsed.GoogleServiceAccount.ServiceAccount {
		return GoogleServiceAccountValue{}, fmt.Errorf("%w: the profile's minting source is not configured for its target", ErrMintNotBound)
	}
	return parsed.GoogleServiceAccount, nil
}
