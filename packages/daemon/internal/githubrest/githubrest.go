// Package githubrest is the daemon's client for GitHub's REST API with an installation token: one
// repository's, and the installation's own calls under the API root. appauth mints those tokens
// with its own client.
package githubrest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// RepositoryAPI is repository's REST base under endpoint, GitHub's API root; empty is
// https://api.github.com.
func RepositoryAPI(endpoint string, repository ghrepo.Repository) string {
	return APIRoot(endpoint) + "/repos/" + repository.String()
}

// APIRoot is GitHub's REST root endpoint names, its trailing slashes trimmed, the base of a call
// that names no repository, such as an installation's own repositories or its rate limits: an
// endpoint that is empty once trimmed is https://api.github.com. The daemon's token manager takes
// its own base from it too (appauth.New), so the two never read one endpoint two ways.
func APIRoot(endpoint string) string {
	if endpoint = strings.TrimRight(endpoint, "/"); endpoint == "" {
		return "https://api.github.com"
	}
	return endpoint
}

type clients struct{ follow, paged *http.Client }

var client atomic.Pointer[clients]

var unfollowed = &http.Client{CheckRedirect: stopAtRedirect}

func stopAtRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// SetTransport makes every call of every Client go through rt, nil for http.DefaultClient's own,
// which is what a process that never calls it gets. The daemon's boot sets it to its GitHub rate
// counter's transport (githubrate.Counter.Transport), so each call a workflow read makes with an
// installation token counts on that installation's budget, GetPage's among them. This process-wide
// transport belongs to the daemon's one workflow; separate workflows cannot count through separate
// transports in one process. A failed boot resets it, and tests that set it restore it with
// SetTransport(nil). It is safe to replace while calls run: each call reads the client once, as it
// starts.
func SetTransport(rt http.RoundTripper) {
	if rt == nil {
		client.Store(nil)
		return
	}
	client.Store(&clients{follow: &http.Client{Transport: rt}, paged: &http.Client{Transport: rt, CheckRedirect: stopAtRedirect}})
}

// HTTPClient is the client every Client call but a page read's goes through now: one on the
// transport SetTransport set, else http.DefaultClient. It is for a daemon reader of GitHub that
// builds its own requests, such as the leak check's read of a tarball (leakguard.Source), so its
// calls count as every Client call does. It follows redirects Go's own way, as http.DefaultClient
// does, dropping Authorization on the way to another host.
func HTTPClient() *http.Client {
	if held := client.Load(); held != nil {
		return held.follow
	}
	return http.DefaultClient
}

func pagedClient() *http.Client {
	if held := client.Load(); held != nil {
		return held.paged
	}
	return unfollowed
}

// Client calls GitHub with an installation token. Its API is a REST base, which Get, GetHeaders,
// Post, PostStatus, Patch, GetPage, GetPages and GetListPages take paths under: a repository's
// (RepositoryAPI), or GitHub's root (APIRoot) for a call that names no repository. An empty
// endpoint is api.github.com. A client whose API is GitHub's GraphQL endpoint (GraphQLEndpoint)
// sends queries (GraphQL) instead.
//
// ETags, when set, makes every GET the client sends conditional: it carries the ETag GitHub last
// answered for the same URL under the same Scope (If-None-Match), and GitHub's 304, which says the
// answer has not changed and costs none of the token's rate limit, is read as that earlier answer
// (ETags.keep). Nil sends every GET whole. WithETags sets it for one read. Scope names, with no
// secret, what the token may read - its App, its installation's owner and its permissions - so
// that clients of two scopes sharing one ETags never answer each other's reads: a token minted
// again in the same scope keeps the answers kept before it. A client with no Scope sends every GET
// whole, ETags or not, since nothing would keep its answers apart from another client's.
type Client struct {
	Token string
	API   string
	Scope string
	ETags *ETags
}

// WithETags is the client with every GET conditional on what etags kept for its Scope
// (Client.ETags), which a client with no Scope ignores.
func (c Client) WithETags(etags *ETags) Client {
	c.ETags = etags
	return c
}

