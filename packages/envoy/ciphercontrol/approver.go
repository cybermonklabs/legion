// Package ciphercontrol is the client of the broker's control routes for products outside its tree.
package ciphercontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
)

// LossesTimeout is TellLosses's own limit, in place of the client's. The broker can wait for a lock
// before it ends anything, and a request that is cut off starts from the beginning.
const LossesTimeout = 20 * time.Second

// Approver reads and decides what waits on a person, tells the broker who lost access, and asks for the
// tokens of sessions that came with an agent token. The broker takes the person's login on the caller's word, so a caller names only a person it has
// authenticated itself.
type Approver struct {
	url      string
	token    func() (string, error)
	http     *http.Client
	metadata brokerMetadata
}

// NewApprover calls the broker at brokerURL as the service whose token the token function returns.
// It asks for the token again before each call, since a projected token file is rewritten in place.
// The client's timeout must stay above cipherwire.RelayedDeadline. No call follows a redirect: one
// would take the account token and the request to another address, whose 2xx would then read as the
// broker's yes.
func NewApprover(brokerURL string, token func() (string, error), client *http.Client) *Approver {
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Approver{url: strings.TrimSuffix(brokerURL, "/"), token: token, http: &direct}
}

// Answer is what the broker answered. Body is its bytes, for a caller that passes them on.
type Answer[T any] struct {
	Body json.RawMessage
}

func (a Answer[T]) Read() (T, error) {
	var read T
	if err := json.Unmarshal(a.Body, &read); err != nil {
		return read, fmt.Errorf("read the broker's answer: %w", err)
	}
	return read, nil
}

// RefusedError is an answer that is not 2xx. TellLosses also answers it, with Status alone, for a
// 2xx that is no 204.
type RefusedError struct {
	Status int
	// Refusal is empty where the body is no refusal of the broker's, such as a proxy's page.
	Refusal    cipherwire.Refusal
	Body       json.RawMessage
	RetryAfter string
}

func (e *RefusedError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the broker answered %d %s", e.Status, e.Refusal.Code))
}

var codeShape = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// RefusalLogFields is the part of a refusal that a log line may hold. A code in another form than a
// code's is left out, since whatever answered in the broker's place can put a caller's words there.
func (e *RefusedError) RefusalLogFields() []any {
	fields := []any{"upstream_status", e.Status}
	if codeShape.MatchString(e.Refusal.Code) {
		fields = append(fields, "upstream_code", e.Refusal.Code)
	}
	return fields
}

// Pending lists the requests that wait on approver, and after them those that expired and were not
// dismissed.
func (a *Approver) Pending(ctx context.Context, approver string) (Answer[cipherwire.PendingResponse], error) {
	return list[cipherwire.PendingResponse](ctx, a, "/v1/pending", url.Values{"approver": {approver}, "state": pendingStates("")})
}

// PendingPage is the page of approver's requests to answer: at most Limit of them, by the time they
// were requested, those after the page whose NextAfter was After. State and OldestFirst are the same
// for each page of one list.
type PendingPage struct {
	State       string // "pending", "expired", or "" for both
	OldestFirst bool
	Limit       int // 1 to 200
	After       string
}

// PendingPage answers one page. A broker from before pages answers the whole list, as Pending does.
func (a *Approver) PendingPage(ctx context.Context, approver string, page PendingPage) (Answer[cipherwire.PendingPageResponse], error) {
	query := url.Values{"approver": {approver}, "state": pendingStates(page.State), "limit": {strconv.Itoa(page.Limit)}}
	if page.OldestFirst {
		query.Set("sort", "requested_at")
	}
	if page.After != "" {
		query.Set("after", page.After)
	}
	return list[cipherwire.PendingPageResponse](ctx, a, "/v1/pending", query)
}

// PendingCount counts approver's requests in state, or in both states where it is empty. The broker
// reads the whole list for it.
func (a *Approver) PendingCount(ctx context.Context, approver, state string) (Answer[cipherwire.PendingCountResponse], error) {
	return list[cipherwire.PendingCountResponse](ctx, a, "/v1/pending/count", url.Values{"approver": {approver}, "state": pendingStates(state)})
}

func pendingStates(state string) []string {
	if state == "" {
		return []string{"pending", "expired"}
	}
	return []string{state}
}

// Approve decides for a person in a browser when browser is true; the broker refuses some
// approvals to every other caller.
func (a *Approver) Approve(ctx context.Context, recordID string, decision cipherwire.DecideRequest, browser bool) (Answer[cipherwire.DecisionResponse], error) {
	return post[cipherwire.DecisionResponse](ctx, a, recordPath(recordID, "approve"), decision, browser)
}

func (a *Approver) Deny(ctx context.Context, recordID string, decision cipherwire.DecideRequest, browser bool) (Answer[cipherwire.StateResponse], error) {
	return post[cipherwire.StateResponse](ctx, a, recordPath(recordID, "deny"), decision, browser)
}

func (a *Approver) Dismiss(ctx context.Context, recordID, approver string) (Answer[cipherwire.DismissResponse], error) {
	return post[cipherwire.DismissResponse](ctx, a, recordPath(recordID, "dismiss"), cipherwire.DismissRequest{Approver: approver}, false)
}

