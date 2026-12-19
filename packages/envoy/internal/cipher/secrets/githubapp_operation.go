package secrets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

// AppSource is the stored secret an App operation is made as (GitHubApp.AppOperation): its policy
// name, its type, github-app or github-app-kms, its stored value, and the App id the deployment's
// binding expects that value to name.
type AppSource struct {
	Name  string
	Type  string
	Value string
	AppID string
}

// AppRequest is the one request an App operation sends GitHub. Once marks a request GitHub may act
// on (a redelivery): GitHub's 401 to a JSON Web Token Cloud KMS signed earlier sends any other
// request once more with a new one, and answers a Once request's 401 as it came.
type AppRequest struct {
	Method string
	Path   string
	Query  url.Values
	Once   bool
}

// The failures of an App operation that GitHub did not answer, each wrapping its cause.
var (
	// ErrAppNotBound is a stored value that names another App than the binding expects, that is
	// no github-app or github-app-kms value, or whose Cloud KMS key version the deployment does
	// not bind to its secret: the operation's token is not signed, and nothing is sent.
	ErrAppNotBound = errors.New("the stored source is not the App the binding names")
	// ErrAppUnsigned is an operation with no JSON Web Token to send for a cause other than Cloud
	// KMS's (ErrKMSUnsigned): the key did not sign, or GitHub's GET /app did not answer the check of
	// a binding the broker had not checked (signKMSJWT). The operation itself is not sent.
	ErrAppUnsigned = errors.New("no App JSON Web Token could be signed and checked")
	// ErrAppUnanswered is a request GitHub gave no answer to: it failed before or after it was
	// sent, so GitHub may or may not have acted on it.
	ErrAppUnanswered = errors.New("GitHub gave the App operation no answer")
)

// AppOperation sends GitHub request as the App app's value names, with a JSON Web Token signed
// here: by the private key a github-app value holds, or by Cloud KMS with the key version a
// github-app-kms value names (kmsJWT, which reuses one for up to eight minutes). Where GitHub
// answers 401 to a reused token, a request that is not Once is signed again and sent once more; a
// Once request's 401 is its answer, and its token is dropped so the next operation signs a new one.
// It answers GitHub's response with its body unread, which the caller reads and closes. The token
// goes to GitHub's API alone, at the minter's base, over m.HTTP with no redirect followed, and
// never into the answer or an error. A value that names another App than app.AppID, or that is of
// a type the operations do not sign for, is ErrAppNotBound before the operation's token is signed.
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
		slog.Warn(AppOperationUnrenewedMessage, "app", appID, "method", request.Method, "path", request.Path, "error", err)
		return response, nil
	}
	response.Body.Close()
	return m.sendAsApp(ctx, client, request, renewed)
}

// AppOperationUnrenewedMessage is logged, at WARN, when GitHub answers 401 to a JSON Web Token
// Cloud KMS signed earlier and Cloud KMS signs no new one, followed by app=, method=, path= and
// error=: the operation is answered GitHub's 401 as it came, sent once.
const AppOperationUnrenewedMessage = "broker: GitHub refused a reused App JSON Web Token and no new one could be signed, so its refusal is the App operation's answer"

// operationJWT is the App JSON Web Token an operation of parsed, a value of secretType that source
// holds, carries: one the PEM key signs now, or one Cloud KMS signed (kmsJWT), whose again signs a
// new one where it is a token KMS reused. A github-app-kms value is held to the deployment's
// binding of source first (boundKeyVersion), as a release is: neither field of the value is
// secret, so without it whoever may write a secret could have the broker sign as the App.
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
	token, err := m.kmsJWT(ctx, m.Retry.start(typeGitHubAppKMS), source, secret)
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

// withoutRedirects is m.HTTP, or a zero http.Client, following no redirect (redirects.Refused): an
// operation's token goes to the one request it was signed for.
func (m GitHubApp) withoutRedirects() *http.Client {
	return redirects.Refused(cmp.Or(m.HTTP, &http.Client{}))
}

// sendAsApp sends request once, as the App whose JSON Web Token is jwt, with no body, under
// mintAttemptTimeout within ctx, as a release's calls run, from the send until the caller closes
// the answer's body: the minter's own client has no timeout, and a GitHub that stalls an answer
// would otherwise hold the operation for the whole of its caller's deadline. A body still unread
// when the bound ends fails its read.
func (m GitHubApp) sendAsApp(ctx context.Context, client *http.Client, request AppRequest, jwt string) (*http.Response, error) {
	target := m.base() + request.Path
	if len(request.Query) > 0 {
		target += "?" + request.Query.Encode()
	}
	attempt, cancel := context.WithTimeout(ctx, mintAttemptTimeout)
	outbound, err := githubRequest(attempt, request.Method, target, jwt, nil)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%w: %s %s: %w", ErrAppUnanswered, request.Method, request.Path, err)
	}
	response, err := client.Do(outbound)
	if err != nil {
		err = AppFailure(attempt, ErrAppUnanswered, request, err)
		cancel()
		return nil, err
	}
	response.Body = attemptBody{ReadCloser: redact.StreamAnswer(response, math.MaxInt64), cancel: cancel}
	return response, nil
}

// AppFailure is err, an App operation's failed call or read of its answer, as class naming request
// and how it failed (TransportFailure), and never err's own text: a transport error can quote what
// the upstream sent, and an upstream that echoes the request can fill that with the App's JSON Web
// Token, which the broker would then log. It wraps ctx's own error where ctx has ended, so a caller
// can still tell a call that was cancelled or ran out of time.
func AppFailure(ctx context.Context, class error, request AppRequest, err error) error {
	failure := fmt.Errorf("%w: %s %s %s", class, request.Method, request.Path, TransportFailure(ctx, err))
	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf("%w: %w", failure, ended)
	}
	return failure
}

// attemptBody is an App operation's answer body that ends its attempt's bound when closed.
type attemptBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b attemptBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