// Get reads path under the client's REST base into into. An answer other than 2xx is an *Answer.
func (c Client) Get(ctx context.Context, path string, into any) error {
	_, _, err := c.call(ctx, http.MethodGet, c.API+path, nil, into)
	return err
}

// GetHeaders is Get, also returning the headers of GitHub's answer, whatever its status: what a
// caller reads the rate limit an answer names from, as the daemon's rate reading reads the core
// counter (githubrate.CoreBucket) from an installation's repository listing, whose answer it reads
// into into, and from its workflows read, which an answer other than 2xx names as well. A call
// that got no answer returns no headers.
func (c Client) GetHeaders(ctx context.Context, path string, into any) (http.Header, error) {
	_, headers, err := c.call(ctx, http.MethodGet, c.API+path, nil, into)
	return headers, err
}

// GetRaw reads path under the client's REST base with GitHub's raw media type (rawAccept) and
// answers GitHub's body as it sent it, not decoded from JSON: the contents API's own bytes of a
// file. Its GET is never conditional, whatever ETags the client holds, since what ETags keep is
// keyed by URL alone and a raw answer is not the JSON one of the same URL. An answer other than
// 2xx is an *Answer.
func (c Client) GetRaw(ctx context.Context, path string) (string, error) {
	c.ETags = nil
	var body rawBody
	if _, _, _, _, err := c.exchange(ctx, HTTPClient(), http.MethodGet, c.API+path, nil, &body, rawAccept); err != nil {
		return "", err
	}
	return string(body), nil
}

// Post sends body, as JSON, to path under the client's API, and reads GitHub's answer into into
// when into is not nil. An answer other than 2xx is an *Answer.
func (c Client) Post(ctx context.Context, path string, body, into any) error {
	_, err := c.send(ctx, http.MethodPost, path, body, into)
	return err
}

// Patch sends body, as JSON, to path under the client's API with PATCH, and reads GitHub's answer
// into into when into is not nil. An answer other than 2xx is an *Answer.
func (c Client) Patch(ctx context.Context, path string, body, into any) error {
	_, err := c.send(ctx, http.MethodPatch, path, body, into)
	return err
}

// PostStatus is Post that answers GitHub's 2xx status too, for a write GitHub answers with one of
// two statuses that mean two things: POST /merges is 201 with the merge commit, or 204, which
// carries no body, when the base holds the head already. A 204 reads nothing into into. An answer
// other than 2xx is an *Answer, and the status 0.
func (c Client) PostStatus(ctx context.Context, path string, body, into any) (int, error) {
	return c.send(ctx, http.MethodPost, path, body, into)
}

func (c Client) send(ctx context.Context, method, path string, body, into any) (int, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("encode %s %s: %w", method, path, err)
	}
	status, _, err := c.call(ctx, method, c.API+path, encoded, into)
	return status, err
}

// Budget is the GitHub rate-limit budget a call spends: the REST API's core budget, or GitHub's
// secondary limit, which every call of the token meets.
type Budget string

const (
	BudgetCore      Budget = "core"
	BudgetSecondary Budget = "secondary"
)

// RetryAfter is how long GitHub asks the caller to wait, and the budget its limit spent, when err
// carries GitHub's rate limit: an *Answer that is one. Any other error is no limit: zero, and no
// budget.
func RetryAfter(err error) (time.Duration, Budget) {
	var answer *Answer
	if errors.As(err, &answer) && answer.RateLimited {
		return answer.RetryAfter, answer.Budget
	}
	return 0, ""
}

func spent(headers http.Header, body []byte) Budget {
	if NamesSecondaryLimit(string(body)) || headers.Get("Retry-After") != "" || headers.Get("X-RateLimit-Remaining") != "0" {
		return BudgetSecondary
	}
	if resource := headers.Get("X-RateLimit-Resource"); resource != "" {
		return Budget(resource)
	}
	return BudgetCore
}

