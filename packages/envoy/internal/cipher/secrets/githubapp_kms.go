package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// KMSSigners hands out the signer of a Cloud KMS key version, named by its full resource name, and
// the fingerprint of its public key, each within a bound of its own (kmssign.Client in the broker).
// It is an interface so that this package, which agent-secrets links to decode a value, links no
// Cloud KMS client.
type KMSSigners interface {
	Signer(version string) githubappjwt.Signer
	Fingerprint(ctx context.Context, version string) (string, error)
}

// ErrKMSUnsigned is a github-app-kms value's App JSON Web Token that Cloud KMS did not sign: it
// refused, failed or did not answer in time (signKMSJWT), or, for an App operation, this broker
// signs with no Cloud KMS (operationJWT). No other key signs in its place. A release's error wraps
// it beside its class, ErrMintUpstream; an App operation's error wraps it in place of
// ErrAppUnsigned, so the operation's caller can tell Cloud KMS's failure from GitHub's.
var ErrKMSUnsigned = errors.New("no App JSON Web Token from Cloud KMS")

// KMS is the github-app-kms minter's Cloud KMS: the signer of each key version (Signers), and, for
// each App, the key version of the last binding a release or check presented, the App JSON Web Token
// signed with it, when, and whether GitHub's GET /app has answered that binding's App. A value
// naming another key version starts a new binding at once: the token and the check of the one
// before it go, and a signature still in flight for an earlier binding no longer replaces what the
// new one holds. Its zero value holds nothing, and it is safe for concurrent use.
type KMS struct {
	Signers KMSSigners

	mu   sync.Mutex
	apps map[string]kmsApp
}

type kmsApp struct {
	version string
	// generation counts the App's bindings, so a signature begun under one binding is not held
	// once another has begun, even when that other names the same key version again.
	generation uint64
	// token is "" while the binding holds no token: none signed yet, or GitHub refused it.
	token    string
	signedAt time.Time
	// checked is whether GitHub's GET /app answered the App with a token version signed
	// (GitHubApp.checkApp): a binding is checked once, not at each new token it signs.
	checked bool
}

// kmsJWTLifetime is how long KMS reuses an App JSON Web Token: eight minutes, a minute inside the
// nine its exp gives (githubappjwt.Expires), so a reused token has that minute left for the calls of
// the release that carries it.
const kmsJWTLifetime = 8 * time.Minute

// KMSAppCheckedMessage is logged, at INFO, when GitHub's GET /app answers the App a github-app-kms
// secret names for a JSON Web Token its Cloud KMS key version signed: at each check of a binding
// that became the App's current one, followed by name= (the secret), app= and kms_key_version=.
// None of them is a credential.
const KMSAppCheckedMessage = "broker: GitHub answers the App a github-app-kms secret names for the JSON Web Token its Cloud KMS key version signs"

// KMSBindingMessage is logged, at INFO, after KMSAppCheckedMessage: at a pod's boot and at each
// binding change, once the bound key version's public key is read, followed by name=, app=,
// kms_key_version= and public_key_fingerprint=, that key in the form GitHub's App settings page
// shows the App's keys in (kmssign.Client.Fingerprint), so the key version can be matched to one of
// them. It carries no key material.
const KMSBindingMessage = "github app kms binding"

// KMSPublicKeyUnreadMessage is logged, at WARN, in place of KMSBindingMessage when the public key
// of the checked binding's key version could not be read, followed by name=, app=,
// kms_key_version= and error=. The binding is served all the same: GET /app proved the key version
// is the App's, and the fingerprint only names which of its keys.
const KMSPublicKeyUnreadMessage = "broker: the public key of a github-app-kms secret's Cloud KMS key version could not be read, so no fingerprint names it"

// appJWT is the App JSON Web Token a release's calls to GitHub carry, and again, which signs a new
// one, for a token KMS reused; again is nil for a token signed for this release, which another
// signature would not make GitHub accept.
type appJWT struct {
	token string
	again func(ctx context.Context) (string, error)
}

