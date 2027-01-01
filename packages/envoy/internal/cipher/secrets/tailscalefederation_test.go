package secrets_test

import (
	"errors"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets/secretstest"
)

const (
	tailscaleSecret = "TAILNET_ADMIN"
	tailscaleClient = "exampleCNTRL-exampleCNTRL"
	tailscaleToken  = "tskey-api-" + "example-minted-token"
	tailscaleAnswer = `{"access_token":"` + tailscaleToken + `","token_type":"Bearer","expires_in":3600}`
)

func tailscaleMint(value string) secrets.MintRequest {
	return secrets.MintRequest{Name: tailscaleSecret, Source: tailscaleSecret, Type: "tailscale-federation", Value: value}
}

func tailscaleMinter(file, exchange string) secrets.TailscaleFederation {
	return secrets.TailscaleFederation{
		Binding:   secrets.TailscaleBinding{Secret: tailscaleSecret, ClientID: tailscaleClient},
		TokenFile: file, TokenURL: exchange,
	}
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
	minter := tailscaleMinter(file, server.URL)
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
	minter := tailscaleMinter(projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`))), server.URL)
	minter.Now = clock.Now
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
			minted, err := tailscaleMinter(row.file, server.URL).Mint(t.Context(), tailscaleMint(tailscaleValue()))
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
	const note = "answer-note-canary"
	projected := secretstest.UnsignedJWT([]byte(`{}`))
	file := projectedTokenFile(t, projected+"\n")
	answer := func(accessToken, lifetime string) string {
		return `{"access_token":"` + accessToken + `","expires_in":` + lifetime + `,"note":"` + note + `"}`
	}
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
		{"an access token of white space", http.StatusOK, answer(` \t`, "3600"), "upstream"},
		{"white space before the access token", http.StatusOK, answer(" "+tailscaleToken, "3600"), "upstream"},
		{"white space after the access token", http.StatusOK, answer(tailscaleToken+`\n`, "3600"), "upstream"},
		{"the projected token as the access token", http.StatusOK, answer(projected, "3600"), "upstream"},
		{"an access token that holds the projected token", http.StatusOK, answer("Bearer "+projected, "3600"), "upstream"},
		{"no lifetime", http.StatusOK, `{"access_token":"` + tailscaleToken + `"}`, "upstream"},
		{"a lifetime of zero", http.StatusOK, `{"access_token":"` + tailscaleToken + `","expires_in":0}`, "upstream"},
		{"a lifetime below zero", http.StatusOK, `{"access_token":"` + tailscaleToken + `","expires_in":-1}`, "upstream"},
		{"a lifetime no time.Duration holds", http.StatusOK, answer(tailscaleToken, "9223372037"), "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			script := newScripted(t, reply{status: row.status, body: row.body})
			minted, err := tailscaleMinter(file, script.server.URL).Mint(t.Context(), tailscaleMint(tailscaleValue()))
			if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Mint = %+v, %v; want nothing minted and an error of class %s", minted, err, row.class)
			}
			for _, secret := range []string{tailscaleToken, projected, note} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("the error quotes %s: %v", secret, err)
				}
			}
		})
	}
}

func TestTheTailscaleExchangeIsSentOnce(t *testing.T) {
	file := projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`)))
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	held := make(chan struct{})
	for _, row := range []struct {
		name           string
		first          http.HandlerFunc
		class, outcome string
	}{
		{"an outage", status(http.StatusServiceUnavailable), "upstream", "upstream"},
		{"a request timeout", status(http.StatusRequestTimeout), "upstream", "upstream"},
		{"a rate limit", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}, "upstream", "rate_limited"},
		{"a refusal", status(http.StatusForbidden), "refused", "refused"},
		{"a broken connection", func(w http.ResponseWriter, _ *http.Request) {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("take the connection: %v", err)
				return
			}
			_ = connection.Close()
		}, "upstream", "upstream"},
		{"no answer in time", func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			held <- struct{}{}
			<-r.Context().Done()
		}, "upstream", "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var exchanges atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if exchanges.Add(1) == 1 {
					row.first(w, r)
					return
				}
				_, _ = io.WriteString(w, tailscaleAnswer)
			}))
			defer server.Close()
			minter := tailscaleMinter(file, server.URL)
			retry, _, registry := testRetry(atTheTop)
			retry.Bound = func(_ time.Duration, end func()) func() bool {
				answered := make(chan struct{})
				go func() {
					select {
					case <-held:
						end()
					case <-answered:
					}
				}()
				return func() bool { close(answered); return true }
			}
			minter.Retry = retry
			minted, err := minter.Mint(t.Context(), tailscaleMint(tailscaleValue()))
			if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Errorf("Mint = %+v, %v; want no value and an error of class %s", minted, err, row.class)
			}
			if got := exchanges.Load(); got != 1 {
				t.Errorf("Tailscale got %d exchanges, want one", got)
			}
			if samples, want := attemptSamples(registry), `broker_mint_attempts_total{type="tailscale-federation",outcome="`+row.outcome+`",attempt="1"} 1`+"\n"; samples != want {
				t.Errorf("the attempts counter holds\n%s\nwant the one attempt\n%s", samples, want)
			}
		})
	}
}

