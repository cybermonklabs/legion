package dispatchsettings

import (
	"context"
	"crypto/sha256"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	deviceLoginClientID     = "agent-secrets-helper"
	deviceLoginRefreshGrant = "refresh_token"
	deviceLoginSubjectType  = "urn:ietf:params:oauth:token-type:access_token"
	dispatchLoginScope      = "dispatch"
	deviceLoginMostSeconds  = 3600
)

type deviceLoginKey struct {
	key        *dpopKey
	thumbprint string
}

type deviceLoginIdentity struct {
	path      string
	brokerURL string
	held      *hookkit.Held
	mu        sync.Mutex
	loaded    *deviceLoginKey
}

func newDeviceLoginIdentity(path, brokerURL string, held *hookkit.Held) *deviceLoginIdentity {
	return &deviceLoginIdentity{path: path, brokerURL: hookkit.WithoutTrailingSlashes(hookkit.TrimJS(brokerURL)), held: held}
}

func deviceLoginSessionName(thumbprint string) string {
	return "device-login-" + thumbprint[:min(12, len(thumbprint))]
}

func jwkThumbprintOf(key *dpopKey) string {
	digest := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":` + hookkit.QuoteJS(key.x) + `,"y":` + hookkit.QuoteJS(key.y) + `}`))
	return base64URL(digest[:])
}

func (d *deviceLoginIdentity) describe() string {
	return "this machine's device login (" + deviceLoginFileNamed + ")"
}

func (d *deviceLoginIdentity) load() (*deviceLoginKey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.loaded != nil {
		return d.loaded, nil
	}
	login, err := readDeviceLogin(d.path, d.held)
	if err != nil {
		return nil, err
	}
	key := dpopKeyOf(login.key)
	d.loaded = &deviceLoginKey{key: key, thumbprint: jwkThumbprintOf(key)}
	return d.loaded, nil
}

func (d *deviceLoginIdentity) key() (*dpopKey, error) {
	loaded, err := d.load()
	if err != nil {
		return nil, err
	}
	return loaded.key, nil
}

func (d *deviceLoginIdentity) thumbprint() (string, error) {
	loaded, err := d.load()
	if err != nil {
		return "", err
	}
	return loaded.thumbprint, nil
}

func deviceLoginAccessMarginMs() float64 { return 2 * float64(tradeAttemptMs()) }

func leastAccessLifeMs(leastLife time.Duration, lifeSeconds *float64) float64 {
	margin := deviceLoginAccessMarginMs()
	if leastLife == 0 || lifeSeconds == nil {
		return margin
	}
	return math.Max(margin, math.Min(float64(leastLife)/float64(time.Millisecond), *lifeSeconds*1000/2))
}

func loginCommandOf(login *deviceLogin) string {
	return deviceLoginCommandFor(login.dispatchScopes, login.dispatchScopes != nil)
}

func (d *deviceLoginIdentity) spend(ctx context.Context, leastLife time.Duration, trade func(subjectToken) error) error {
	loaded, err := d.load()
	if err != nil {
		return err
	}
	return withDeviceLoginLock(ctx, d.path, func(held func() (bool, error)) error {
		login, err := readDeviceLogin(d.path, d.held)
		if err != nil {
			return err
		}
		if hookkit.WithoutTrailingSlashes(login.broker) != d.brokerURL {
			return newSettingError(deviceLoginFileNamed + " was made at another secrets broker than " + brokerURLVar + " names; log in at this one again with: " + loginCommandOf(login))
		}
		if jwkThumbprintOf(dpopKeyOf(login.key)) != loaded.thumbprint {
			return newDeviceLoginReplacedError(deviceLoginFileNamed, deviceLoginCommand)
		}
		refresh := func() (*deviceLogin, error) {
			return refreshDeviceLogin(ctx, d.path, login, d.describe(), held, d.held)
		}
		expires := 0.0
		if login.accessExpiresAt != nil {
			expires = float64(login.accessExpiresAt.UnixMilli())
		}
		least := leastAccessLifeMs(leastLife, login.accessLifeSeconds)
		refreshed := login.accessToken == "" || expires-nowMs() < least
		if refreshed {
			if login, err = refresh(); err != nil {
				return err
			}
		}
		for {
			err := trade(subjectToken{token: login.accessToken, tokenType: deviceLoginSubjectType})
			if err == nil {
				return nil
			}
			refused, ok := err.(*brokerRefusedError)
			if !ok || !refused.subjectNotHonoured {
				return err
			}
			owned, lookErr := held()
			if lookErr != nil {
				return lookErr
			}
			if !owned {
				return deviceLoginLockLost(lockLostThen)
			}
			if refreshed {
				return err
			}
			if login, err = refresh(); err != nil {
				return err
			}
			refreshed = true
		}
	}, loginLockOptions{})
}

func (d *deviceLoginIdentity) read(ctx context.Context) (subjectToken, error) {
	var spent subjectToken
	err := d.spend(ctx, 0, func(subject subjectToken) error {
		spent = subject
		return nil
	})
	return spent, err
}

func endsGrant(err error) bool {
	refused, ok := err.(*responseBodyError)
	return ok && refused.code == invalidGrant && (refused.status == 400 || refused.status == 401)
}

func deviceLoginRequestTimeout() time.Duration {
	return time.Duration(float64(tradeAttemptMs()) / 2 * float64(time.Millisecond))
}

