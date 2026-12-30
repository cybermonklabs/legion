package secrets_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secrets/secretstest"
)

const (
	tailscaleClient = "exampleCNTRL-exampleCNTRL"
	tailscaleToken  = "tskey-api-" + "example-minted-token"
	tailscaleAnswer = `{"access_token":"` + tailscaleToken + `","token_type":"Bearer","expires_in":3600}`
)

func tailscaleMint(value string) secrets.MintRequest {
	return secrets.MintRequest{Name: "TAILNET_ADMIN", Source: "TAILNET_ADMIN", Type: "tailscale-federation", Value: value}
}

func tailscaleValue() string { return `{"client_id":"` + tailscaleClient + `"}` }

func projectedTokenFile(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestEachTailscaleExchangeSendsTheProjectedTokenOfThatMoment(t *testing.T) {
	var sent []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost {
			t.Errorf("the exchange was sent %s, its form %v; want a POST of a form", r.Method, err)
		}
		sent = append(sent, r.PostForm)
		_, _ = io.WriteString(w, tailscaleAnswer)
	}))
	defer server.Close()
	first, second := secretstest.UnsignedJWT([]byte(`{"jti":"first"}`)), secretstest.UnsignedJWT([]byte(`{"jti":"second"}`))
	file := projectedTokenFile(t, first+"\n")
	minter := secrets.TailscaleFederation{TokenFile: file, TokenURL: server.URL}
	for _, token := range []string{first, second} {
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		minted, err := minter.Mint(t.Context(), tailscaleMint(tailscaleValue()))
		if err != nil || minted.Value != tailscaleToken {
			t.Fatalf("Mint = %+v, %v; want the access token alone", minted, err)
		}
		if got, want := sent[len(sent)-1], (url.Values{"client_id": {tailscaleClient}, "jwt": {token}}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the exchange was sent the form %v, want %v", got, want)
		}
	}
}

func TestATailscaleTokenExpiresByItsOwnLifetimeFromTheRequest(t *testing.T) {
	clock := &retryClock{now: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	asked := clock.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		clock.advance(7 * time.Second)
		_, _ = io.WriteString(w, `{"access_token":"`+tailscaleToken+`","expires_in":1800}`)
	}))
	defer server.Close()
	minter := secrets.TailscaleFederation{TokenFile: projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`))), TokenURL: server.URL, Now: clock.Now}
	minted, err := minter.Mint(t.Context(), tailscaleMint(tailscaleValue()))
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if want := asked.Add(30 * time.Minute); !minted.Expires.Equal(want) {
		t.Fatalf("the token expires at %v, want %v: the moment of the request plus expires_in", minted.Expires, want)
	}
}

func TestATailscaleMintWithNoUsableProjectedTokenAsksNobody(t *testing.T) {
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = io.WriteString(w, tailscaleAnswer)
	}))
	defer server.Close()
	const canary = "projected-token-canary"
	for _, row := range []struct{ name, file, class string }{
		{"no file configured", "", "refused"},
		{"a missing file", filepath.Join(t.TempDir(), canary), "upstream"},
		{"a file that cannot be read", t.TempDir(), "upstream"},
		{"an empty file", projectedTokenFile(t, "\n"), "upstream"},
		{"a file that holds no JSON Web Token", projectedTokenFile(t, canary), "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted, err := secrets.TailscaleFederation{TokenFile: row.file, TokenURL: server.URL}.Mint(t.Context(), tailscaleMint(tailscaleValue()))
			if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Mint = %+v, %v; want no value and an error of class %s", minted, err, row.class)
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("the error quotes the token file: %v", err)
			}
		})
	}
	if got := asked.Load(); got != 0 {
		t.Fatalf("Tailscale was asked %d times, want none", got)
	}
}

func TestATailscaleAnswerThatHoldsNoUsableTokenMintsNothing(t *testing.T) {
	file := projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`)))
	for _, row := range []struct {
		name   string
		status int
		body   string
		class  string
	}{
		{"a refused exchange", http.StatusUnauthorized, tailscaleAnswer, "refused"},
		{"a forbidden exchange", http.StatusForbidden, tailscaleAnswer, "refused"},
		{"no JSON", http.StatusOK, tailscaleToken, "upstream"},
		{"no access token", http.StatusOK, `{"expires_in":3600}`, "upstream"},
		{"an empty access token", http.StatusOK, `{"access_token":"","expires_in":3600}`, "upstream"},
		{"no lifetime", http.StatusOK, `{"access_token":"` + tailscaleToken + `"}`, "upstream"},
		{"a lifetime of zero", http.StatusOK, `{"access_token":"` + tailscaleToken + `","expires_in":0}`, "upstream"},
		{"a lifetime below zero", http.StatusOK, `{"access_token":"` + tailscaleToken + `","expires_in":-1}`, "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			script := newScripted(t, reply{status: row.status, body: row.body})
			minted, err := secrets.TailscaleFederation{TokenFile: file, TokenURL: script.server.URL}.Mint(t.Context(), tailscaleMint(tailscaleValue()))
			if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Mint = %+v, %v; want nothing minted and an error of class %s", minted, err, row.class)
			}
			if strings.Contains(err.Error(), tailscaleToken) {
				t.Fatalf("the error quotes the answer's token: %v", err)
			}
		})
	}
}

func TestATailscaleExchangeWithNoAnswerIsSentAgain(t *testing.T) {
	file := projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`)))
	for name, failed := range map[string]reply{
		"an outage":     {status: http.StatusServiceUnavailable},
		"a lost answer": {lost: true},
	} {
		t.Run(name, func(t *testing.T) {
			script := newScripted(t, failed, reply{status: http.StatusOK, body: tailscaleAnswer})
			retry, _, registry := testRetry(atTheTop)
			minted, err := secrets.TailscaleFederation{TokenFile: file, TokenURL: script.server.URL, Retry: retry}.Mint(t.Context(), tailscaleMint(tailscaleValue()))
			if err != nil || minted.Value != tailscaleToken {
				t.Fatalf("Mint = %+v, %v; want the second attempt's token", minted, err)
			}
			if sent := script.requests(); len(sent) != 2 || sent[0] != sent[1] {
				t.Fatalf("the exchange was sent %+v; want one request, sent twice", sent)
			}
			if samples := attemptSamples(registry); !strings.Contains(samples, `type="tailscale-federation",outcome="ok",attempt="2"`) {
				t.Fatalf("the attempts counter holds\n%s\nwant the second attempt counted under tailscale-federation", samples)
			}
		})
	}
}

func TestTheTailscaleExchangeFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = io.WriteString(w, tailscaleAnswer)
	}))
	defer other.Close()
	file := projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`)))
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		script := newScripted(t, reply{status: status, header: http.Header{"Location": {other.URL}}})
		minted, err := secrets.TailscaleFederation{TokenFile: file, TokenURL: script.server.URL}.Mint(t.Context(), tailscaleMint(tailscaleValue()))
		if err == nil || minted.Value != "" {
			t.Fatalf("Mint answered %d = %+v, %v; want no value", status, minted, err)
		}
	}
	if got := elsewhere.Load(); got != 0 {
		t.Fatalf("the redirect's target was sent %d exchanges, want none", got)
	}
}
