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

func RepositoryAPI(endpoint string, repository ghrepo.Repository) string {
	return APIRoot(endpoint) + "/repos/" + repository.String()
}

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

func SetTransport(rt http.RoundTripper) {
	if rt == nil {
		client.Store(nil)
		return
	}
	client.Store(&clients{follow: &http.Client{Transport: rt}, paged: &http.Client{Transport: rt, CheckRedirect: stopAtRedirect}})
}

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

type Client struct {
	Token string
	API   string
	Scope string
	ETags *ETags

	validation *getValidation
}

func (c Client) WithETags(etags *ETags) Client {
	c.ETags = etags
	return c
}

func (c Client) Get(ctx context.Context, path string, into any) error {
	_, _, err := c.call(ctx, http.MethodGet, c.API+path, nil, into)
	return err
}

func (c Client) GetHeaders(ctx context.Context, path string, into any) (http.Header, error) {
	_, headers, err := c.call(ctx, http.MethodGet, c.API+path, nil, into)
	return headers, err
}

type getValidation struct {
	etag       string
	redirected bool
}

// GetConditional checks a validator for the original URL. On a 304 the
// caller uses its saved representation, and into is left unchanged.
func (c Client) GetConditional(ctx context.Context, path, etag string, into any) (nextETag string, unchanged bool, err error) {
	check := getValidation{etag: representationETag(etag)}
	c.validation, c.ETags = &check, nil
	through := *HTTPClient()
	checkRedirect := through.CheckRedirect
	through.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		check.redirected = true
		req.Header.Del("If-None-Match")
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	status, _, _, headers, err := c.exchange(ctx, &through, http.MethodGet, c.API+path, nil, into, restAccept)
	switch {
	case err != nil || check.redirected:
		return "", false, err
	case status == http.StatusNotModified:
		return check.etag, true, nil
	default:
		return representationETag(headers.Get("ETag")), false, nil
	}
}

func representationETag(value string) string {
	quoted := strings.TrimPrefix(value, "W/")
	if len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' || strings.ContainsRune(quoted[1:len(quoted)-1], '"') {
		return ""
	}
	return value
}

func (c Client) GetRaw(ctx context.Context, path string) (string, error) {
	return c.getRaw(ctx, path, 0)
}

var ErrRawTooLarge = errors.New("GitHub's raw response exceeds the byte limit")

func (c Client) GetRawBounded(ctx context.Context, path string, maxBytes int64) (string, error) {
	return c.getRaw(ctx, path, maxBytes+1)
}

func (c Client) getRaw(ctx context.Context, path string, readLimit int64) (string, error) {
	c.ETags = nil
	body := rawBody{readLimit: readLimit}
	if _, _, _, _, err := c.exchange(ctx, HTTPClient(), http.MethodGet, c.API+path, nil, &body, rawAccept); err != nil {
		return "", err
	}
	return string(body.data), nil
}

func (c Client) Post(ctx context.Context, path string, body, into any) error {
	_, err := c.send(ctx, http.MethodPost, path, body, into)
	return err
}

func (c Client) Patch(ctx context.Context, path string, body, into any) error {
	_, err := c.send(ctx, http.MethodPatch, path, body, into)
	return err
}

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

type Budget string

const (
	BudgetCore      Budget = "core"
	BudgetSecondary Budget = "secondary"
)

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

type Page[T any] struct {
	Items    []T
	Next     string
	Redirect string
}

func GetPage[T any](ctx context.Context, c Client, path string) (Page[T], error) {
	base, err := parseBase(c.API)
	if err != nil {
		return Page[T]{}, err
	}
	return getPage[T](ctx, c, base, path, "")
}

func GetPages[T any](ctx context.Context, c Client, path string) ([]T, error) {
	return getPages[T](ctx, c, path, "")
}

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

type rawBody struct {
	data      []byte
	readLimit int64
}

func decode(body []byte, into any) error {
	if raw, ok := into.(*rawBody); ok {
		raw.data = body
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
	if check := c.validation; check != nil && check.etag != "" {
		request.Header.Set("If-None-Match", check.etag)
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
	var source io.Reader = response.Body
	var readLimit int64
	if raw, ok := into.(*rawBody); ok && raw.readLimit > 0 && response.StatusCode >= 200 && response.StatusCode <= 299 {
		readLimit = raw.readLimit
		source = io.LimitReader(source, readLimit)
	}
	answer, err := io.ReadAll(source)
	if readLimit > 0 && int64(len(answer)) == readLimit {
		return 0, "", "", response.Header, ErrRawTooLarge
	}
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
	if check := c.validation; response.StatusCode == http.StatusNotModified && check != nil && check.etag != "" && !check.redirected {
		return http.StatusNotModified, "", "", response.Header, nil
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

func AnswerOf(method, path string, response *http.Response, body []byte) *Answer {
	refused := &Answer{Method: method, Path: path, Status: response.StatusCode, Body: strings.TrimSpace(string(body)),
		RateLimited: RateLimited(response, body), RetryAfter: retryAfter(response, body, time.Now()), Limit: limitHeaders(response.Header)}
	if refused.RateLimited {
		refused.Budget = spent(response.Header, body)
	}
	return refused
}

func (c Client) answerPath(target *url.URL) string { return PathUnder(c.API, target) }

func PathUnder(api string, target *url.URL) string {
	if base, err := url.Parse(api); err == nil {
		if rest, found := strings.CutPrefix(target.Path, base.Path); found && strings.HasPrefix(rest, "/") {
			return rest
		}
	}
	return target.Path
}

var secondaryLimitMessages = []string{"secondary rate limit", "secondary rate-limit", "abuse detection mechanism"}

func RateLimited(response *http.Response, body []byte) bool {
	if response.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if response.StatusCode != http.StatusForbidden {
		return false
	}
	return RateLimitSignals(response, body)
}

func RateLimitSignals(response *http.Response, body []byte) bool {
	return limitSignals(response.Header, string(body))
}

func limitSignals(headers http.Header, text string) bool {
	return headers.Get("X-RateLimit-Remaining") == "0" || headers.Get("Retry-After") != "" || NamesSecondaryLimit(text)
}

func Limit(response *http.Response, body []byte) (bool, Budget) {
	if !RateLimited(response, body) {
		return false, ""
	}
	return true, spent(response.Header, body)
}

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

func NamesTimeout(err error) bool {
	var answer *Answer
	return errors.As(err, &answer) && strings.Contains(strings.ToLower(answer.Body), timeoutMessage)
}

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

type LimitHeaders struct {
	RetryAfter string
	Limit      string
	Remaining  string
	Reset      string
	Resource   string
}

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
