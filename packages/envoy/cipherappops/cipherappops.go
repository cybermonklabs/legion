package cipherappops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const Path = "/v1/github/app-operations"

type Account interface {
	Read() (string, error)
}

type Client struct {
	URL     string
	Account Account
	HTTP    *http.Client
}

func New(baseURL string, account Account) *Client {
	return &Client{
		URL:     strings.TrimSuffix(baseURL, "/"),
		Account: account,
		HTTP:    &http.Client{Timeout: wire.RequestDeadline + wire.RequestWriteMargin},
	}
}

type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// RefusedError is a refusal of the broker's own, never GitHub's answer. Message carries the
// broker's own words; Reason, Policies and Revision carry a policy decision's refusal instead:
// why the operation was refused (forbid, none, error or invalid-request), the policies of that
// reason, each once and sorted, and the policy revision the broker decided at. A refusal of one
// kind leaves the other kind's fields empty.
type RefusedError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter string
	Reason     string
	Policies   []string
	Revision   string
}

func (e *RefusedError) Error() string {
	detail := e.Message
	if detail == "" && e.Reason != "" {
		detail = "the policy refused it: " + e.Reason
		if len(e.Policies) != 0 {
			detail += " (" + strings.Join(e.Policies, ", ") + ")"
		}
		if e.Revision != "" {
			detail += " at revision " + e.Revision
		}
	}
	return fmt.Sprintf("the broker refused the GitHub App operation: %d %s: %s", e.Status, e.Code, detail)
}

func (c *Client) GetApp(ctx context.Context) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
}

func (c *Client) ListInstallations(ctx context.Context, page, perPage int) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationListInstallations, Page: page, PerPage: perPage})
}

func (c *Client) GetInstallation(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetInstallation, InstallationID: id})
}

func (c *Client) GetRepositoryInstallation(ctx context.Context, owner, repo string) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetRepositoryInstallation, Owner: owner, Repo: repo})
}

func (c *Client) ListHookDeliveries(ctx context.Context, perPage int, cursor string) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationListHookDeliveries, PerPage: perPage, Cursor: cursor})
}

func (c *Client) GetHookDelivery(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationGetHookDelivery, DeliveryID: id})
}

func (c *Client) RedeliverHookDelivery(ctx context.Context, id int64) (Answer, error) {
	return c.do(ctx, wire.AppOperationRequest{Operation: wire.AppOperationRedeliverHookDelivery, DeliveryID: id})
}

func NextCursor(answer Answer) (string, bool) {
	target, ok := nextLinkTarget(answer.Header)
	if !ok {
		return "", false
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return "", false
	}
	cursor := parsed.Query().Get("cursor")
	return cursor, cursor != ""
}

func HasNext(answer Answer) bool {
	_, ok := nextLinkTarget(answer.Header)
	return ok
}

func nextLinkTarget(headers http.Header) (string, bool) {
	for _, value := range headers.Values("Link") {
		for link := range strings.SplitSeq(value, ",") {
			target, params, found := strings.Cut(strings.TrimSpace(link), ";")
			if !found || !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") || !nextRelation(params) {
				continue
			}
			return target[1 : len(target)-1], true
		}
	}
	return "", false
}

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
	answered, err := io.ReadAll(io.LimitReader(response.Body, wire.AppOperationAnswerLimit+1))
	if err != nil {
		return Answer{}, fmt.Errorf("cipherappops: read %s's answer: %w", body.Operation, err)
	}
	if response.Header.Get(wire.HeaderUpstream) == wire.UpstreamGitHub {
		return Answer{Status: response.StatusCode, Header: response.Header, Body: answered}, nil
	}
	refused := &RefusedError{Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}
	var named struct {
		Code     string   `json:"code"`
		Error    string   `json:"error"`
		Reason   string   `json:"reason"`
		Policies []string `json:"policies"`
		Revision string   `json:"revision"`
	}
	if json.Unmarshal(answered, &named) == nil {
		refused.Code, refused.Message = named.Code, named.Error
		refused.Reason, refused.Policies, refused.Revision = named.Reason, named.Policies, named.Revision
	}
	return Answer{}, refused
}