func (a *Approver) MachineLookup(ctx context.Context, lookup cipherwire.MachineLookupRequest, browser bool) (Answer[cipherwire.RecordResponse], error) {
	return post[cipherwire.RecordResponse](ctx, a, "/v1/machine-logins/lookup", lookup, browser)
}

func (a *Approver) Grants(ctx context.Context, approver string) (Answer[cipherwire.ApproverGrantsResponse], error) {
	return list[cipherwire.ApproverGrantsResponse](ctx, a, "/v1/grants", url.Values{"approver": {approver}})
}

func (a *Approver) RevokeByApprover(ctx context.Context, grantID, approver string) (Answer[cipherwire.StateResponse], error) {
	return post[cipherwire.StateResponse](ctx, a, "/v1/grants/"+url.PathEscape(grantID)+"/revoke-by-approver", cipherwire.RevokeByApproverRequest{Approver: approver}, false)
}

func (a *Approver) MachineLogins(ctx context.Context, approver string) (Answer[cipherwire.LauncherCredentialsResponse], error) {
	return list[cipherwire.LauncherCredentialsResponse](ctx, a, "/v1/launcher-credentials", url.Values{"approver": {approver}})
}

func (a *Approver) RevokeMachineLogin(ctx context.Context, credentialID, approver string) (Answer[cipherwire.StateResponse], error) {
	return post[cipherwire.StateResponse](ctx, a, "/v1/launcher-credentials/"+url.PathEscape(credentialID)+"/revoke-by-approver", cipherwire.RevokeByApproverRequest{Approver: approver}, false)
}

func (a *Approver) SignIns(ctx context.Context, person string) (Answer[cipherwire.PersonSignInsResponse], error) {
	return list[cipherwire.PersonSignInsResponse](ctx, a, "/v1/person-signins", url.Values{"person": {person}})
}

func (a *Approver) RevokeSignIn(ctx context.Context, signInID, person string) (Answer[cipherwire.PersonSignInRevokedResponse], error) {
	return post[cipherwire.PersonSignInRevokedResponse](ctx, a, "/v1/person-signins/"+url.PathEscape(signInID)+"/revoke", cipherwire.RevokePersonSignInRequest{Person: person}, false)
}

// TellLosses tells the broker of losses. A nil error is the broker's yes to each of them, which is a
// 204 alone: something else can answer any other success in its place.
func (a *Approver) TellLosses(ctx context.Context, losses cipherwire.AccessLosses) error {
	const path = "/v1/access-losses"
	encoded, err := json.Marshal(losses)
	if err != nil {
		return fmt.Errorf("encode the body of POST %s: %w", path, err)
	}
	patient := *a.http
	patient.Timeout = LossesTimeout
	status, _, err := a.exchange(ctx, &patient, http.MethodPost, path, encoded, false)
	if err == nil && status != http.StatusNoContent {
		return &RefusedError{Status: status}
	}
	return err
}

// SessionToken asks for a token of the Envoy hub for a session that has shown the caller an agent token.
// The broker takes the person, the projects and the agent token's id on the caller's word, as it takes an
// approver's login. The answer holds the token.
func (a *Approver) SessionToken(ctx context.Context, request cipherwire.SessionTokenRequest) (Answer[cipherwire.SessionToken], error) {
	return post[cipherwire.SessionToken](ctx, a, "/v1/session-tokens", request, false)
}

func recordPath(recordID, action string) string {
	return "/v1/credential-requests/" + url.PathEscape(recordID) + "/" + action
}

func list[T any](ctx context.Context, a *Approver, path string, query url.Values) (Answer[T], error) {
	body, err := a.call(ctx, http.MethodGet, path+"?"+query.Encode(), nil, false)
	return Answer[T]{Body: body}, err
}

func post[T any](ctx context.Context, a *Approver, path string, request any, browser bool) (Answer[T], error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return Answer[T]{}, fmt.Errorf("encode the body of POST %s: %w", path, err)
	}
	body, err := a.call(ctx, http.MethodPost, path, encoded, browser)
	return Answer[T]{Body: body}, err
}

func (a *Approver) call(ctx context.Context, method, target string, body []byte, browser bool) (json.RawMessage, error) {
	_, answer, err := a.exchange(ctx, a.http, method, target, body, browser)
	return answer, err
}

func (a *Approver) exchange(ctx context.Context, client *http.Client, method, target string, body []byte, browser bool) (int, json.RawMessage, error) {
	token, err := a.token()
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequestWithContext(ctx, method, a.url+target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if browser {
		request.Header.Set(cipherwire.HeaderApproverBrowser, "true")
	}
	return answered(client, request)
}

func answered(client *http.Client, request *http.Request) (status int, answer json.RawMessage, err error) {
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err = io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read the broker's answer to %s %s: %w", request.Method, request.URL.RequestURI(), err)
	}
	if response.StatusCode/100 != 2 {
		// A body that is no refusal leaves Refusal empty, and Body still carries it.
		refusal, _ := cipherwire.DecodeRefusal(answer)
		return 0, nil, &RefusedError{Status: response.StatusCode, Refusal: refusal, Body: answer, RetryAfter: response.Header.Get("Retry-After")}
	}
	return response.StatusCode, answer, nil
}
