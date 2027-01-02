package dispatchsettings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	actionsTimeout    = 20 * time.Second
	maxAnswerBytes    = 1 << 20
	machineAudienceOf = "the audience " + machineAudienceVar + " names"
	actionsAsking     = "ask GitHub for this run's OIDC token at the URL " + actionsRequestURLVar + " names"
	actionsNotHTTPS   = actionsRequestURLVar + " is not an https URL: the request token is sent there, so it takes https, or http to 127.0.0.1, ::1 or localhost"
)

var identityHTTP = &http.Client{
	Transport: http.DefaultTransport.(*http.Transport).Clone(),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type fetched struct {
	response *http.Response
	ctx      context.Context
	parent   context.Context
	cancel   context.CancelFunc
}

func identityFetch(parent context.Context, timeout time.Duration, method, url string, header http.Header, body string) (*fetched, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		cancel()
		return nil, &namedError{message: "Invalid URL", name: "TypeError"}
	}
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := identityHTTP.Do(request)
	if err != nil {
		failure := fetchAbortOr(parent, ctx, err)
		cancel()
		return nil, failure
	}
	return &fetched{response: response, ctx: ctx, parent: parent, cancel: cancel}, nil
}

func fetchAbortOr(parent, ctx context.Context, err error) error {
	if parent.Err() != nil {
		return ctxAbort(parent)
	}
	if ctx.Err() != nil {
		return errTimedOut
	}
	return fetchFailure(err)
}

func (f *fetched) text() (string, error) {
	defer f.close()
	raw, err := io.ReadAll(io.LimitReader(f.response.Body, maxAnswerBytes))
	if err != nil {
		return "", fetchAbortOr(f.parent, f.ctx, err)
	}
	return decodeUTF8(raw), nil
}

func (f *fetched) close() {
	_ = f.response.Body.Close()
	f.cancel()
}

func (f *fetched) ok() bool { return f.response.StatusCode >= 200 && f.response.StatusCode <= 299 }

func jsonObjectField(text, name string) (any, bool, bool) {
	value, err := hookkit.DecodeJS([]byte(text))
	if err != nil {
		return nil, false, false
	}
	object, isObject := value.(hookkit.Object)
	if !isObject {
		return nil, false, true
	}
	field, has := object.Get(name)
	return field, has, true
}

type githubActionsSource struct {
	requestURL   string
	requestToken string
	audience     string
}

func githubActionsIdentity(requestURL, requestToken, audience string, held *hookkit.Held) subjectSource {
	holding(held, requestToken)
	dispatchhttp.HoldURLUserinfo(requestURL, held)
	return &githubActionsSource{requestURL: requestURL, requestToken: requestToken, audience: audience}
}

func (g *githubActionsSource) endpoint() (string, error) {
	parsed, err := hookkit.ParseURL(g.requestURL, nil)
	if err != nil {
		return "", errors.New(actionsNotHTTPS)
	}
	loopback := parsed.Protocol() == "http:" && loopbackHost.MatchString(parsed.Hostname())
	if parsed.Protocol() != "https:" && !loopback {
		return "", errors.New(actionsNotHTTPS)
	}
	parsed.SetSearchParams(searchParamsSet(parsed.SearchParams(), "audience", g.audience))
	return parsed.Href(), nil
}

func searchParamsSet(pairs [][2]string, name, value string) [][2]string {
	out := make([][2]string, 0, len(pairs)+1)
	set := false
	for _, pair := range pairs {
		if pair[0] != name {
			out = append(out, pair)
			continue
		}
		if !set {
			out = append(out, [2]string{name, value})
			set = true
		}
	}
	if !set {
		out = append(out, [2]string{name, value})
	}
	return out
}

func (g *githubActionsSource) read(ctx context.Context) (subjectToken, error) {
	endpoint, err := g.endpoint()
	if err != nil {
		return subjectToken{}, err
	}
	answer, err := identityFetch(ctx, actionsTimeout, http.MethodGet, endpoint, http.Header{"Authorization": {"bearer " + g.requestToken}}, "")
	if err != nil {
		return subjectToken{}, errors.New(actionsAsking + ": no answer: " + errorClass(err))
	}
	if !answer.ok() {
		answer.close()
		return subjectToken{}, errors.New(actionsAsking + ": HTTP " + itoa(answer.response.StatusCode))
	}
	text, err := answer.text()
	if err != nil {
		return subjectToken{}, errors.New(actionsAsking + ": no answer: " + errorClass(err))
	}
	value, _, parsed := jsonObjectField(text, "value")
	if !parsed {
		return subjectToken{}, errors.New(actionsAsking + ": HTTP " + itoa(answer.response.StatusCode) + ": the answer is not JSON")
	}
	token, isText := value.(string)
	if !isText || token == "" {
		return subjectToken{}, errors.New(actionsAsking + ": the answer holds no value")
	}
	return subjectToken{token: token, tokenType: subjectTokenTypeGitHub}, nil
}

func (g *githubActionsSource) describe() string {
	audience := machineAudienceOf
	if hookkit.IsCleanURL(g.audience) {
		audience = g.audience + " (" + machineAudienceVar + ")"
	}
	return "this GitHub Actions run's OIDC token for " + audience + ", asked for at the URL " + actionsRequestURLVar + " names with the token " + actionsRequestToken + " names"
}
