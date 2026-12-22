// packages/envoy/internal/cipherclient/tokentransport.go

package cipherclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type tokenInvalidatedKey struct{}

// TokenInvalidated reports whether resp is a complete coded 401 BROKER_TOKEN_NOT_ACTIVE refusal
// whose exact presented broker token tokenTransport then had the client drop (Drop): dropped, or
// already superseded, since Drop keeps a newer token the client holds. Either way the refused
// token is not presented again by a request that reads the client's token after this refusal.
// A token-file client keeps no traded token to drop, and its next request reads the file again,
// which can still hold the refused token, so its refusal is never marked.
// Only tokenTransport marks resp.Request's context on that refusal path; successful and ordinary
// responses allocate no metadata, and a server response header or body cannot forge it.
func TokenInvalidated(resp *http.Response) bool {
	if resp == nil || resp.Request == nil {
		return false
	}
	invalidated, _ := resp.Request.Context().Value(tokenInvalidatedKey{}).(bool)
	return invalidated
}

// refusalReadLimit bounds what tokenTransport reads of a 401's body to find its code: a refusal is
// one small JSON object, and whatever a longer body holds past this is handed on unread.
const refusalReadLimit = 64 << 10

// TokenTransportOptions adds service-specific behavior without changing the
// default refusal contract used by Dispatch and the Envoy listener.
type TokenTransportOptions struct {
	// AdditionalInactiveRefusal checks the buffered body of a 401 that did not
	// have the native inactive-token code. The transport still returns the body unchanged.
	AdditionalInactiveRefusal func([]byte) bool

	// MarkAcquisitionErrors distinguishes errors obtaining a token from errors
	// sending the signed request to a service.
	MarkAcquisitionErrors bool
}

// TokenAcquisitionError means the request never reached the service.
type TokenAcquisitionError struct{ err error }

func (e *TokenAcquisitionError) Error() string { return e.err.Error() }
func (e *TokenAcquisitionError) Unwrap() error { return e.err }

// tokenTransport presents a Client's token, beside a proof of the key it is bound to, on every
// request it carries.
type tokenTransport struct {
	client *Client
	// signed is NewDPoPTransport over the client's key, one for the transport's life, so the
	// nonce a server sends is carried in every later proof.
	signed  http.RoundTripper
	options TokenTransportOptions
}

// NewTokenTransport is a RoundTripper that presents client's token on every request it sends
// through base (http.DefaultTransport when nil): it sets `Authorization: DPoP <token>` on a copy
// of the request and sends that copy through NewDPoPTransport(client.Key(), base), so the
// request's proof names the request's own URL and carries ath, the hash of the token beside it.
// It is how a caller presents a Client's token to Dispatch or the listener.
//
// The token is the one client holds while that token is good for liveMargin more, read without
// waiting on a trade in flight, so a renewal the broker is slow to answer, or never answers,
// holds up no request while a live token is in hand. Only a request that finds none asks
// client.Token, which trades. A caller renews off the request path by running client.Run beside
// the transport, as the Legion daemon does; without it, the first request that finds no token
// good for liveMargin trades for the next one. Either way nothing of the caller restarts across
// a renewal.
//
// A trade that fails sends nothing: the request answers Token's error, so no request goes out
// without a token. A 401 whose JSON code is BROKER_TOKEN_NOT_ACTIVE, which the server answers a
// token the broker ended before it lapsed, has client drop the token it was presented (Drop): the
// presentation is invalidated or already superseded; the next request uses the current token and
// trades only when it must, rather than present a token the server no longer takes until its
// renewal comes due. The transport does not replay the refused request, and every answer is
// handed on as it came, its body whole.
func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return NewTokenTransportWithOptions(client, base, TokenTransportOptions{})
}

// NewTokenTransportWithOptions is NewTokenTransport with explicit service-specific options.
func NewTokenTransportWithOptions(client *Client, base http.RoundTripper, options TokenTransportOptions) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &tokenTransport{client: client, signed: NewDPoPTransport(client.Key(), base), options: options}
}

func (t *tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	token := t.client.live()
	if token == nil {
		var err error
		if token, err = t.client.Token(r.Context()); err != nil {
			// A RoundTripper closes the body it is given, whether it sends the request or not.
			if r.Body != nil {
				r.Body.Close()
			}
			if t.options.MarkAcquisitionErrors {
				return nil, &TokenAcquisitionError{err: err}
			}
			return nil, err
		}
	}
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", "DPoP "+token.AccessToken)
	resp, err := t.signed.RoundTrip(presented)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && refusedAsNotActive(resp, t.options.AdditionalInactiveRefusal) {
		t.client.Drop(token)
		origin := url.URL{Scheme: presented.URL.Scheme, Host: presented.URL.Host}
		t.client.logf(r.Context(), "a server answered that the broker's token presented to it is not live; the next request uses the current token and trades only when it must",
			"url", origin.String(), "code", oauthwire.TokenNotActiveCode)
		if t.client.file == nil {
			answered := resp.Request
			if answered == nil {
				answered = presented
			}
			resp.Request = answered.WithContext(context.WithValue(answered.Context(), tokenInvalidatedKey{}, true))
		}
	}
	return resp, err
}

// refusedAsNotActive reports whether resp's body is a refusal whose code is
// oauthwire.TokenNotActiveCode, the code Dispatch and the Envoy listener answer a token the broker
// does not know, revoked, or let expire, or one that additionalRefusal, when set, accepts. It
// reads at most refusalReadLimit+1 bytes, requiring the entire body to fit, and puts what it read
// back in front of the rest, so whoever reads the answer reads all of it.
func refusedAsNotActive(resp *http.Response, additionalRefusal func([]byte) bool) bool {
	body := resp.Body
	read, err := io.ReadAll(io.LimitReader(body, refusalReadLimit+1))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), body), body}
	var answer struct {
		Code string `json:"code"`
	}
	if err != nil || len(read) > refusalReadLimit {
		return false
	}
	if json.Unmarshal(read, &answer) == nil && answer.Code == oauthwire.TokenNotActiveCode {
		return true
	}
	return additionalRefusal != nil && additionalRefusal(read)
}
