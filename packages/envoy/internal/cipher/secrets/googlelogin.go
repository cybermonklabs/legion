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

	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

const (
	googleTokenURL     = "https://oauth2.googleapis.com/token"
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	// googleScopePrefix opens every Google OAuth scope URL; a declared scope is the name after it
	// (policy.TagScopes).
	googleScopePrefix = "https://www.googleapis.com/auth/"
)

// GoogleLogin exchanges the refresh token in a google-login secret for a Google access token.
// TokenURL and HTTP let tests replace Google's token endpoint and its transport, TokenInfoURL its
// tokeninfo endpoint, and Now the clock the minted token's expiry is measured from, as GitHubApp
// has. Retry is the policy the refresh is retried under, and the process-wide budget it draws
// from, as GitHubApp's is; nil makes one attempt.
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
	// proxy then holds it until the policy's own reread replaces it.
	ExpiresIn int64 `json:"expires_in"`
}

// googleTokenInfo is the part of tokeninfo's answer the declared check reads: the token's granted
// scopes, separated by spaces, and the account it acts as, which tokeninfo names only for a token
// that carries an email scope.
type googleTokenInfo struct {
	Scope string `json:"scope"`
	Email string `json:"email"`
}

// googleScopeAliases are the short names Google's tokeninfo can list beside or in place of a scope
// URL, each read as the scope it stands for: Google documents email and profile as the Sign-In
// names of userinfo.email and userinfo.profile, and tokeninfo lists email beside the userinfo.email
// URL of a token minted with that scope (testdata/google-tokeninfo).
var googleScopeAliases = map[string]string{"email": "userinfo.email", "profile": "userinfo.profile"}

// googleOpenIDScope is the OpenID Connect scope, which Google can grant beside a userinfo scope a
// login was consented for. It reaches no API, only the account's identity, which the userinfo
// scope already shows, so a token of a login that declares userinfo.email or userinfo.profile may
// carry it (checkDeclared); beside any other declared set it is a scope like any other.
const googleOpenIDScope = "openid"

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
// For a secret that declares its scopes (MintRequest.GoogleScopes), a person's login, it releases
// the token only once tokeninfo shows it carries exactly those scopes and acts as the secret's
// owner (checkDeclared). It never puts a stored credential or returned token in an error, and
// every error wraps one of ErrMintStoredValue, ErrMintRefused or ErrMintUpstream.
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
	share := m.Retry.start(req.Type)
	payload, err := mintCall(share, m.HTTP, request, what, "Google", http.StatusOK, mintResponseLimit, true, nil)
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
	if len(req.GoogleScopes) > 0 {
		if err := m.checkDeclared(ctx, share, req, token.AccessToken); err != nil {
			return Minted{}, err
		}
	}
	return minted, nil
}

// checkDeclared reads token back at Google's tokeninfo endpoint and refuses it unless its granted
// scopes are exactly req's declared ones and its account is req's owner. A refresh token can carry
// more than the consent its person saw, since Google may merge a client's earlier grants into one
// (https://developers.google.com/identity/protocols/oauth2/web-server#incrementalAuth), so the
// stored document alone shows neither; and a document consented by another Google account would
// act as that account in the owner's name. The token goes in the form body, never in a URL a log
// could keep. A tokeninfo that cannot describe a token Google has just minted is Google's failure
// (ErrMintUpstream), and the token is released to nobody, since nothing has shown it is the one
// the person consented to.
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