// renewed reports whether err, a call's failure, is GitHub's 401 to a reused token, in which case
// it has signed the new token the call is sent again with. It signs at most one: a 401 to that token
// fails the call as GitHub's refusal. A failed signature is its error.
func (j *appJWT) renewed(ctx context.Context, err error) (bool, error) {
	var answered *mintStatusError
	if j.again == nil || !errors.As(err, &answered) || answered.code != http.StatusUnauthorized {
		return false, nil
	}
	again := j.again
	j.again = nil
	token, err := again(ctx)
	if err != nil {
		return false, err
	}
	j.token = token
	return true, nil
}

// kmsJWT is the App JSON Web Token a release of secret carries: the one m.KMS holds for its
// binding, signed within kmsJWTLifetime, or else a new one (signKMSJWT). source names the secret in
// the line a check of its binding logs.
func (m GitHubApp) kmsJWT(ctx context.Context, mint *mintRetry, source string, secret GitHubAppKMSValue) (*appJWT, error) {
	k := m.KMS
	now := m.now()
	k.mu.Lock()
	if k.apps == nil {
		k.apps = map[string]kmsApp{}
	}
	held, ok := k.apps[secret.AppID]
	if !ok || held.version != secret.KeyVersion {
		held = kmsApp{version: secret.KeyVersion, generation: held.generation + 1}
		k.apps[secret.AppID] = held
	}
	k.mu.Unlock()
	if held.token != "" && !now.Before(held.signedAt) && now.Sub(held.signedAt) < kmsJWTLifetime {
		return &appJWT{token: held.token, again: func(ctx context.Context) (string, error) {
			k.forget(secret.AppID, held.token)
			return m.signKMSJWT(ctx, mint, source, secret, held.generation, true)
		}}, nil
	}
	token, err := m.signKMSJWT(ctx, mint, source, secret, held.generation, held.checked)
	if err != nil {
		return nil, err
	}
	return &appJWT{token: token}, nil
}

