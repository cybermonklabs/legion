package brokercall

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// MaxTargetRepositories is the most repositories one request's target names
// (record.MaxTargetLocations), all of one account.
const MaxTargetRepositories = record.MaxTargetLocations

// GrantAsk is a service's request for a grant of one profile entry (Client.Grant).
type GrantAsk struct {
	// Entry is the profile entry asked for, the request's one name.
	Entry string
	// Targets narrows the entry, each ACCOUNT or ACCOUNT/REPOSITORY as a person types one, all of
	// one account, read into the request's locations by record.TargetLocations; nil for none.
	Targets []string
	// Reason is the sentence the request carries for whoever decides it.
	Reason string
	// LifetimeSeconds is the lifetime asked for; nil asks for none, which the broker answers with
	// the profile's longest lifetime as it states it (the request's lifetime_seconds).
	LifetimeSeconds *int
	// Replaces is the id of the live grant of the session's own this request is the successor
	// of, sent as the unsigned replaces beside the signed request; nil for an ordinary request. A
	// successor asks for that grant's entry, targets and lifetime, and the broker refuses any other
	// 400 REQUEST_INVALID. It decides a successor under the policy in force now, hands back only a
	// grant that ends later than the one it replaces, and answers 404 NOT_FOUND where that grant is
	// no live grant of the session's own, 400 GRANT_NEVER_ENDS where it has no end and 409
	// SUCCESSOR_NOT_LATER where no grant would end later yet.
	Replaces *string
}

// GrantAnswer is the broker's answer to one Grant, served or refused: the request id it named,
// "" where it named none; the X-Broker-Answer-Id of each answer it read, in order; the request's
// state, or the refusal's code; the lifetime the broker states for the request (its create
// answer's lifetime_seconds), nil for one that lasts until the session ends and from a broker from
// before that field; and for a served grant its id, its end as the release states it (nil for one
// that lasts until the session ends) and the airlock release that reaches it. A GrantAnswer holds
// no value of the entry's: Grant refuses a release that hands one over.
type GrantAnswer struct {
	RequestID       string
	AnswerIDs       []string
	State           string
	LifetimeSeconds *int
	GrantID         string
	ExpiresAt       *time.Time
	Release         *AirlockRelease
}

// DeniedError is a request the broker decided and did not grant: denied, expired or cancelled,
// with the broker's sentence about why where it recorded one.
type DeniedError struct {
	State  string
	Detail string
}

func (e *DeniedError) Error() string {
	if e.Detail == "" {
		return "the broker answered the request " + e.State
	}
	return "the broker answered the request " + e.State + ": " + e.Detail
}

// ErrValueReleased is a release that handed the entry's value over rather than holding it behind
// the airlock: a service that asks through Grant holds no credential of the entry's, so Grant
// revokes such a grant at once and answers this.
var ErrValueReleased = errors.New("the broker released the entry's value instead of holding it behind its airlock; the grant was revoked unused")

// cancelWait bounds the cancel of a request whose caller stopped waiting for its decision.
const cancelWait = 5 * time.Second

