package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

const googleSTSURL = "https://sts.googleapis.com/v1/token"

const userDataRole = "roles/storage.objectUser"

const (
	stsGrantType      = "urn:ietf:params:oauth:grant-type:token-exchange"
	stsAccessTokenURN = "urn:ietf:params:oauth:token-type:access_token"
)

var userDataLocalPart = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

func validUserDataPerson(person, domain string) bool {
	local, at, found := strings.Cut(person, "@")
	return found && at == domain && userDataLocalPart.MatchString(local)
}

func userDataPrefix(person string) string {
	return "users/" + person + "/"
}

func userDataCondition(bucket, person string) string {
	prefix := userDataPrefix(person)
	return "resource.name.startsWith('projects/_/buckets/" + bucket + "/objects/" + prefix + "') || " +
		"api.getAttribute('storage.googleapis.com/objectListPrefix', '').startsWith('" + prefix + "')"
}

// accessBoundary is a Credential Access Boundary as the token exchange's options field carries
// it (Google's "Downscope with Credential Access Boundaries").
type accessBoundary struct {
	AccessBoundary accessBoundaryRules `json:"accessBoundary"`
}

type accessBoundaryRules struct {
	AccessBoundaryRules []accessBoundaryRule `json:"accessBoundaryRules"`
}

type accessBoundaryRule struct {
	AvailableResource     string                `json:"availableResource"`
	AvailablePermissions  []string              `json:"availablePermissions"`
	AvailabilityCondition availabilityCondition `json:"availabilityCondition"`
}

type availabilityCondition struct {
	Expression string `json:"expression"`
}

func userDataBoundary(bucket, person string) string {
	boundary := accessBoundary{AccessBoundary: accessBoundaryRules{AccessBoundaryRules: []accessBoundaryRule{{
		AvailableResource:     "//storage.googleapis.com/projects/_/buckets/" + bucket,
		AvailablePermissions:  []string{"inRole:" + userDataRole},
		AvailabilityCondition: availabilityCondition{Expression: userDataCondition(bucket, person)},
	}}}}
	body, _ := json.Marshal(boundary)
	return string(body)
}

// stsAnswer is the Security Token Service's answer to a token exchange.
type stsAnswer struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

type UserData struct {
	IAMBaseURL string
	STSURL     string
	HTTP       *http.Client
	Source     oauth2.TokenSource
	Accounts   map[string]string
	Retry      *Retry
	Now        func() time.Time

	own OwnGoogleCredential
}

func (m *UserData) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	secret, err := m.userData(req)
	if err != nil {
		return Minted{}, err
	}
	source, err := ownSource(ctx, m.Source, &m.own)
	if err != nil {
		return Minted{}, err
	}
	mint := m.Retry.start(req.Type)
	whole, err := generateAccessToken(ctx, mint, m.HTTP, m.IAMBaseURL, source, secret.ServiceAccount, []string{GoogleCloudPlatformScope}, GoogleAccessTokenLifetime)
	if err != nil {
		return Minted{}, err
	}
	return m.exchange(ctx, mint, whole, userDataBoundary(secret.Bucket, req.Person))
}

func (m *UserData) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, err := m.userData(req); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}

func (m *UserData) userData(req MintRequest) (UserDataValue, error) {
	parsed, err := ParseValue(typeUserData, req.Value)
	if err != nil {
		return UserDataValue{}, err
	}
	secret := parsed.UserData
	if _, err := boundAccount(m.Accounts, req, secret.ServiceAccount); err != nil {
		return UserDataValue{}, err
	}
	if req.Person == "" {
		return UserDataValue{}, fmt.Errorf("%w: secret %s: the session acts for no person, and a user data token is a person's own", ErrMintRefused, req.named())
	}
	if !validUserDataPerson(req.Person, secret.Domain) {
		return UserDataValue{}, fmt.Errorf("%w: secret %s: the session's person is no lowercase address of %s that a prefix can name", ErrMintRefused, req.named(), secret.Domain)
	}
	return secret, nil
}
func (m *UserData) exchange(ctx context.Context, mint *mintRetry, whole Minted, boundary string) (Minted, error) {
	const what = "exchange Google token for a user data token"
	form := url.Values{
		"grant_type":           {stsGrantType},
		"subject_token_type":   {stsAccessTokenURN},
		"requested_token_type": {stsAccessTokenURN},
		"subject_token":        {whole.Value},
		"options":              {boundary},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.STSURL, googleSTSURL), strings.NewReader(form.Encode()))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: create user data token exchange: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	asked := now()
	payload, err := mintCall(mint, redirects.Refused(cmp.Or(m.HTTP, ownClient)), request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
	if err != nil {
		return Minted{}, err
	}
	var answer stsAnswer
	if json.Unmarshal(payload, &answer) != nil {
		return Minted{}, fmt.Errorf("%w: decode user data token exchange response: not a JSON object of its fields", ErrMintUpstream)
	}
	if answer.AccessToken == "" {
		return Minted{}, fmt.Errorf("%w: Google returned no user data token", ErrMintUpstream)
	}
	if answer.ExpiresIn < 0 {
		return Minted{}, fmt.Errorf("%w: Google returned a user data token with a negative lifetime", ErrMintUpstream)
	}
	lifetime := time.Hour
	if answer.ExpiresIn > 0 {
		lifetime = time.Duration(min(answer.ExpiresIn, int64(time.Hour/time.Second))) * time.Second
	}
	expires := asked.Add(lifetime)
	if !whole.Expires.IsZero() && whole.Expires.Before(expires) {
		expires = whole.Expires
	}
	return Minted{Value: answer.AccessToken, Expires: expires}, nil
}