// signKMSJWT has Cloud KMS sign a new App JSON Web Token with secret's key version, has GitHub's
// GET /app answer secret's App for it unless the binding is checked already (checkApp), and holds
// it in m.KMS as the token of the binding generation began, while that binding is still the App's.
func (m GitHubApp) signKMSJWT(ctx context.Context, mint *mintRetry, source string, secret GitHubAppKMSValue, generation uint64, checked bool) (string, error) {
	k := m.KMS
	signedAt := m.now()
	token, err := githubappjwt.SignWith(ctx, secret.AppID, k.Signers.Signer(secret.KeyVersion), signedAt)
	if err != nil {
		err = fmt.Errorf("%w: %w: github app %s: sign the App's JSON Web Token with Cloud KMS key version %s: %w", ErrMintUpstream, ErrKMSUnsigned, secret.AppID, secret.KeyVersion, err)
		// Cloud KMS's client names the gRPC code of a call its caller cancelled in text alone, so
		// the caller's leaving is wrapped here, as mintTransportError's cancelled is for an HTTP
		// call: the release tells it from Cloud KMS's own failure and writes no failure line.
		if errors.Is(ctx.Err(), context.Canceled) {
			err = &callerLeftError{err: err}
		}
		return "", err
	}
	if !checked {
		if err := m.checkApp(ctx, mint, token, secret); err != nil {
			return "", err
		}
		attrs := []any{"name", source, "app", secret.AppID, "kms_key_version", secret.KeyVersion}
		logger := slog.Default()
		logger.Info(KMSAppCheckedMessage, attrs...)
		go k.logFingerprint(context.WithoutCancel(ctx), logger, secret.KeyVersion, attrs)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if held := k.apps[secret.AppID]; held.version == secret.KeyVersion && held.generation == generation {
		held.token, held.signedAt, held.checked = token, signedAt, true
		k.apps[secret.AppID] = held
	}
	return token, nil
}

// forget drops token as App appID's, where k still holds it: GitHub refused it. The binding and its
// check stay.
func (k *KMS) forget(appID, token string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if held, ok := k.apps[appID]; ok && held.token == token {
		held.token = ""
		k.apps[appID] = held
	}
}

// logFingerprint logs the checked binding, named by attrs, with the fingerprint of its key version's
// public key (KMSBindingMessage) to logger. It runs beside the release that checked the binding, on
// no deadline of that release's (Signers bounds the read), since the fingerprint only names the key
// and the release must not wait on it. logger is the one the check logged to, taken when the check
// passed, so the line goes where the check's did however late the read ends.
func (k *KMS) logFingerprint(ctx context.Context, logger *slog.Logger, version string, attrs []any) {
	fingerprint, err := k.Signers.Fingerprint(ctx, version)
	if err != nil {
		logger.Warn(KMSPublicKeyUnreadMessage, append(attrs, "error", err)...)
		return
	}
	logger.Info(KMSBindingMessage, append(attrs, "public_key_fingerprint", fingerprint)...)
}

// checkApp asks GitHub's GET /app with token, which secret's key version signed, and refuses the
// binding unless GitHub answers the App secret names: a key version of another App's key would
// otherwise mint that App's installation tokens under this secret's profiles. The refusal wraps
// ErrMintStoredValue, which the policy refuses the secret for (policy.Loader.CheckValue,
// Current.RefuseValue); GitHub's refusal of the token, or no answer, is the call's own error.
func (m GitHubApp) checkApp(ctx context.Context, mint *mintRetry, token string, secret GitHubAppKMSValue) error {
	const what = "read the GitHub App a Cloud KMS key version signs for"
	request, err := githubRequest(ctx, http.MethodGet, m.base()+"/app", token, nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	payload, err := mintCall(mint, m.HTTP, request, what, "GitHub", http.StatusOK, mintResponseLimit, true, nil)
	if err != nil {
		return err
	}
	var app struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(payload, &app) != nil || app.ID <= 0 {
		return fmt.Errorf("%w: %s: GitHub's answer names no App id", ErrMintUpstream, what)
	}
	if answered := strconv.FormatInt(app.ID, 10); answered != secret.AppID {
		return fmt.Errorf("%w: github-app-kms: GitHub answers App %s for the JSON Web Token Cloud KMS key version %s signs, not the app_id %s", ErrMintStoredValue, answered, secret.KeyVersion, secret.AppID)
	}
	return nil
}

// CheckValue checks value, a type secret's value that decodes as secretType, against its upstream:
// the policy calls it once for each version and type of a secret a broker pod lists, at the pod's
// first load among them, after the decode (policy.Loader.CheckValue), and name is the secret. A
// github-app-kms value the deployment does not bind name to is refused as the binding's
// (boundKeyVersion), and a bound one has Cloud KMS sign the App's JSON Web Token and GitHub's
// GET /app answer the App, as the first release of that binding would, and the token is kept for
// the releases after it; the error of a binding of another App wraps ErrMintStoredValue (checkApp).
// Every other type is checked by its decode alone, and answers nil.
func (m GitHubApp) CheckValue(ctx context.Context, name, secretType, value string) error {
	if secretType != typeGitHubAppKMS {
		return nil
	}
	parsed, err := ParseValue(typeGitHubAppKMS, value)
	if err != nil {
		return err
	}
	if m.KMS == nil {
		return fmt.Errorf("%w: github app %s: this broker signs with no Cloud KMS", ErrMintRefused, parsed.GitHubAppKMS.AppID)
	}
	if err := m.boundKeyVersion(name, parsed.GitHubAppKMS); err != nil {
		return err
	}
	_, err = m.kmsJWT(ctx, m.Retry.start(typeGitHubAppKMS), name, parsed.GitHubAppKMS)
	return err
}

// boundKeyVersion refuses secret, the value of the stored secret source, unless the deployment
// binds source to the key version secret names (KMSKeyVersions). It is weighed before anything is
// signed: neither the App id nor the key version is secret, so a value alone may not choose what
// Cloud KMS signs, or any secret's writer could sign as the App. The bound version is safe to name
// in an error, since an operator reads it to fix the setting.
func (m GitHubApp) boundKeyVersion(source string, secret GitHubAppKMSValue) error {
	bound, ok := m.KMSKeyVersions[source]
	if !ok {
		return fmt.Errorf("%w: secret %s: the deployment binds no Cloud KMS key version to it", ErrMintNotBound, source)
	}
	if bound != secret.KeyVersion {
		return fmt.Errorf("%w: secret %s: the deployment binds %s to it, which its stored value does not name", ErrMintNotBound, source, bound)
	}
	return nil
}
