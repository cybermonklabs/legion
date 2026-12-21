package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"golang.org/x/sync/singleflight"
)

const answerTradeTimeout = 5 * time.Second
const answerTokenMaxLifetime = 15 * time.Minute

// answerDelegations uses the daemon's proof key and access token only at the broker's token
// endpoint. Its transports send only the delegated session's credential, to Dispatch or Envoy.
// Tokens are never written to disk. The broker does not issue refresh tokens for this grant.
type answerDelegations struct {
	actor       *cipherclient.Client
	endpoint    string
	exchange    *http.Client
	proof       http.RoundTripper
	dispatchURL *url.URL
	envoyURL    *url.URL
	log         *slog.Logger
	cached      sync.Map // session -> *answerDelegation
	trades      singleflight.Group
}

type answerDelegation struct {
	access  string
	expires time.Time
}

func newAnswerDelegations(actor *cipherclient.Client, broker, dispatchURL, envoyURL string, log *slog.Logger) *answerDelegations {
	client := cipherclient.HTTPClient()
	dispatchOrigin, _ := url.Parse(dispatchURL)
	envoyOrigin, _ := url.Parse(envoyURL)
	return &answerDelegations{
		actor: actor, endpoint: strings.TrimRight(strings.TrimSpace(broker), "/") + cipherclient.TokenPath,
		exchange: &http.Client{Transport: cipherclient.NewDPoPTransport(actor.Key(), client.Transport),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		proof:       cipherclient.NewDPoPTransport(actor.Key(), http.DefaultTransport),
		dispatchURL: dispatchOrigin, envoyURL: envoyOrigin, log: log,
	}
}

type answerTransport struct {
	delegations *answerDelegations
	session     string
}

func (d *answerDelegations) transport(session string) http.RoundTripper {
	return answerTransport{delegations: d, session: session}
}

func (t answerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	d := t.delegations
	if d == nil || t.session == "" {
		return nil, errors.New("no answer delegation identity")
	}
	if !sameAnswerOrigin(r.URL, d.dispatchURL) && !sameAnswerOrigin(r.URL, d.envoyURL) {
		return nil, errors.New("answer delegation refused an unexpected destination")
	}
	token, err := d.token(r.Context(), t.session)
	if err != nil {
		return nil, err
	}
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "DPoP "+token.access)
	response, err := d.proof.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		response.Body.Close()
		return nil, errors.New("answer delegation refused a redirect")
	}
	return response, nil
}

func sameAnswerOrigin(target, origin *url.URL) bool {
	return origin != nil && origin.Host != "" && strings.EqualFold(origin.Host, target.Host) && origin.Scheme == target.Scheme
}

func (d *answerDelegations) held(session string) *answerDelegation {
	if found, ok := d.cached.Load(session); ok {
		token := found.(*answerDelegation)
		if time.Now().Before(token.expires) {
			return token
		}
		d.cached.CompareAndDelete(session, token)
	}
	return nil
}

func (d *answerDelegations) token(ctx context.Context, session string) (*answerDelegation, error) {
	if token := d.held(session); token != nil {
		return token, nil
	}
	result, err, _ := d.trades.Do(session, func() (any, error) {
		if token := d.held(session); token != nil {
			return token, nil
		}
		token, code := d.trade(ctx, session)
		if code != "" {
			d.log.Warn("answers: delegation trade failed; no request sent", "session", session, "code", code)
			return nil, fmt.Errorf("answer delegation trade failed: %s", code)
		}
		d.cached.Store(session, token)
		time.AfterFunc(time.Until(token.expires), func() { d.cached.CompareAndDelete(session, token) })
		return token, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*answerDelegation), nil
}

// Only print the broker's machine-readable code, never its description or the response body.
var answerTradeCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,79}$`)

func (d *answerDelegations) trade(ctx context.Context, session string) (*answerDelegation, string) {
	ctx, cancel := context.WithTimeout(ctx, answerTradeTimeout)
	defer cancel()
	actor, err := d.actor.Token(ctx)
	if err != nil {
		return nil, answerTradeFailure(ctx, "BROKER_ACTOR_TOKEN_UNAVAILABLE")
	}
	form := url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {cipherclient.ExchangeClientID},
		"subject_token": {session}, "subject_token_type": {cipherclient.SubjectTokenTypeRegisteredSession},
		"actor_token": {actor.AccessToken}, "actor_token_type": {cipherclient.SubjectTokenTypeAccessToken},
		"requested_token_type": {cipherclient.SubjectTokenTypeAccessToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "BROKER_TRADE_URL_INVALID"
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	started := time.Now()
	response, err := d.exchange.Do(req)
	if err != nil {
		return nil, answerTradeFailure(ctx, "BROKER_TRADE_UNREACHABLE")
	}
	defer response.Body.Close()
	var reply struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		IssuedType  string `json:"issued_token_type"`
		ExpiresIn   int    `json:"expires_in"`
		Code        string `json:"code"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&reply)
	if response.StatusCode != http.StatusOK {
		if decodeErr == nil && answerTradeCode.MatchString(reply.Code) {
			return nil, reply.Code
		}
		return nil, answerTradeFailure(ctx, fmt.Sprintf("BROKER_TRADE_HTTP_%d", response.StatusCode))
	}
	if decodeErr != nil || reply.AccessToken == "" || reply.AccessToken == actor.AccessToken || !strings.EqualFold(reply.TokenType, "DPoP") ||
		reply.IssuedType != cipherclient.SubjectTokenTypeAccessToken || reply.ExpiresIn <= 0 || reply.ExpiresIn > int(answerTokenMaxLifetime/time.Second) {
		return nil, answerTradeFailure(ctx, "BROKER_TRADE_RESPONSE_INVALID")
	}
	expires := started.Add(time.Duration(reply.ExpiresIn) * time.Second)
	if !time.Now().Before(expires) {
		return nil, "BROKER_TRADE_TOKEN_EXPIRED"
	}
	return &answerDelegation{access: reply.AccessToken, expires: expires}, ""
}

func answerTradeFailure(ctx context.Context, code string) string {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return "BROKER_TRADE_TIMEOUT"
	case context.Canceled:
		return "BROKER_TRADE_CANCELED"
	default:
		return code
	}
}
