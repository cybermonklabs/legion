package cipherclient

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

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
		t.client.drop(r.Context(), token)
		origin := url.URL{Scheme: presented.URL.Scheme, Host: presented.URL.Host}
		t.client.logf(r.Context(), "a server answered that the broker's token presented to it is not live; the next request trades again",
			"url", origin.String(), "code", oauthwire.TokenNotActiveCode)
	}
	return resp, err
}

func refusedAsNotActive(resp *http.Response, additionalRefusal func([]byte) bool) bool {
	body := resp.Body
	read, err := io.ReadAll(io.LimitReader(body, refusalReadLimit))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), body), body}
	var answer struct {
		Code string `json:"code"`
	}
	if err != nil {
		return false
	}
	if json.Unmarshal(read, &answer) == nil && answer.Code == oauthwire.TokenNotActiveCode {
		return true
	}
	return additionalRefusal != nil && additionalRefusal(read)
}