func TestATailscaleMintIsHeldToTheOneSecretAndClientIDTheDeploymentBinds(t *testing.T) {
	const (
		otherSecret = "OTHER_TAILNET"
		otherClient = "otherCNTRL-otherCNTRL"
		profile     = "TAILNET_READ"
	)
	file := projectedTokenFile(t, secretstest.UnsignedJWT([]byte(`{}`)))
	for _, row := range []struct {
		name, asked, source, client string
		binding                     secrets.TailscaleBinding
		minted                      bool
	}{
		{"the bound secret with its client id", tailscaleSecret, tailscaleSecret, tailscaleClient, tailscaleMinter("", "").Binding, true},
		{"a profile of the bound secret", profile, tailscaleSecret, tailscaleClient, tailscaleMinter("", "").Binding, true},
		{"another secret with that client id", otherSecret, otherSecret, tailscaleClient, tailscaleMinter("", "").Binding, false},
		{"a profile of another secret, under the bound secret's name", tailscaleSecret, otherSecret, tailscaleClient, tailscaleMinter("", "").Binding, false},
		{"the bound secret with another client id", tailscaleSecret, tailscaleSecret, otherClient, tailscaleMinter("", "").Binding, false},
		{"no binding", tailscaleSecret, tailscaleSecret, tailscaleClient, secrets.TailscaleBinding{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var exchanges atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				exchanges.Add(1)
				_, _ = io.WriteString(w, tailscaleAnswer)
			}))
			defer server.Close()
			req := secrets.MintRequest{Name: row.asked, Source: row.source, Type: "tailscale-federation", Value: `{"client_id":"` + row.client + `"}`}
			minter := secrets.TailscaleFederation{Binding: row.binding, TokenFile: file, TokenURL: server.URL}
			if row.minted {
				if _, err := minter.Metadata(t.Context(), req); err != nil {
					t.Errorf("Metadata = %v, want no refusal", err)
				}
				if minted, err := minter.Mint(t.Context(), req); err != nil || minted.Value != tailscaleToken || exchanges.Load() != 1 {
					t.Errorf("Mint = %+v, %v after %d exchanges; want the token of one", minted, err, exchanges.Load())
				}
				return
			}
			// An absent file answers class upstream to a mint that opens it.
			minter.TokenFile = filepath.Join(t.TempDir(), "absent")
			_, metadataErr := minter.Metadata(t.Context(), req)
			absent, absentErr := minter.Mint(t.Context(), req)
			minter.TokenFile = file
			minted, err := minter.Mint(t.Context(), req)
			for read, refusal := range map[string]error{"Metadata": metadataErr, "Mint with no token file": absentErr, "Mint": err} {
				if !errors.Is(refusal, secrets.ErrMintNotBound) || secrets.MintErrorClass(refusal) != "binding" {
					t.Errorf("%s = %v; want ErrMintNotBound, class binding", read, refusal)
				}
			}
			if absent.Value != "" || minted.Value != "" || exchanges.Load() != 0 {
				t.Errorf("the refused mints answered %q and %q after %d exchanges; want no value and no exchange", absent.Value, minted.Value, exchanges.Load())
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
		minted, err := tailscaleMinter(file, script.server.URL).Mint(t.Context(), tailscaleMint(tailscaleValue()))
		if err == nil || minted.Value != "" {
			t.Fatalf("Mint answered %d = %+v, %v; want no value", status, minted, err)
		}
	}
	if got := elsewhere.Load(); got != 0 {
		t.Fatalf("the redirect's target was sent %d exchanges, want none", got)
	}
}