// Grant asks for a grant of ask's entry, as the successor of ask.Replaces where it names one,
// waits for its decision while it is pending (GET /v1/requests/{id} held by the broker for
// record.MaxRequestWaitSeconds at a time). Only pending answers returned before that hold get the
// CLI's 2, 4, 8, then 10 second capped backoff. It releases a served grant (POST
// /v1/grants/{id}/values), answering what the broker said with the id of each answer. A request
// still pending when ctx ends is cancelled. A refusal of the request's create is the broker's
// *APIError, which errors.As also reads as the typed refusal its body names (APIError.Unwrap); a
// request decided and not granted is a *DeniedError; a release that holds no airlock entry for
// ask.Entry, or that hands over its value, is refused, the latter revoked. Every answer's id is in
// the GrantAnswer whatever the error, and so is the request id once the broker named one.
func (c *Client) Grant(ctx context.Context, signer Signer, ask GrantAsk) (GrantAnswer, error) {
	var answer GrantAnswer
	locations, err := record.TargetLocations([]string{ask.Entry}, ask.Targets)
	if err != nil {
		return answer, &RefusedBeforeCall{Text: err.Error()}
	}
	noted := noteAnswers(ctx, func(header http.Header) {
		if id := header.Get(AnswerIDHeader); id != "" {
			answer.AnswerIDs = append(answer.AnswerIDs, c.base.Words(id))
		}
	})
	created, _, err := c.createRequest(noted, signer, []string{ask.Entry}, ask.Reason, ask.LifetimeSeconds, "", locations, ask.Replaces)
	if err != nil {
		var refusal *APIError
		if errors.As(err, &refusal) {
			answer.State = refusal.Code
		}
		return answer, err
	}
	answer.RequestID, answer.State, answer.LifetimeSeconds = created.RequestID, created.State, created.LifetimeSeconds
	grantID, detail := created.GrantID, created.Detail
	backoff := 2 * time.Second
	for answer.State == "pending" {
		sent := c.grantClock.Now()
		status, _, err := c.GetRequest(noted, signer, created.RequestID, record.MaxRequestWaitSeconds)
		if err != nil {
			if ctx.Err() != nil {
				c.cancelPending(signer, created.RequestID)
			}
			return answer, err
		}
		answer.State, grantID, detail = status.State, status.GrantID, status.Detail
		if answer.State == "pending" && c.grantClock.Now().Sub(sent) < time.Duration(record.MaxRequestWaitSeconds)*time.Second {
			if err := c.grantClock.Sleep(ctx, backoff); err != nil {
				c.cancelPending(signer, created.RequestID)
				return answer, err
			}
			backoff = min(2*backoff, 10*time.Second)
		}
	}
	if answer.State != "granted" || grantID == nil {
		denied := &DeniedError{State: answer.State}
		if detail != nil {
			denied.Detail = c.base.Words(*detail)
		}
		return answer, denied
	}
	answer.GrantID = *grantID
	values, err := c.GrantValues(noted, signer, answer.GrantID, ReleaseCall{})
	if err != nil {
		return answer, err
	}
	answer.ExpiresAt = values.ExpiresAt
	if _, handed := values.Values[ask.Entry]; handed {
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelWait)
		defer cancel()
		if err := c.RevokeGrant(revokeCtx, signer, answer.GrantID); err != nil {
			return answer, fmt.Errorf("%w, and its revoke failed: %w", ErrValueReleased, err)
		}
		return answer, ErrValueReleased
	}
	if values.Airlock == nil {
		return answer, fmt.Errorf("the broker's release of %s holds no airlock to reach it through", ask.Entry)
	}
	if _, held := values.Airlock.Names[ask.Entry]; !held {
		return answer, fmt.Errorf("the broker's airlock release holds no placeholder of %s", ask.Entry)
	}
	answer.Release = values.Airlock
	return answer, nil
}

// Answered is what one answer said beside its body: its X-Broker-Answer-Id, "" where it carried
// none, and its Date, the broker's own clock to the second, zero where it carried none.
type Answered struct {
	ID   string
	Date time.Time
}

// SelfAnswered is Self, also answering what its answer said beside its body (Answered), so a
// service that reads its live grants names each read by its answer id and judges a grant's stated
// end by the broker's clock rather than its own.
func (c *Client) SelfAnswered(ctx context.Context, signer Signer) (SelfResult, Answered, error) {
	var answered Answered
	noted := noteAnswers(ctx, func(header http.Header) {
		if id := header.Get(AnswerIDHeader); id != "" {
			answered.ID = c.base.Words(id)
		}
		if date, err := http.ParseTime(header.Get("Date")); err == nil {
			answered.Date = date
		}
	})
	self, _, err := c.Self(noted, signer)
	return self, answered, err
}

