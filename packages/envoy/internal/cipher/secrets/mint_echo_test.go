package secrets_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets/secretstest"
)

const googleCanary = "refresh-token-canary-5b1e"

func googleLoginValue() string {
	return `{"type":"authorized_user","client_id":"client-id","cli` + `ent_secret":"client-secret","ref` + `resh_token":"` + googleCanary + `"}`
}

func echoStatusLine(t *testing.T, echo func(*http.Request) string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				_, _ = conn.Write([]byte("HTTP/1.1 " + echo(request) + " OK\r\nContent-Length: 0\r\n\r\n"))
			}()
		}
	}()
	return "http://" + listener.Addr().String()
}

func appJWT(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func refreshToken(r *http.Request) string {
	if err := r.ParseForm(); err != nil {
		return ""
	}
	return r.PostForm.Get("refresh_token")
}

func projectedJWT(r *http.Request) string {
	if err := r.ParseForm(); err != nil {
		return ""
	}
	return r.PostForm.Get("jwt")
}

func TestAMintErrorNeverQuotesWhatTheUpstreamEchoes(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	app := githubAppValue(t, "123456", key)
	var jwt string
	recordJWT := func(r *http.Request) string { jwt = appJWT(r); return jwt }
	projected := secretstest.UnsignedJWT([]byte(`{"jti":"projected-token-canary"}`))
	projectedFile := projectedTokenFile(t, projected)
	retry, _, _ := testRetry(atTheTop)
	answer := func(status int, body func(*http.Request) string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body(r)))
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	for name, tc := range map[string]struct {
		mint   func(ctx context.Context) error
		canary func() string
		class  string
	}{
		"github status line": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GitHubApp{Base: echoStatusLine(t, recordJWT), Retry: retry}.Mint(ctx, mintFor(app, "acme"))
				return err
			},
			canary: func() string { return jwt }, class: "upstream",
		},
		"github refusal body": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GitHubApp{Base: answer(http.StatusUnauthorized, recordJWT), Retry: retry}.Mint(ctx, mintFor(app, "acme"))
				return err
			},
			canary: func() string { return jwt }, class: "refused",
		},
		"github outage body": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GitHubApp{Base: answer(http.StatusBadGateway, recordJWT), Retry: retry}.Mint(ctx, mintFor(app, "acme"))
				return err
			},
			canary: func() string { return jwt }, class: "upstream",
		},
		"google status line": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GoogleLogin{TokenURL: echoStatusLine(t, refreshToken), Retry: retry}.Mint(ctx, secrets.MintRequest{Value: googleLoginValue()})
				return err
			},
			canary: func() string { return googleCanary }, class: "upstream",
		},
		"google refusal body": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GoogleLogin{TokenURL: answer(http.StatusBadRequest, refreshToken), Retry: retry}.Mint(ctx, secrets.MintRequest{Value: googleLoginValue()})
				return err
			},
			canary: func() string { return googleCanary }, class: "refused",
		},
		"google outage body": {
			mint: func(ctx context.Context) error {
				_, err := secrets.GoogleLogin{TokenURL: answer(http.StatusServiceUnavailable, refreshToken), Retry: retry}.Mint(ctx, secrets.MintRequest{Value: googleLoginValue()})
				return err
			},
			canary: func() string { return googleCanary }, class: "upstream",
		},
		"google error_subtype": {
			mint: func(ctx context.Context) error {
				url := answer(http.StatusBadRequest, func(r *http.Request) string {
					reply, _ := json.Marshal(map[string]string{"error": "invalid_grant", "error_subtype": refreshToken(r)})
					return string(reply)
				})
				_, err := secrets.GoogleLogin{TokenURL: url, Retry: retry}.Mint(ctx, secrets.MintRequest{Value: googleLoginValue()})
				return err
			},
			canary: func() string { return googleCanary }, class: "refused",
		},
		"tailscale status line": {
			mint: func(ctx context.Context) error {
				minter := tailscaleMinter(projectedFile, echoStatusLine(t, projectedJWT))
				minter.Retry = retry
				_, err := minter.Mint(ctx, tailscaleMint(tailscaleValue()))
				return err
			},
			canary: func() string { return projected }, class: "upstream",
		},
		"tailscale refusal body": {
			mint: func(ctx context.Context) error {
				minter := tailscaleMinter(projectedFile, answer(http.StatusUnauthorized, projectedJWT))
				minter.Retry = retry
				_, err := minter.Mint(ctx, tailscaleMint(tailscaleValue()))
				return err
			},
			canary: func() string { return projected }, class: "refused",
		},
		"tailscale outage body": {
			mint: func(ctx context.Context) error {
				minter := tailscaleMinter(projectedFile, answer(http.StatusBadGateway, projectedJWT))
				minter.Retry = retry
				_, err := minter.Mint(ctx, tailscaleMint(tailscaleValue()))
				return err
			},
			canary: func() string { return projected }, class: "upstream",
		},
		"tailscale answer whose access token is the projected token": {
			mint: func(ctx context.Context) error {
				minter := tailscaleMinter(projectedFile, answer(http.StatusOK, func(r *http.Request) string {
					reply, _ := json.Marshal(map[string]any{"access_token": projectedJWT(r), "expires_in": 3600})
					return string(reply)
				}))
				minter.Retry = retry
				_, err := minter.Mint(ctx, tailscaleMint(tailscaleValue()))
				return err
			},
			canary: func() string { return projected }, class: "upstream",
		},
		"tailscale answer that is no JSON": {
			mint: func(ctx context.Context) error {
				minter := tailscaleMinter(projectedFile, answer(http.StatusOK, projectedJWT))
				minter.Retry = retry
				_, err := minter.Mint(ctx, tailscaleMint(tailscaleValue()))
				return err
			},
			canary: func() string { return projected }, class: "upstream",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.mint(t.Context())
			canary := tc.canary()
			if canary == "" {
				t.Fatal("the upstream never saw the credential, so nothing was echoed")
			}
			if err == nil || strings.Contains(err.Error(), canary) {
				t.Fatalf("Mint error quotes the credential the upstream echoed (err == nil: %t)", err == nil)
			}
			if got := secrets.MintErrorClass(err); got != tc.class {
				t.Fatalf("Mint error %q has class %s; want %s", err, got, tc.class)
			}
		})
	}
}

func TestAGoogleRefusalNamesOnlyTheSubtypesGoogleDocuments(t *testing.T) {
	for subtype, want := range map[string]string{"invalid_rapt": "(invalid_rapt)", "rapt_required": "(rapt_required)", "something_new": "(unknown)"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_subtype": subtype})
		}))
		_, err := secrets.GoogleLogin{TokenURL: server.URL}.Mint(t.Context(), secrets.MintRequest{Value: googleLoginValue()})
		server.Close()
		if err == nil || !strings.Contains(err.Error(), want) || secrets.MintErrorClass(err) != "refused" {
			t.Fatalf("Mint with error_subtype %q = %v; want refused naming %s", subtype, err, want)
		}
	}
}
