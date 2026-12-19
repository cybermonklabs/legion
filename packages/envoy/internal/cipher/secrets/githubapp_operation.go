package secrets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

// AppSource is the stored secret an App operation is made as (GitHubApp.AppOperation): its policy
// name, its type, its stored value, and the App id the deployment's binding expects that value to
// name.
type AppSource struct {
	Name  string
	Type  string
	Value string
	AppID string
}

// AppRequest is the one request an App operation sends GitHub.
type AppRequest struct {
	Method string
	Path   string
	Query  url.Values
}

// The failures of an App operation that GitHub did not answer, each wrapping its cause.
var (
	// ErrAppNotBound is a stored value that names another App than the binding expects, or that
	// is no github-app value: the operation's token is not signed, and nothing is sent.
	ErrAppNotBound = errors.New("the stored source is not the App the binding names")
	// ErrAppUnsigned is an operation with no JSON Web Token to send: the key did not sign. The
	// operation itself is not sent.
	ErrAppUnsigned = errors.New("no App JSON Web Token could be signed")
	// ErrAppUnanswered is a request GitHub gave no answer to: it failed before or after it was
	// sent, so GitHub may or may not have acted on it.
	ErrAppUnanswered = errors.New("GitHub gave the App operation no answer")
)

// AppOperation sends GitHub request once, as the App app's value names, with a JSON Web Token
// signed here (operationJWT), and sends nothing again, whatever GitHub answers: a redelivery is a
// request GitHub may act on, and the caller decides whether to make any operation again. It
// answers GitHub's response with its body unread, which the caller reads and closes. The token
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
	default:
		return nil, fmt.Errorf("%w: %s is a %s secret, not a github-app one", ErrAppNotBound, app.Name, app.Type)
	}
	if appID != app.AppID {
		return nil, fmt.Errorf("%w: %s names App %s, and the binding App %s", ErrAppNotBound, app.Name, appID, app.AppID)
	}
	token, err := m.operationJWT(parsed)
	if err != nil {
		return nil, err
	}
	return m.sendAsApp(ctx, m.withoutRedirects(), request, token)
}

func (m GitHubApp) operationJWT(parsed Value) (string, error) {
	token, err := githubappjwt.Sign(parsed.GitHubApp.AppID, parsed.GitHubApp.Key, m.now())
	if err != nil {
		return "", fmt.Errorf("%w: github app %s: %w", ErrAppUnsigned, parsed.GitHubApp.AppID, err)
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