// Page is one page of the JSON list GitHub answers at a path (GetPage): its items, and the next
// page's URL its Link header names, "" on the last page. A redirect GitHub answered instead is
// Redirect, the URL it names, with no items: the page is the GET of that URL, which the caller
// sends as a request of its own. GetPage takes Next and Redirect as its path, as they are.
type Page[T any] struct {
	Items    []T
	Next     string
	Redirect string
}

// GetPage reads one page of the JSON array GitHub answers at path, a hundred items to a page, with
// one GET and never another: path is a path under the client's REST base, or a Next or Redirect an
// earlier page named. A redirect is not followed: it is the page's Redirect, for the caller to send
// as a request of its own. A path, a next page or a redirect on another scheme or host than the
// REST base's is refused before any request goes there, so the token goes nowhere but the API it
// was configured for. A reader that keeps a budget of GETs so counts a redirect's GET as one, and
// saves Next between its turns.
func GetPage[T any](ctx context.Context, c Client, path string) (Page[T], error) {
	base, err := parseBase(c.API)
	if err != nil {
		return Page[T]{}, err
	}
	return getPage[T](ctx, c, base, path, "")
}

// GetPages reads every page of the JSON array GitHub answers at path, a hundred items to a page,
// following the Link header's rel="next" until GitHub names none.
func GetPages[T any](ctx context.Context, c Client, path string) ([]T, error) {
	return getPages[T](ctx, c, path, "")
}

// GetListPages reads every page of the list GitHub answers at path as the field of a JSON object,
// as its check-run and workflow-run lists answer ({"total_count": n, "check_runs": [...]}), paged as
// GetPages pages an array. An answer without the field is an error, never an empty list.
func GetListPages[T any](ctx context.Context, c Client, path, field string) ([]T, error) {
	return getPages[T](ctx, c, path, field)
}

const maxRedirects = 10

func getPages[T any](ctx context.Context, c Client, path, field string) ([]T, error) {
	base, err := parseBase(c.API)
	if err != nil {
		return nil, err
	}
	var all []T
	redirects := 0
	for target := path; target != ""; {
		page, err := getPage[T](ctx, c, base, target, field)
		if err != nil {
			return nil, err
		}
		if page.Redirect != "" {
			if redirects++; redirects == maxRedirects {
				return nil, fmt.Errorf("GET %s: stopped after %d redirects", path, maxRedirects)
			}
			target = page.Redirect
			continue
		}
		redirects = 0
		all = append(all, page.Items...)
		target = page.Next
	}
	return all, nil
}

func parseBase(api string) (*url.URL, error) {
	base, err := url.Parse(api)
	if err != nil {
		return nil, fmt.Errorf("parse the REST base %q: %w", api, err)
	}
	return base, nil
}

func getPage[T any](ctx context.Context, c Client, base *url.URL, path, field string) (Page[T], error) {
	target := path
	if continuation, err := url.Parse(path); err == nil && continuation.IsAbs() {
		if !sameOrigin(continuation, base) {
			return Page[T]{}, offOrigin(path, "it", base)
		}
	} else {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		target = c.API + path + separator + "per_page=100"
	}
	var page []T
	var object map[string]json.RawMessage
	var into any = &page
	if field != "" {
		into = &object
	}
	_, next, redirect, _, err := c.exchange(ctx, pagedClient(), http.MethodGet, target, nil, into, restAccept)
	if err != nil {
		return Page[T]{}, err
	}
	if redirect != "" {
		if !onOrigin(redirect, base) {
			return Page[T]{}, offOrigin(path, fmt.Sprintf("GitHub's redirect to %q", redirect), base)
		}
		return Page[T]{Redirect: redirect}, nil
	}
	if field != "" {
		list, ok := object[field]
		if !ok {
			return Page[T]{}, fmt.Errorf("GitHub answered GET %s with no %q list", path, field)
		}
		if err := json.Unmarshal(list, &page); err != nil {
			return Page[T]{}, fmt.Errorf("decode the %q list GitHub answered GET %s with: %w", field, path, err)
		}
	}
	if next != "" && !onOrigin(next, base) {
		return Page[T]{}, offOrigin(path, fmt.Sprintf("GitHub's next page %q", next), base)
	}
	return Page[T]{Items: page, Next: next}, nil
}

