package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oauthrefusal"
)

const (
	googleTokenURL     = "https://oauth2.googleapis.com/token"
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	googleScopePrefix  = "https://www.googleapis.com/auth/"
)

type GoogleLogin struct {
	TokenURL     string
	TokenInfoURL string
	HTTP         *http.Client
	Now          func() time.Time
	Retry        *Retry
}

type googleTokenResponse struct {
	AccessToken string `json:"access_token"`
	// ExpiresIn is how many seconds from now Google's answer says the access token lasts. An
	// answer that carries none leaves it zero, and the token is minted with no expiry: the
	// proxy then holds it as it holds a stored value, for ten minutes from its read.
	ExpiresIn int64 `json:"expires_in"`
}

// googleTokenInfo is the part of tokeninfo's answer the declared check reads: the token's granted
// scopes, separated by spaces, and the account it acts as, which tokeninfo names only for a token
// that carries an email scope.
type googleTokenInfo struct {
	Scope string `json:"scope"`
	Email string `json:"email"`
}

var googleScopeAliases = map[string]string{"email": "userinfo.email", "profile": "userinfo.profile"}

const googleOpenIDScope = "openid"

type googleTokenError struct {
	Code    string `json:"error"`
	Subtype string `json:"error_subtype"`
}

var googleReauthSubtypes = map[string]bool{"invalid_rapt": true, "rapt_required": true}

func googleSubtype(subtype string) string {
	if googleReauthSubtypes[subtype] {
		return subtype
	}
	return "unknown"
}

func (m GoogleLogin) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, err := ParseValue(typeGoogleLogin, req.Value); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}
func (m GoogleLogin) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	const what = "refresh Google login"
	parsed, err := ParseValue(typeGoogleLogin, req.Value)
	if err != nil {
		return Minted{}, err
	}
	secret := parsed.GoogleLogin
	endpoint := cmp.Or(m.TokenURL, googleTokenURL)
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {secret.RefreshToken},
		"client_id":     {secret.ClientID},
		"client_secret": {secret.ClientSecret},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: create Google token request: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	asked := now()
	share := m.Retry.start(req.Type)
	payload, err := mintCall(share, m.HTTP, request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
	if status := (*mintStatusError)(nil); errors.As(err, &status) && oauthrefusal.Refuses(status.code) {
		var tokenError googleTokenError
		if json.Unmarshal(payload, &tokenError) == nil && tokenError.Code == "invalid_grant" {
			if tokenError.Subtype != "" {
				return Minted{}, withAttempts(fmt.Errorf("%w: Google login needs a new sign-in: invalid_grant (%s)", ErrMintRefused, googleSubtype(tokenError.Subtype)), err)
			}
			return Minted{}, withAttempts(fmt.Errorf("%w: Google login needs a new sign-in: invalid_grant", ErrMintRefused), err)
		}
	}
	if err != nil {
		return Minted{}, err
	}
	var token googleTokenResponse
	if json.Unmarshal(payload, &token) != nil {
		return Minted{}, fmt.Errorf("%w: decode Google token response: not a JSON object of its fields", ErrMintUpstream)
	}
	if token.AccessToken == "" {
		return Minted{}, fmt.Errorf("%w: Google returned no access token", ErrMintUpstream)
	}
	minted := Minted{Value: token.AccessToken}
	if token.ExpiresIn > 0 {
		minted.Expires = asked.Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	if len(req.GoogleScopes) > 0 {
		if err := m.checkDeclared(ctx, share, req, token.AccessToken); err != nil {
			return Minted{}, err
		}
	}
	return minted, nil
}

func (m GoogleLogin) checkDeclared(ctx context.Context, share *mintRetry, req MintRequest, token string) error {
	const what = "read a minted Google token's scopes and account"
	form := url.Values{"access_token": {token}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.TokenInfoURL, googleTokenInfoURL), strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%w: create Google tokeninfo request: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	payload, err := mintCall(share, m.HTTP, request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
	if status := (*mintStatusError)(nil); errors.As(err, &status) {
		return withAttempts(fmt.Errorf("%w: %s: Google's tokeninfo answered %d for the token it had just minted", ErrMintUpstream, what, status.code), err)
	}
	if err != nil {
		return err
	}
	var info googleTokenInfo
	if json.Unmarshal(payload, &info) != nil {
		return fmt.Errorf("%w: %s: tokeninfo's answer is not a JSON object of its fields", ErrMintUpstream, what)
	}
	granted := map[string]bool{}
	for _, scope := range strings.Fields(info.Scope) {
		name := strings.TrimPrefix(scope, googleScopePrefix)
		granted[cmp.Or(googleScopeAliases[name], name)] = true
	}
	declared := map[string]bool{}
	for _, scope := range req.GoogleScopes {
		declared[strings.TrimPrefix(scope, googleScopePrefix)] = true
	}
	if (declared["userinfo.email"] || declared["userinfo.profile"]) && !declared[googleOpenIDScope] {
		delete(granted, googleOpenIDScope)
	}
	var extra, missing []string
	for name := range granted {
		if !declared[name] {
			extra = append(extra, name)
		}
	}
	for name := range declared {
		if !granted[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(extra)
	slices.Sort(missing)
	var faults []string
	if len(extra) > 0 {
		faults = append(faults, "it carries "+strings.Join(extra, ", ")+" beyond the declared scopes")
	}
	if len(missing) > 0 {
		faults = append(faults, "it lacks "+strings.Join(missing, ", "))
	}
	switch account := strings.ToLower(info.Email); {
	case account == "":
		faults = append(faults, "tokeninfo names no account for it, so it cannot be shown to act as "+req.Owner)
	case account != req.Owner:
		faults = append(faults, "it acts as "+account+", not as the owner "+req.Owner)
	}
	if len(faults) > 0 {
		return fmt.Errorf("%w: Google login %s minted a token %s; its owner signs in again, consenting for exactly %s", ErrMintRefused, req.named(), strings.Join(faults, ", and "), strings.Join(slices.Sorted(maps.Keys(declared)), " "))
	}
	return nil
}
