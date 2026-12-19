// Package cipherappops is the client of the broker's GitHub App operations (POST
// /v1/github/app-operations): each operation a caller may name, sent with the caller's own identity
// token, the account BROKER_API_ACCOUNTS lists it under, and answered as GitHub answered it, or as
// the broker's refusal. The broker decides the App, signs its JSON Web Token and sends GitHub the
// request, so the caller holds no key and sees no token. It sits at the module's root so that a
// module outside github.com/sjawhar/envoy, the daemon's, can import it, and Dispatch, which reaches
// the broker only through its published packages, can too.
package cipherappops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/redact"
)

// Path is the route the client calls, under the broker's base URL.
const Path = "/v1/github/app-operations"

// Account reads the bearer every call presents: the caller's own identity token, a projected
// Kubernetes ServiceAccount token or a Google identity token, read again at each call since both
// rotate.
type Account interface {
	Read() (string, error)
}

// Client sends App operations to the broker at URL as Account. HTTP's timeout bounds a call past
// the broker's own bound on it (wire.RequestDeadline) and the time it is given to write its answer
// (wire.RequestWriteMargin); the caller's context ends a call sooner.
type Client struct {
	URL     string
	Account Account
	HTTP    *http.Client
}

// New is a Client of the broker at baseURL, presenting account's token.
func New(baseURL string, account Account) *Client {
	return &Client{
		URL:     strings.TrimSuffix(baseURL, "/"),
		Account: account,
		HTTP:    &http.Client{Timeout: wire.RequestDeadline + wire.RequestWriteMargin},
	}
}

// Answer is GitHub's own answer to an operation, whatever its status: a 404 or a 403 of GitHub's
// is an Answer and no error. Header holds the headers the broker carries of GitHub's
// (Content-Type, Link, Retry-After, every X-RateLimit-* and X-GitHub-Request-Id) beside the
// broker's own answer id.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// RefusedError is the broker's own refusal of an operation, refused before it was sent or given no
// answer, or no whole one, by GitHub: its status, its code and message, and the Retry-After it
// asked for, "" for none. The code and the message are the broker's words, held as
// redact.RemoteText with the record of the request (redact.Answer.Decode): Error prints them only
// as the rule reads them, and a caller tells refusals apart by the code as it came (HasCode).
type RefusedError struct {
	Status     int
	code       redact.RemoteText
	message    redact.RemoteText
	RetryAfter string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("the broker refused the GitHub App operation: %d %s: %s", e.Status, e.code, e.message)
}

// HasCode reports whether the broker refused with code, compared as it came. It answers no text.
func (e *RefusedError) HasCode(code string) bool { return e.code.Equal(code) }

// GetApp is GET /app: the App's id, slug and owner.
func (c *Client) GetApp(ctx context.Context) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
}

// ListInstallations is GET /app/installations: page page of the App's installations, perPage of
// them, 1 to 100.
func (c *Client) ListInstallations(ctx context.Context, page, perPage int) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationListInstallations, Page: page, PerPage: perPage})
}

// GetInstallation is GET /app/installations/{id}.
func (c *Client) GetInstallation(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetInstallation, InstallationID: id})
}

// GetRepositoryInstallation is GET /repos/{owner}/{repo}/installation: the installation of the App
// that reaches the repository, GitHub's 404 where none does.
func (c *Client) GetRepositoryInstallation(ctx context.Context, owner, repo string) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetRepositoryInstallation, Owner: owner, Repo: repo})
}

// ListHookDeliveries is GET /app/hook/deliveries: perPage of the App webhook's attempts, 1 to 100,
// newest first, from the page cursor names, "" for the first; NextCursor reads the next page's
// cursor from the answer.
func (c *Client) ListHookDeliveries(ctx context.Context, perPage int, cursor string) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationListHookDeliveries, PerPage: perPage, Cursor: cursor})
}

// GetHookDelivery is GET /app/hook/deliveries/{id}.
func (c *Client) GetHookDelivery(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetHookDelivery, DeliveryID: id})
}

// RedeliverHookDelivery is POST /app/hook/deliveries/{id}/attempts, which the broker sends GitHub
// once and never again on its own: an Answer of 202 is GitHub's acceptance, and a RefusedError of
// UPSTREAM_UNAVAILABLE is a request GitHub may or may not have acted on.
func (c *Client) RedeliverHookDelivery(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationRedeliverHookDelivery, DeliveryID: id})
}

// NextCursor is the cursor of the page after answer's, which a listing of the App webhook's
// deliveries names in the rel="next" link of its Link header, and false at the last page.
func NextCursor(answer Answer) (string, bool) {
	for _, value := range answer.Header.Values("Link") {
		for link := range strings.SplitSeq(value, ",") {
			target, params, found := strings.Cut(strings.TrimSpace(link), ";")
			if !found || !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") || !nextRelation(params) {
				continue
			}
			parsed, err := url.Parse(strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">"))
			if err != nil {
				return "", false
			}
			cursor := parsed.Query().Get("cursor")
			return cursor, cursor != ""
		}
	}
	return "", false
}

// nextRelation is whether a link's parameters name rel="next" among its relation types.
func nextRelation(params string) bool {
	for param := range strings.SplitSeq(params, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(param), "=")
		if !found || !strings.EqualFold(name, "rel") {
			continue
		}
		for relation := range strings.FieldsSeq(strings.Trim(value, `"`)) {
			if strings.EqualFold(relation, "next") {
				return true
			}
		}
	}
	return false
}

// do sends body and answers GitHub's answer, the broker's refusal as a *RefusedError, or the
// failure of the call itself: the caller's token unread, or no answer of the broker's.
func (c *Client) do(ctx context.Context, body wire.AppOperationRequest) (Answer, error) {
	token, err := c.Account.Read()
	if err != nil {
		return Answer{}, err
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return Answer{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+Path, bytes.NewReader(encoded))
	if err != nil {
		return Answer{}, fmt.Errorf("cipherappops: build %s: %w", body.Operation, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.HTTP.Do(request)
	if err != nil {
		return Answer{}, fmt.Errorf("cipherappops: %s: %w", body.Operation, err)
	}
	defer response.Body.Close()
	answer, err := redact.ReadAnswer(response, wire.AppOperationAnswerLimit+1)
	if err != nil && !errors.Is(err, redact.ErrAnswerTooLarge) {
		return Answer{}, fmt.Errorf("cipherappops: read %s's answer: %w", body.Operation, err)
	}
	if response.Header.Get(wire.HeaderUpstream) == wire.UpstreamGitHub {
		var answered bytes.Buffer
		_, _ = answer.StreamTo(&answered)
		return Answer{Status: response.StatusCode, Header: response.Header, Body: answered.Bytes()}, nil
	}
	refused := &RefusedError{Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}
	var named struct {
		Code  redact.RemoteText `json:"code"`
		Error redact.RemoteText `json:"error"`
	}
	if answer.Decode(&named) == nil {
		refused.code, refused.message = named.Code, named.Error
	}
	return Answer{}, refused
}