func offOrigin(path, what string, base *url.URL) error {
	return fmt.Errorf("GET %s: %s is not on %s://%s, the only origin sent the token", path, what, base.Scheme, base.Host)
}

func onOrigin(raw string, base *url.URL) bool {
	target, err := url.Parse(raw)
	return err == nil && sameOrigin(target, base)
}

func sameOrigin(target, base *url.URL) bool {
	return target.Scheme == base.Scheme && strings.EqualFold(target.Host, base.Host)
}

const restAccept = "application/vnd.github+json"

const rawAccept = "application/vnd.github.raw+json"

type rawBody []byte

func decode(body []byte, into any) error {
	if raw, ok := into.(*rawBody); ok {
		*raw = body
		return nil
	}
	return json.Unmarshal(body, into)
}

func (c Client) call(ctx context.Context, method, target string, body []byte, into any) (int, http.Header, error) {
	status, _, _, headers, err := c.exchange(ctx, HTTPClient(), method, target, body, into, restAccept)
	return status, headers, err
}

func (c Client) exchange(ctx context.Context, through *http.Client, method, target string, body []byte, into any, accept string) (status int, next, redirect string, headers http.Header, err error) {
	var retainAnswer func([]byte, bool)
	if accept == graphQLAccept {
		if observer, ok := through.Transport.(interface {
			GraphQLBufferedReceipt(context.Context) (context.Context, func([]byte, bool))
		}); ok {
			ctx, retainAnswer = observer.GraphQLBufferedReceipt(ctx)
			defer retainAnswer(nil, false)
		}
	}
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return 0, "", "", nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.Token)
	request.Header.Set("Accept", accept)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	var kept etagEntry
	conditional := method == http.MethodGet && c.ETags != nil && c.Scope != ""
	cacheKey := c.Scope + " " + target
	if conditional {
		var found bool
		if kept, found = c.ETags.lookup(cacheKey); found {
			request.Header.Set("If-None-Match", kept.etag)
		}
	}
	response, err := through.Do(request)
	if err != nil {
		return 0, "", "", nil, err
	}
	defer response.Body.Close()
	if location := response.Header.Get("Location"); location != "" && redirected(response.StatusCode) {
		if response.ContentLength == -1 || response.ContentLength <= redirectDrain {
			_, _ = io.CopyN(io.Discard, response.Body, redirectDrain)
		}
		resolved, err := request.URL.Parse(location)
		if err != nil {
			return 0, "", "", response.Header, fmt.Errorf("%s %s: GitHub's redirect to %q: %w", method, c.answerPath(request.URL), location, err)
		}
		return 0, "", resolved.String(), response.Header, nil
	}
	answer, err := io.ReadAll(response.Body)
	if retainAnswer != nil {
		retainAnswer(answer, err == nil)
	}
	if err != nil {
		return 0, "", "", response.Header, err
	}
	if response.StatusCode == http.StatusNotModified && kept.etag != "" {
		if into == nil {
			return http.StatusOK, kept.next, "", response.Header, nil
		}
		return http.StatusOK, kept.next, "", response.Header, decode(kept.body, into)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return 0, "", "", response.Header, c.refusal(method, request.URL, response, answer)
	}
	next = nextPage(response.Header.Get("Link"))
	if conditional {
		c.ETags.keep(cacheKey, response.Header.Get("ETag"), answer, next)
	}
	if into == nil || response.StatusCode == http.StatusNoContent {
		return response.StatusCode, next, "", response.Header, nil
	}
	return response.StatusCode, next, "", response.Header, decode(answer, into)
}

const redirectDrain = 2 << 10

