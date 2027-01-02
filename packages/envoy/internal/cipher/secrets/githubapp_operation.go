package secrets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/cipher/lastcheck"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/redirects"
)

type AppSource struct {
	Name  string
	Type  string
	Value string
	AppID string
}

type AppRequest struct {
	Method string
	Path   string
	Query  url.Values
	Once   bool
	// Check, where it is set, is asked once the App's JSON Web Token is signed and a connection to
	// GitHub is open, and before a byte of the request is written there (lastcheck). Its error keeps
	// the request from being written and is AppOperation's answer, as ErrAppUnsent.
	Check func(context.Context) error
}

var (
	ErrAppNotBound   = errors.New("the stored source is not the App the binding names")
	ErrAppUnsigned   = errors.New("no App JSON Web Token could be signed and checked")
	ErrAppUnanswered = errors.New("GitHub gave the App operation no answer")
	// ErrAppUnsent is an App operation whose AppRequest.Check refused it where it was about to be
	// written. GitHub got nothing, or it was a read whose kept connection ended with no answer, which
	// net/http was about to send again itself, or one whose reused token GitHub had just refused.
	ErrAppUnsent = errors.New("the App operation was not sent")
)

func (m GitHubApp) AppOperation(ctx context.Context, app AppSource, request AppRequest) (*http.Response, error) {
	parsed, err := ParseValue(app.Type, app.Value)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAppNotBound, err)
	}
	var appID string
	switch app.Type {
	case typeGitHubApp:
		appID = parsed.GitHubApp.AppID
	case typeGitHubAppKMS:
		appID = parsed.GitHubAppKMS.AppID
	default:
		return nil, fmt.Errorf("%w: %s is a %s secret, not a github-app or github-app-kms one", ErrAppNotBound, app.Name, app.Type)
	}
	if appID != app.AppID {
		return nil, fmt.Errorf("%w: %s names App %s, and the binding App %s", ErrAppNotBound, app.Name, appID, app.AppID)
	}
	token, err := m.operationJWT(ctx, app.Name, app.Type, parsed)
	if err != nil {
		return nil, err
	}
	client := m.withoutRedirects()
	response, err := m.sendAsApp(ctx, client, request, token.token)
	if err != nil || response.StatusCode != http.StatusUnauthorized || token.again == nil {
		return response, err
	}
	if request.Once {
		m.KMS.forget(appID, token.token)
		return response, nil
	}
	renewed, err := token.again(ctx)
	if err != nil {
		m.logger().Warn(AppOperationUnrenewedMessage, "app", appID, "method", request.Method, "path", request.Path, "error", err)
		return response, nil
	}
	// GitHub refused the first send, so it did nothing for it. Where the check refuses the second, the
	// caller decides the operation again, as it does one of which nothing was sent.
	again, err := m.sendAsApp(ctx, client, request, renewed)
	response.Body.Close()
	return again, err
}

const AppOperationUnrenewedMessage = "broker: GitHub refused a reused App JSON Web Token and no new one could be signed, so its refusal is the App operation's answer"

func (m GitHubApp) operationJWT(ctx context.Context, source, secretType string, parsed Value) (*appJWT, error) {
	if secretType == typeGitHubApp {
		token, err := githubappjwt.Sign(parsed.GitHubApp.AppID, parsed.GitHubApp.Key, m.now())
		if err != nil {
			return nil, fmt.Errorf("%w: github app %s: %w", ErrAppUnsigned, parsed.GitHubApp.AppID, err)
		}
		return &appJWT{token: token}, nil
	}
	secret := parsed.GitHubAppKMS
	if err := m.boundKeyVersion(source, secret); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAppNotBound, err)
	}
	if m.KMS == nil {
		return nil, fmt.Errorf("%w: github app %s: this broker signs with no Cloud KMS", ErrKMSUnsigned, secret.AppID)
	}
	token, err := m.kmsJWT(ctx, m.Retry.startApp(typeGitHubAppKMS, secret.AppID), source, secret)
	switch {
	case errors.Is(err, ErrMintStoredValue):
		return nil, fmt.Errorf("%w: %w", ErrAppNotBound, err)
	case errors.Is(err, ErrKMSUnsigned):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrAppUnsigned, err)
	}
	return token, nil
}

func (m GitHubApp) withoutRedirects() *http.Client {
	return redirects.Refused(cmp.Or(m.HTTP, &http.Client{}))
}

func (m GitHubApp) sendAsApp(ctx context.Context, client *http.Client, request AppRequest, jwt string) (*http.Response, error) {
	target := m.base() + request.Path
	if len(request.Query) > 0 {
		target += "?" + request.Query.Encode()
	}
	attempt, cancel := m.Retry.attemptContext(ctx)
	outbound, err := githubRequest(attempt, request.Method, target, jwt, nil)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%w: %s %s: %w", ErrAppUnanswered, request.Method, request.Path, err)
	}
	var check *lastcheck.Check
	if request.Check != nil {
		outbound, check = lastcheck.Arm(outbound, request.Check)
	}
	response, err := client.Do(outbound)
	if err != nil {
		defer cancel()
		if check != nil {
			if refusal, _ := check.Refusal(); refusal != nil {
				return nil, fmt.Errorf("%w: %s %s: %w", ErrAppUnsent, request.Method, request.Path, refusal)
			}
		}
		return nil, AppFailure(attempt, ErrAppUnanswered, request, err)
	}
	response.Body = attemptBody{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

func AppFailure(ctx context.Context, class error, request AppRequest, err error) error {
	failure := fmt.Errorf("%w: %s %s %s", class, request.Method, request.Path, TransportFailure(ctx, err))
	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf("%w: %w", failure, ended)
	}
	return failure
}

type attemptBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b attemptBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
