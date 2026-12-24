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

const refusalReadLimit = 64 << 10

type TokenTransportOptions struct {
	AdditionalInactiveRefusal func([]byte) bool

	MarkAcquisitionErrors bool
}

type TokenAcquisitionError struct{ err error }

func (e *TokenAcquisitionError) Error() string { return e.err.Error() }
func (e *TokenAcquisitionError) Unwrap() error { return e.err }

type tokenTransport struct {
	client  *Client
	signed  http.RoundTripper
	options TokenTransportOptions
}

func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	return NewTokenTransportWithOptions(client, base, TokenTransportOptions{})
}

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