func redirected(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func (c Client) refusal(method string, target *url.URL, response *http.Response, body []byte) *Answer {
	return AnswerOf(method, c.answerPath(target), response, body)
}

// AnswerOf is response, GitHub's answer other than 2xx to method at path, whose body is body, as an
// *Answer: the status, the body as GitHub sent it, the rate-limit headers as GitHub sent them,
// whether the answer is GitHub's rate limit (RateLimited) and, when it is, how long to wait
// (retryAfter) and which budget it spent (spent) — the REST API's core budget when GitHub names no
// other. Client builds every answer it returns with it, and appauth builds the one its own errors
// carry (appauth.AnswerError), so both read GitHub's answers one way.
func AnswerOf(method, path string, response *http.Response, body []byte) *Answer {
	refused := &Answer{Method: method, Path: path, Status: response.StatusCode, Body: strings.TrimSpace(string(body)),
		RateLimited: RateLimited(response, body), RetryAfter: retryAfter(response, body, time.Now()), Limit: limitHeaders(response.Header)}
	if refused.RateLimited {
		refused.Budget = spent(response.Header, body)
	}
	return refused
}

func (c Client) answerPath(target *url.URL) string { return PathUnder(c.API, target) }

// PathUnder is the path an Answer names for target, its query left out: the path under api, or
// GitHub's whole path for a URL outside it, such as a later page GitHub names under
// /repositories/<id>/. Client names its answers' paths so (answerPath), and appauth names those its
// errors carry so under its own base URL (appauth.AnswerError).
func PathUnder(api string, target *url.URL) string {
	if base, err := url.Parse(api); err == nil {
		if rest, found := strings.CutPrefix(target.Path, base.Path); found && strings.HasPrefix(rest, "/") {
			return rest
		}
	}
	return target.Path
}

var secondaryLimitMessages = []string{"secondary rate limit", "secondary rate-limit", "abuse detection mechanism"}

// RateLimited says whether response, whose body is body, is GitHub's rate limit: a 429, or a 403
// carrying x-ratelimit-remaining: 0 or a retry-after, or one whose body says it is the secondary
// limit, which GitHub's REST documentation allows with neither header set. Those are the statuses
// GitHub documents a limit on; a caller that reads another status as an answer of its own asks
// RateLimitSignals before it does.
func RateLimited(response *http.Response, body []byte) bool {
	if response.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if response.StatusCode != http.StatusForbidden {
		return false
	}
	return RateLimitSignals(response, body)
}

// RateLimitSignals says whether response's headers or its body, body, carry GitHub's rate limit,
// whatever the status: x-ratelimit-remaining: 0, a retry-after, or a body naming the secondary
// limit. A status GitHub does not document a limit on still means the limit and not the answer
// when it carries one of these, so a caller reading such a status as a verdict of its own
// (appauth's 422 for a permission set) asks this first.
func RateLimitSignals(response *http.Response, body []byte) bool {
	return limitSignals(response.Header, string(body))
}

func limitSignals(headers http.Header, text string) bool {
	return headers.Get("X-RateLimit-Remaining") == "0" || headers.Get("Retry-After") != "" || NamesSecondaryLimit(text)
}

// Limit is whether response, whose body is body, is GitHub's rate limit (RateLimited), and the
// budget the limit spent (spent): the reading this package gives its own answers, for a caller
// that reads GitHub's answers through another client, as the leak guard reads them through gh.
func Limit(response *http.Response, body []byte) (bool, Budget) {
	if !RateLimited(response, body) {
		return false, ""
	}
	return true, spent(response.Header, body)
}

// NamesSecondaryLimit says whether text, a GitHub answer's body or error message, says it is
// GitHub's secondary rate limit (secondaryLimitMessages).
func NamesSecondaryLimit(text string) bool {
	message := strings.ToLower(text)
	for _, named := range secondaryLimitMessages {
		if strings.Contains(message, named) {
			return true
		}
	}
	return false
}

const timeoutMessage = "couldn't respond to your request in time"

// NamesTimeout says whether err carries GitHub's answer that a request ran out of the time it
// gives one: an *Answer, however the caller wrapped it, whose body says so (timeoutMessage).
func NamesTimeout(err error) bool {
	var answer *Answer
	return errors.As(err, &answer) && strings.Contains(strings.ToLower(answer.Body), timeoutMessage)
}

// Answered says whether err, the outcome of a call, is an answer GitHub gave: nil, the data it
// answered; an answer other than 2xx (*Answer); or a 200 whose errors name what GitHub could not
// answer (GraphQLErrors). Anything else - a connection that failed, a deadline that ended the
// call, a token that could not be minted for it - reached no answer of GitHub's.
func Answered(err error) bool {
	var answer *Answer
	var graphQLErrors GraphQLErrors
	return err == nil || errors.As(err, &answer) || errors.As(err, &graphQLErrors)
}

func retryAfter(response *http.Response, body []byte, now time.Time) time.Duration {
	if !RateLimited(response, body) {
		return 0
	}
	wait, _ := limitHeaders(response.Header).WaitAt(now)
	return wait
}

func nextPage(link string) string {
	for _, part := range strings.Split(link, ",") {
		target, params, found := strings.Cut(strings.TrimSpace(part), ";")
		if found && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}

// Answer is a GitHub REST answer other than 2xx: the request's method and path (its query left
// out), GitHub's HTTP status, the body GitHub sent with it, the rate-limit headers GitHub sent with
// it (Limit), and whether it is a rate limit, which every further call on the same token meets
// until the limit resets, with how long GitHub asks the caller to wait before its next call
// (retryAfter; zero when it is not one) and the budget the limit spent (empty when it is not one).
type Answer struct {
	Method      string
	Path        string
	Status      int
	Body        string
	RateLimited bool
	RetryAfter  time.Duration
	Budget      Budget
	Limit       LimitHeaders
}

// LimitHeaders is the rate-limit headers of a GitHub answer as GitHub sent them, "" for each it did
// not send: Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset (an epoch
// second) and X-RateLimit-Resource. RetryAfter and Budget are what the client reads from them and
// decides by; the headers are kept as received so that a log of a refusal names the limit that
// refused it in GitHub's own words, including where they disagree with the body, and so that a
// caller keeping time on a clock of its own reads GitHub's wait at its own time (WaitAt).
type LimitHeaders struct {
	RetryAfter string
	Limit      string
	Remaining  string
	Reset      string
	Resource   string
}

// WaitAt is the wait these headers ask for at now, as GitHub's REST documentation's "Exceeding the
// rate limit" reads them, and whether they name when the limit ends (named): Retry-After's seconds,
// at most maxRetryAfter; else, with no call left (X-RateLimit-Remaining 0), until the
// X-RateLimit-Reset epoch second, at most an hour, GitHub's primary rate limit's window, so a
// clock behind GitHub's never stretches the wait past it. Else a minute, the least a secondary
// limit named by its message alone is waited, and named false; a reset already past at now names
// no time either. An answer's RetryAfter is this at the host's time when the answer arrived, a
// REST answer's (retryAfter) and a GraphQL rate limit's, which GitHub answers 200 with
// (Client.GraphQL); internal/daemon's startWaits reads it at the time of its own clock, on which
// it waits, and waits its own time where named is false.
func (l LimitHeaders) WaitAt(now time.Time) (wait time.Duration, named bool) {
	if seconds, err := strconv.ParseInt(l.RetryAfter, 10, 64); err == nil && seconds > 0 {
		return time.Duration(min(seconds, int64(maxRetryAfter/time.Second))) * time.Second, true
	}
	if l.Remaining == "0" {
		if reset, err := strconv.ParseInt(l.Reset, 10, 64); err == nil {
			if wait := time.Unix(reset, 0).Sub(now); wait > 0 {
				return min(wait, time.Hour), true
			}
		}
	}
	return time.Minute, false
}

const maxRetryAfter = 24 * time.Hour

func limitHeaders(headers http.Header) LimitHeaders {
	return LimitHeaders{
		RetryAfter: headers.Get("Retry-After"), Limit: headers.Get("X-RateLimit-Limit"), Remaining: headers.Get("X-RateLimit-Remaining"),
		Reset: headers.Get("X-RateLimit-Reset"), Resource: headers.Get("X-RateLimit-Resource"),
	}
}

func (a *Answer) Error() string {
	return fmt.Sprintf("GitHub answered %s %s with %d: %s", a.Method, a.Path, a.Status, a.Body)
}
