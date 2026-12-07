package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

const googleTokenURL = "https://oauth2.googleapis.com/token"

// GoogleLogin exchanges the refresh token in a google-login secret for a Google access token.
// TokenURL and HTTP let tests replace Google's token endpoint and its transport, and Now the
// clock the minted token's expiry is measured from, as GitHubApp has. Retry is the policy the
// refresh is retried under, and the process-wide budget it draws from, as GitHubApp's is; nil
// makes one attempt.
type GoogleLogin struct {
	TokenURL string
	HTTP     *http.Client
	Now      func() time.Time
	Retry    *Retry
}

type googleTokenResponse struct {
	AccessToken string `json:"access_token"`
	// ExpiresIn is how many seconds from now Google's answer says the access token lasts. An
	// answer that carries none leaves it zero, and the token is minted with no expiry: the
	// proxy then holds it until the policy's own reread replaces it.
	ExpiresIn int64 `json:"expires_in"`
}

type googleTokenError struct {
	Code    string `json:"error"`
	Subtype string `json:"error_subtype"`
}

// googleReauthSubtypes are the invalid_grant subtypes Google answers for a login that must sign in
// again to prove itself, the two google-auth-library-python's reauth.py names. A refusal names
// one of them, or "unknown" for any other value: the subtype is Google's own text, and an answer
// that echoed the refresh token there must not reach the session or the log.
var googleReauthSubtypes = map[string]bool{"invalid_rapt": true, "rapt_required": true}

// googleSubtype is subtype as a refusal names it: itself when googleReauthSubtypes holds it,
// "unknown" otherwise.
func googleSubtype(subtype string) string {
	if googleReauthSubtypes[subtype] {
		return subtype
	}
	return "unknown"
}

// Metadata is what Mint would release for req without the refresh it makes: nothing but the
// refusal of a stored value the decoder does not read, since a login releases one bare access
// token and Google is asked nothing until the token is minted.
func (m GoogleLogin) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, err := ParseValue(typeGoogleLogin, req.Value); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}

// Mint returns the bare Google access token and when it stops working: Google's own expires_in,
// seconds from the moment of the answer, and no expiry at all for an answer that carries none.
// It never puts a stored credential or returned token in an error, and every error wraps one of
// ErrMintStoredValue, ErrMintRefused or ErrMintUpstream.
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
	// Read before the call, so the expiry below is measured from no later than the moment the
	// answer describes.
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	asked := now()
	payload, err := mintCall(m.Retry.start(req.Type), m.HTTP, request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
	// Google's invalid_grant says the login needs a new sign-in only at a status that is a refusal
	// (oauthrefusal.Refuses): at a 5xx it is Google's own failure, which mintStatusError reads as
	// upstream.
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
	// encoding/json's syntax errors quote the offending byte, so this decode does not wrap its
	// error: Google's answer holds a secret.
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
	return minted, nil
}