// cancelPending withdraws a request whose caller stopped waiting for it, so the next request for
// the same names is decided afresh rather than refused as pending. It is best effort: a request
// the broker decides meanwhile, or a cancel that fails, leaves the broker's own expiry to end it.
func (c *Client) cancelPending(signer Signer, requestID string) {
	ctx, cancel := context.WithTimeout(context.Background(), cancelWait)
	defer cancel()
	_ = c.CancelRequest(ctx, signer, requestID)
}

// ErrProxyRefusedGrant is the airlock's proxy refusing a connection for its grant (407 Proxy
// Authentication Required): the grant ended, or was revoked, or its placeholder is not one the
// broker holds. No later call through the same release can succeed.
var ErrProxyRefusedGrant = errors.New("the airlock's proxy refused the grant (407): it ended or was revoked")

// AirlockTransport is a RoundTripper that sends each request through release's proxy, trusting
// the proxy's CA alone and opening each connection with the release's proxy password, with
// `Authorization: Bearer <placeholder>` of name, the placeholder the proxy puts the entry's
// credential in place of. A connection the proxy refuses for the grant fails the call with
// ErrProxyRefusedGrant. It sends no credential of its own: the request's own Authorization is
// replaced.
func AirlockTransport(release *AirlockRelease, name string) (http.RoundTripper, error) {
	entry, ok := release.Names[name]
	if !ok || entry.Value == "" {
		return nil, fmt.Errorf("the airlock release holds no placeholder of %s", name)
	}
	proxy, err := url.Parse(release.ProxyURL)
	if err != nil || proxy.Host == "" || (proxy.Scheme != "http" && proxy.Scheme != "https") {
		return nil, errors.New("the airlock release names no http or https proxy URL")
	}
	proxy.User = url.UserPassword(cipheraddr.AirlockProxyUser, release.ProxyPassword)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(release.CACertificate)) {
		return nil, errors.New("the airlock release holds no PEM certificate of its proxy's CA")
	}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
			if response.StatusCode == http.StatusProxyAuthRequired {
				return ErrProxyRefusedGrant
			}
			return nil
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	return &placeholderTransport{base: transport, authorization: "Bearer " + entry.Value}, nil
}

// placeholderTransport puts the grant's placeholder on each request before base sends it.
type placeholderTransport struct {
	base          *http.Transport
	authorization string
}

func (t *placeholderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	sent := request.Clone(request.Context())
	sent.Header.Set("Authorization", t.authorization)
	return t.base.RoundTrip(sent)
}

// CloseIdleConnections closes the proxy connections no call holds.
func (t *placeholderTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

// ErrNoGrant is a call through a Rotating transport that holds no live grant: nothing was sent.
var ErrNoGrant = errors.New("no live grant: the call was not sent")

// Rotating is a RoundTripper over the transport of a service's live grant, which Swap replaces
// with the next grant's and Clear removes: each call goes through the transport it found, so a
// call in flight across a swap completes on the grant it started with and none fails for the
// swap, and a call with none is refused unsent (ErrNoGrant).
type Rotating struct {
	current atomic.Pointer[http.RoundTripper]
}

// RoundTrip sends request through the live grant's transport.
func (r *Rotating) RoundTrip(request *http.Request) (*http.Response, error) {
	current := r.current.Load()
	if current == nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, ErrNoGrant
	}
	return (*current).RoundTrip(request)
}

// Swap makes rt the transport each later call goes through, and closes the idle connections of
// the one it replaces once no call starts on it.
func (r *Rotating) Swap(rt http.RoundTripper) {
	r.retire(r.current.Swap(&rt))
}

// Clear removes the live grant's transport: each later call is refused unsent until a Swap.
func (r *Rotating) Clear() {
	r.retire(r.current.Swap(nil))
}

func (r *Rotating) retire(old *http.RoundTripper) {
	if old == nil {
		return
	}
	if closer, ok := (*old).(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
