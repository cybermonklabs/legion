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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

type KMSSigners interface {
	Signer(version string) githubappjwt.Signer
	Fingerprint(ctx context.Context, version string) (string, error)
}

var ErrKMSUnsigned = errors.New("no App JSON Web Token from Cloud KMS")

type KMS struct {
	Signers KMSSigners

	mu   sync.Mutex
	apps map[string]kmsApp
}

type kmsApp struct {
	version    string
	generation uint64
	token      string
	signedAt   time.Time
	checked    bool
}

const kmsJWTLifetime = 8 * time.Minute

const KMSAppCheckedMessage = "broker: GitHub answers the App a github-app-kms secret names for the JSON Web Token its Cloud KMS key version signs"

const KMSBindingMessage = "github app kms binding"

const KMSPublicKeyUnreadMessage = "broker: the public key of a github-app-kms secret's Cloud KMS key version could not be read, so no fingerprint names it"

type appJWT struct {
	token string
	again func(ctx context.Context) (string, error)
}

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

func (m GitHubApp) signKMSJWT(ctx context.Context, mint *mintRetry, source string, secret GitHubAppKMSValue, generation uint64, checked bool) (string, error) {
	k := m.KMS
	signedAt := m.now()
	token, err := githubappjwt.SignWith(ctx, secret.AppID, k.Signers.Signer(secret.KeyVersion), signedAt)
	if err != nil {
		return "", fmt.Errorf("%w: %w: github app %s: sign the App's JSON Web Token with Cloud KMS key version %s: %w", ErrMintUpstream, ErrKMSUnsigned, secret.AppID, secret.KeyVersion, err)
	}
	if !checked {
		if err := m.checkApp(ctx, mint, token, secret); err != nil {
			return "", err
		}
		attrs := []any{"name", source, "app", secret.AppID, "kms_key_version", secret.KeyVersion}
		logger := m.logger()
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

func (k *KMS) forget(appID, token string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if held, ok := k.apps[appID]; ok && held.token == token {
		held.token = ""
		k.apps[appID] = held
	}
}

func (k *KMS) logFingerprint(ctx context.Context, logger *slog.Logger, version string, attrs []any) {
	fingerprint, err := k.Signers.Fingerprint(ctx, version)
	if err != nil {
		logger.Warn(KMSPublicKeyUnreadMessage, append(attrs, "error", err)...)
		return
	}
	logger.Info(KMSBindingMessage, append(attrs, "public_key_fingerprint", fingerprint)...)
}

// checkApp asks GitHub's GET /app which App token, a JSON Web Token Cloud KMS signed, is of. A call
// whose connection to GitHub a cancellation ended, as that connection's own error reports, also holds
// that cancellation (errors.Is), which its text does not show, so a caller can tell its own leaving
// from a failure of GitHub's; a connection that failed on its own, though its caller left meanwhile,
// and an answer GitHub gave are GitHub's, whoever waits for them.
func (m GitHubApp) checkApp(ctx context.Context, mint *mintRetry, token string, secret GitHubAppKMSValue) error {
	const what = "read the GitHub App a Cloud KMS key version signs for"
	request, err := githubRequest(withMintCallLine(ctx, m.logger(), secret.AppID, 0), http.MethodGet, m.base()+"/app", token, nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	payload, err := m.gitHubCall(mint, request, what, githubrate.AppKey(secret.AppID), http.StatusOK, mintResponseLimit, true, nil)
	var transport *mintTransportError
	switch {
	case errors.As(err, &transport) && transport.cancelled:
		return endedCall{err, context.Canceled}
	case err != nil:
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

type endedCall struct {
	error
	ended error
}

func (e endedCall) Unwrap() []error { return []error{e.error, e.ended} }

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
	_, err = m.kmsJWT(ctx, m.Retry.startApp(typeGitHubAppKMS, parsed.GitHubAppKMS.AppID), name, parsed.GitHubAppKMS)
	return err
}

// ValueChecked reports, with no call to Cloud KMS or GitHub, whether GitHub has answered this
// broker the App a github-app-kms value names for a JSON Web Token its Cloud KMS key version
// signed (checkApp), in a check or a mint of any caller, since the broker last signed for that App
// at another key version: CheckValue of a secret bound to that key version then passes with no
// request.
func (m GitHubApp) ValueChecked(secretType, value string) bool {
	if secretType != typeGitHubAppKMS || m.KMS == nil {
		return false
	}
	parsed, err := ParseValue(typeGitHubAppKMS, value)
	if err != nil {
		return false
	}
	k := m.KMS
	k.mu.Lock()
	defer k.mu.Unlock()
	held, ok := k.apps[parsed.GitHubAppKMS.AppID]
	return ok && held.version == parsed.GitHubAppKMS.KeyVersion && held.checked
}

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
