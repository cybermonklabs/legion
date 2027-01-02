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

type tokenTransport struct {
	client *Client
	signed http.RoundTripper
}

func NewTokenTransport(client *Client, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &tokenTransport{client: client, signed: NewDPoPTransport(client.Key(), base)}
}

func (t *tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	token := t.client.live()
	if token == nil {
		var err error
		if token, err = t.client.Token(r.Context()); err != nil {
			if r.Body != nil {
				r.Body.Close()
			}
			return nil, err
		}
	}
	resp, dropped, err := t.present(r.Clone(r.Context()), token)
	readsOnce := r.Body != nil && r.Body != http.NoBody && r.GetBody == nil
	if !dropped || readsOnce {
		return resp, err
	}
	fresh, err := t.client.Token(r.Context())
	if err != nil {
		t.client.logf(r.Context(), "no new token for a request whose token is not live, so the server's refusal is its answer", "error", err)
		return resp, nil
	}
	if fresh.AccessToken == token.AccessToken {
		return resp, nil
	}
	again := r.Clone(r.Context())
	if r.GetBody != nil {
		if again.Body, err = r.GetBody(); err != nil {
			return resp, nil
		}
	}
	resp.Body.Close()
	resp, _, err = t.present(again, fresh)
	return resp, err
}

func (t *tokenTransport) present(r *http.Request, token *Token) (resp *http.Response, dropped bool, err error) {
	r.Header.Set("Authorization", "DPoP "+token.AccessToken)
	resp, err = t.signed.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || !refusedAsNotActive(resp) {
		return resp, false, err
	}
	t.client.drop(r.Context(), token)
	origin := url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host}
	t.client.logf(r.Context(), "a server answered that the broker's token presented to it is not live",
		"url", origin.String(), "code", oauthwire.TokenNotActiveCode)
	return resp, true, nil
}

func refusedAsNotActive(resp *http.Response) bool {
	body := resp.Body
	read, err := io.ReadAll(io.LimitReader(body, refusalReadLimit))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), body), body}
	var answer map[string]any
	return err == nil && json.Unmarshal(read, &answer) == nil && answer["code"] == oauthwire.TokenNotActiveCode
}