func refreshDeviceLogin(ctx context.Context, path string, login *deviceLogin, describe string, held func() (bool, error), secrets *hookkit.Held) (*deviceLogin, error) {
	endpoint := login.broker + tokenPath
	insecure := false
	if parsed, ok := hookkit.HTTPURL(login.broker); ok && parsed.Protocol() == "http:" {
		insecure = true
	}
	call := grantCall{
		endpoint:  endpoint,
		grantType: deviceLoginRefreshGrant,
		clientID:  deviceLoginClientID,
		form:      []formField{{"refresh_token", login.refreshToken}},
		key:       dpopKeyOf(login.key),
		nonce:     &dpopNonce{},
		insecure:  insecure,
		timeout:   deviceLoginRequestTimeout(),
	}
	var answered hookkit.Object
	for sent := 0; answered == nil; sent++ {
		owned, err := held()
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, deviceLoginLockLost(lockLostThen)
		}
		answer, err := grantRequest(context.WithoutCancel(ctx), call)
		if err == nil {
			answered = answer.object
			if answered == nil {
				answered = hookkit.Object{}
			}
			continue
		}
		if endsGrant(err) {
			return nil, newDeviceLoginEndedError(describe, loginCommandOf(login))
		}
		if sent == 0 && statusOf(err) == 0 {
			continue
		}
		return nil, brokerRefusal("refresh", describe, endpoint, err, refusalContext{}, nil, secrets)
	}
	next, err := issuedLogin(login, answered, secrets)
	if err != nil {
		return nil, err
	}
	if err := saveDeviceLogin(path, next, held); err != nil {
		return nil, err
	}
	return next, nil
}

func printable(value, what, endpoint string) (string, error) {
	if strings.ContainsFunc(value, func(r rune) bool { return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) }) {
		return "", &brokerTradeFailedError{message: "the secrets broker at " + hookkit.URLForText(endpoint, brokerURLSetting) + " answered a " + what + " holding a control or format character, which this machine does not print"}
	}
	return value, nil
}

func signInScopesOf(answered hookkit.Object, asked []string, exact bool) ([]string, bool) {
	if scope, _ := valueOf(answered, "scope").(string); scope != dispatchLoginScope {
		return nil, false
	}
	named, ok := valueOf(answered, "dispatch_scopes").([]any)
	if !ok {
		return nil, false
	}
	scopes := make([]string, 0, len(named))
	for _, item := range named {
		scope, isText := item.(string)
		if !isText || !slices.Contains(asked, scope) || slices.Contains(scopes, scope) {
			return nil, false
		}
		scopes = append(scopes, scope)
	}
	if exact && len(scopes) != len(asked) {
		return nil, false
	}
	return scopes, true
}

func issuedLogin(login *deviceLogin, answered hookkit.Object, secrets *hookkit.Held) (*deviceLogin, error) {
	endpoint := login.broker + tokenPath
	shown := hookkit.URLForText(endpoint, brokerURLSetting)
	credentialID, _ := valueOf(answered, "credential_id").(string)
	expiresText, _ := valueOf(answered, "credential_expires_at").(string)
	expiresAt, dated := jsDateOf(expiresText)
	refreshToken, _ := valueOf(answered, "refresh_token").(string)
	accessSeconds, _ := valueOf(answered, "expires_in").(float64)
	accessSeconds = math.Min(accessSeconds, deviceLoginMostSeconds)
	tokenType, _ := valueOf(answered, "token_type").(string)
	if credentialID == "" || !dated || refreshToken == "" || !(accessSeconds > 0) || strings.ToLower(tokenType) != strings.ToLower(tokenTypeDPoP) {
		return nil, &brokerTradeFailedError{message: "the secrets broker at " + shown + " answered the device login without a credential_id, an RFC 3339 credential_expires_at, a refresh_token, a positive expires_in or a DPoP-bound token"}
	}
	accessToken, _ := valueOf(answered, "access_token").(string)
	accessExpiresAt := time.UnixMilli(int64(math.Trunc(nowMs() + accessSeconds*1000))).UTC()
	credentialID, err := printable(credentialID, "credential_id", endpoint)
	if err != nil {
		return nil, err
	}
	next := &deviceLogin{
		key:               login.key,
		credentialID:      credentialID,
		refreshToken:      holding(secrets, refreshToken),
		expiresAt:         expiresAt,
		broker:            login.broker,
		accessToken:       holding(secrets, accessToken),
		accessExpiresAt:   &accessExpiresAt,
		accessLifeSeconds: &accessSeconds,
	}
	if login.dispatchScopes != nil {
		kept, ok := signInScopesOf(answered, login.dispatchScopes, true)
		if !ok {
			approved := strings.Join(login.dispatchScopes, ", ")
			if approved == "" {
				approved = "none"
			}
			return nil, &brokerTradeFailedError{message: "the secrets broker at " + shown + " answered the refresh of a Dispatch sign-in without the scope dispatch and the scopes its person approved (" + approved + "). The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: " + loginCommandOf(login)}
		}
		next.dispatchScopes = kept
	} else if scope, _ := valueOf(answered, "scope").(string); scope == dispatchLoginScope {
		kept, ok := signInScopesOf(answered, dispatchSignInScopes, false)
		if !ok {
			return nil, &brokerTradeFailedError{message: "the secrets broker at " + shown + " answered the refresh under the scope dispatch, so this is a Dispatch sign-in, with dispatch_scopes that are not distinct scopes a sign-in may hold, and " + deviceLoginFileNamed + " names none its person approved. The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: " + deviceLoginCommand + " --scope <the scopes to approve>"}
		}
		next.dispatchScopes = kept
	}
	return next, nil
}
