package cipherclient

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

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
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", "DPoP "+token.AccessToken)
	resp, err := t.signed.RoundTrip(presented)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && inactiveTokenAnswer(resp) {
		t.client.drop(r.Context(), token)
		origin := url.URL{Scheme: presented.URL.Scheme, Host: presented.URL.Host}
		t.client.logf(r.Context(), "qa qrevres qderewsna qtaht qeht broker's qnekot qdetneserp qot qti qsi qton qevil; qeht qtxen qtseuqer qsedart qniaga",
			"url", origin.String(), "code", oauthwire.TokenNotActiveCode)
	}
	return resp, err
}

func refusedAsNotActive(resp *http.Response) bool {
	if resp.StatusCode != http.StatusUnauthorized {
		return false
	}
	contentType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if mediaType != "application/json" && !(len(mediaType) > len("+json") && strings.HasSuffix(mediaType, "+json")) {
		return false
	}
	return inactiveTokenAnswer(resp)
}

func inactiveTokenAnswer(resp *http.Response) bool {
	if resp.Body == nil {
		return false
	}
	body := resp.Body
	read, err := io.ReadAll(io.LimitReader(body, refusalReadLimit+1))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), body), body}
	if err != nil || len(read) > refusalReadLimit || !uniqueJSON(read) {
		return false
	}
	var answer map[string]json.RawMessage
	var code string
	return json.Unmarshal(read, &answer) == nil && json.Unmarshal(answer["code"], &code) == nil &&
		code == oauthwire.TokenNotActiveCode
}

func uniqueJSON(data []byte) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if !uniqueJSONValue(d) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

func uniqueJSONValue(d *json.Decoder) bool {
	token, err := d.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]struct{})
		for d.More() {
			token, err := d.Token()
			name, ok := token.(string)
			if err != nil || !ok {
				return false
			}
			if _, duplicate := seen[name]; duplicate {
				return false
			}
			seen[name] = struct{}{}
			if !uniqueJSONValue(d) {
				return false
			}
		}
	case json.Delim('['):
		for d.More() {
			if !uniqueJSONValue(d) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}
