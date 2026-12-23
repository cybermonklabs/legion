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

	"github.com/sjawhar/envoy/internal/redirects"
)

// googleSTSURL is Google's Security Token Service token endpoint, where the userdata minter
// trades a service account's access token for one a Credential Access Boundary narrows.
const googleSTSURL = "https://sts.googleapis.com/v1/token"

// userDataRole is the one predefined role a userdata token's access boundary makes available:
// read, write, list and delete objects, and nothing on the bucket itself.
const userDataRole = "roles/storage.objectUser"

// The token exchange's fixed fields (RFC 8693, as Google's Security Token Service takes them for
// a downscoped token): an access token in, an access token out.
const (
	stsGrantType      = "urn:ietf:params:oauth:grant-type:token-exchange"
	stsAccessTokenURN = "urn:ietf:params:oauth:token-type:access_token"
)

// userDataLocalPart is the part before the @ of a person's address the minter downscopes for: a
// lowercase letter or digit, then lowercase letters, digits, dots, underscores and hyphens. With
// the secret's domain (userDataDomain) after the @, the address holds no quote, backslash or
// slash, so it goes into the access boundary's condition as it is and can neither end the
// condition's string nor reach past the person's prefix.
var userDataLocalPart = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// validUserDataPerson reports whether person is an address of domain the userdata minter mints
// for: userDataLocalPart, an @, and domain itself.
func validUserDataPerson(person, domain string) bool {
	local, at, found := strings.Cut(person, "@")
	return found && at == domain && userDataLocalPart.MatchString(local)
}

// userDataPrefix is the prefix of person's objects in a userdata secret's bucket: users/, the
// person's address, and a slash, so no person's prefix is the start of another's.
func userDataPrefix(person string) string {
	return "users/" + person + "/"
}

// userDataCondition is the condition of a userdata token's access boundary for person in bucket:
// an object under the person's prefix, or a list that names that prefix. A list with no prefix,
// or with another person's, meets neither half. Both are written from person and bucket as they
// are, so person must be one validUserDataPerson accepts and bucket one userDataBucket matches,
// which hold them to characters a CEL string takes as they are: Mint checks both, the bucket in
// ParseValue, before it writes a boundary.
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

// userDataBoundary is the access boundary of person's token in bucket, as the JSON the token
// exchange's options field carries: one rule, on the bucket, that makes userDataRole available
// under userDataCondition, which says what person and bucket must be.
func userDataBoundary(bucket, person string) string {
	boundary := accessBoundary{AccessBoundary: accessBoundaryRules{AccessBoundaryRules: []accessBoundaryRule{{
		AvailableResource:     "//storage.googleapis.com/projects/_/buckets/" + bucket,
		AvailablePermissions:  []string{"inRole:" + userDataRole},
		AvailabilityCondition: availabilityCondition{Expression: userDataCondition(bucket, person)},
	}}}}
	// Marshalling structs of strings cannot fail, so its error is dropped.
	body, _ := json.Marshal(boundary)
	return string(body)
}

// stsAnswer is the Security Token Service's answer to a token exchange.
type stsAnswer struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

// UserData mints a person's own token for a userdata secret: a Google access token of the one
// service account the deployment binds to the secret (Accounts), as GoogleServiceAccount mints
// one, traded at Google's Security Token Service for a token whose Credential Access Boundary
// holds it to the prefix of the person the releasing session acts for (MintRequest.Person) in the
// bucket the secret's stored value names (userDataBoundary). The service account holds the whole
// prefix of every person; the boundary is what gives each person their own alone, and it is
// written from the session's person and never from anything the session sends.
//
// A request with no person is refused: a service's pod and a machine's own session have no
// prefix. So is a person whose address is not of the stored value's domain, or holds a character
// validUserDataPerson refuses, before any call. The account is held to the binding as the
// google-service-account minter holds it (boundAccount), since the broker may mint for every
// account it is bound to. IAMBaseURL, STSURL and HTTP let tests replace the two endpoints and
// their transport, HTTP being ownClient when nil, on which the exchange follows no redirect
// either way (exchange); Now lets them fix the clock an exchange's expires_in is counted from.
//
// The token lasts no longer than the account token and at most one hour
// (GoogleAccessTokenLifetime), regardless of the grant's lifetime. Each release mints a new token.
type UserData struct {
	IAMBaseURL string
	STSURL     string
	HTTP       *http.Client
	// Source is the broker's own Google credential, the identity that must hold
	// iam.serviceAccounts.getAccessToken on the bound account. Nil means Google's application
	// default credentials, found on the first mint that needs them and kept (OwnGoogleCredential).
	Source oauth2.TokenSource
	// Accounts is the deployment's binding of each userdata secret to the one account it may mint
	// for, keyed by the stored secret's policy name (MintRequest.Source), from
	// BROKER_SERVICE_ACCOUNT_SECRETS. A secret it binds to none mints nothing (ErrMintNotBound).
	Accounts map[string]string
	// Retry is the policy both calls are retried under, and the budget they draw from; nil makes
	// one attempt of each.
	Retry *Retry
	Now   func() time.Time

	own OwnGoogleCredential
}

// Mint returns the bare downscoped token for req.Person, and when it stops working. Its checks
// come before any credential is resolved and before any call: the stored value (ParseValue), the
// binding (boundAccount), and the person, which must be one validUserDataPerson accepts for the
// stored domain. No error holds the stored value, a token or an upstream's answer, and every
// error wraps ErrMintStoredValue, ErrMintNotBound, ErrMintRefused or ErrMintUpstream.
//
// The receiver is a pointer because a mint that resolves the broker's own credentials keeps them
// on it (ownSource), which a copy would throw away.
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
	whole, err := generateAccessToken(ctx, mint, m.HTTP, m.IAMBaseURL, source, secret.ServiceAccount, []string{GoogleCloudPlatformScope})
	if err != nil {
		return Minted{}, err
	}
	return m.exchange(ctx, mint, whole, userDataBoundary(secret.Bucket, req.Person))
}

// Metadata is what Mint would release for req without minting it: the refusals Mint makes before
// it resolves any credential, of the stored value, the binding and the person (userData). The
// release is one bare access token, so it answers nothing else, and asks Google nothing.
func (m *UserData) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, err := m.userData(req); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}

// userData is the opening Mint and Metadata share: req's stored value (ParseValue), held to the
// account the deployment binds to its secret (boundAccount), and the person the boundary is
// written for, with each refusal either makes before any credential is resolved.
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

// exchange trades whole, the service account's token, at the Security Token Service for one that
// boundary narrows. It follows no redirect (redirects.Refused): the request's body carries whole,
// which reaches every person's prefix, and net/http sends a body again to wherever a 307 or a 308
// points. Its expiry is counted from before the exchange, so a slow answer cannot extend it,
// and is bounded by the account token's end and one hour even when an expiry field is absent.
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
		// Bound seconds before converting them to nanoseconds, which could otherwise overflow.
		lifetime = time.Duration(min(answer.ExpiresIn, int64(time.Hour/time.Second))) * time.Second
	}
	expires := asked.Add(lifetime)
	if !whole.Expires.IsZero() && whole.Expires.Before(expires) {
		expires = whole.Expires
	}
	return Minted{Value: answer.AccessToken, Expires: expires}, nil
}
