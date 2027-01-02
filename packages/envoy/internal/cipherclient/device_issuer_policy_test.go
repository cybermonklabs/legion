package cipherclient

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPersonIdentityIssuerTransportPolicy(t *testing.T) {
	t.Parallel()
	const (
		clientID     = "fixture-person-client"
		clientSecret = "fixture-person-secret"
		refreshToken = "fixture-refresh-token"
		idToken      = "fixture-person-identity"
	)
	for _, tc := range []struct {
		name         string
		wantRefresh  int32
		wantIdentity bool
	}{
		{name: "discovery redirect"},
		{name: "device authorization before discovery redirect"},
		{name: "refresh redirect", wantRefresh: 1},
		{name: "HTTP token endpoint"},
		{name: "issuer mismatch"},
		{name: "uppercase issuer field"},
		{name: "uppercase field shadows issuer mismatch"},
		{name: "uppercase token endpoint field"},
		{name: "uppercase field shadows token endpoint", wantRefresh: 1, wantIdentity: true},
		{name: "valid exact fields with unrelated uppercase fields", wantRefresh: 1, wantIdentity: true},
		{name: "matching HTTPS issuer and endpoint", wantRefresh: 1, wantIdentity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var awayRequests, awayRefreshes, awayClientSecrets, awayRefreshTokens atomic.Int32
			away := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				awayRequests.Add(1)
				if r.ParseForm() == nil {
					if r.Method == http.MethodPost && r.PostForm.Get("grant_type") == "refresh_token" {
						awayRefreshes.Add(1)
					}
					_, basicSecret, _ := r.BasicAuth()
					if r.PostForm.Get("client_secret") == clientSecret || basicSecret == clientSecret {
						awayClientSecrets.Add(1)
					}
					if r.PostForm.Get("refresh_token") == refreshToken {
						awayRefreshTokens.Add(1)
					}
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			if tc.name == "HTTP token endpoint" {
				away.Start()
			} else {
				away.StartTLS()
			}
			t.Cleanup(away.Close)

			var discoveries, redirectedDiscoveries, refreshes atomic.Int32
			issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				origin := "https://" + r.Host
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					discoveries.Add(1)
					metadata := map[string]string{"issuer": origin, "token_endpoint": origin + "/token", "jwks_uri": origin + "/keys"}
					switch tc.name {
					case "discovery redirect":
						http.Redirect(w, r, away.URL+r.URL.Path, http.StatusTemporaryRedirect)
						return
					case "device authorization before discovery redirect":
						http.Redirect(w, r, origin+"/device-metadata", http.StatusTemporaryRedirect)
						return
					case "HTTP token endpoint":
						metadata["token_endpoint"] = away.URL + "/token"
					case "issuer mismatch":
						metadata["issuer"] = away.URL
					case "uppercase issuer field":
						delete(metadata, "issuer")
						metadata["ISSUER"] = origin
					case "uppercase field shadows issuer mismatch":
						_, _ = fmt.Fprintf(w, `{"issuer":%q,"token_endpoint":%q,"jwks_uri":%q,"ISSUER":%q}`,
							away.URL, origin+"/token", origin+"/keys", origin)
						return
					case "uppercase token endpoint field":
						delete(metadata, "token_endpoint")
						metadata["TOKEN_ENDPOINT"] = away.URL + "/token"
					case "uppercase field shadows token endpoint":
						_, _ = fmt.Fprintf(w, `{"issuer":%q,"token_endpoint":%q,"jwks_uri":%q,"TOKEN_ENDPOINT":%q}`,
							origin, origin+"/token", origin+"/keys", away.URL+"/token")
						return
					case "valid exact fields with unrelated uppercase fields":
						_, _ = fmt.Fprintf(w, `{"issuer":%q,"token_endpoint":%q,"ISSUER":%q,"TOKEN_ENDPOINT":{}}`,
							origin, origin+"/token", away.URL)
						return
					}
					_ = json.NewEncoder(w).Encode(metadata)
				case "/device-metadata":
					redirectedDiscoveries.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"issuer": origin, "token_endpoint": origin + "/token",
						"device_authorization_endpoint": origin + "/device", "jwks_uri": origin + "/keys",
					})
				case "/device":
					_, _ = w.Write([]byte(`{"device_code":"fixture-device-code","user_code":"fixture-user-code"}`))
				case "/token":
					refreshes.Add(1)
					if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "refresh_token" ||
						r.PostForm.Get("client_id") != clientID || r.PostForm.Get("client_secret") != clientSecret ||
						r.PostForm.Get("refresh_token") != refreshToken {
						t.Error("issuer did not receive the configured refresh grant")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if tc.name == "refresh redirect" {
						http.Redirect(w, r, away.URL+r.URL.Path, http.StatusTemporaryRedirect)
						return
					}
					_, _ = w.Write([]byte(`{"access_token":"fixture-access","token_type":"Bearer","id_token":"` + idToken + `"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(issuer.Close)
			identity := &PersonIdentity{
				Flow:         &DeviceFlow{Issuer: issuer.URL, ClientID: clientID, ClientSecret: clientSecret, HTTP: issuer.Client()},
				RefreshToken: refreshToken,
			}
			ctx := testwait.Context(t)
			wantDiscoveries, wantRedirectedDiscoveries := int32(1), int32(0)
			if tc.name == "device authorization before discovery redirect" {
				if _, err := identity.Flow.Start(ctx); err != nil {
					t.Fatalf("device authorization failed: %v", err)
				}
				wantDiscoveries, wantRedirectedDiscoveries = 2, 1
			}
			token, kind, err := identity.Token(ctx)
			if tc.wantIdentity {
				if err != nil || token != idToken {
					t.Error("the client did not return the identity from the matching HTTPS issuer")
				}
			} else if err == nil || token != "" || kind != "" {
				t.Error("the client did not refuse the issuer response")
			}
			if discoveries.Load() != wantDiscoveries || redirectedDiscoveries.Load() != wantRedirectedDiscoveries || refreshes.Load() != tc.wantRefresh {
				t.Errorf("issuer got %d discovery requests, %d redirected discoveries and %d refresh grants; want %d, %d and %d",
					discoveries.Load(), redirectedDiscoveries.Load(), refreshes.Load(), wantDiscoveries, wantRedirectedDiscoveries, tc.wantRefresh)
			}
			if awayRequests.Load() != 0 {
				t.Errorf("other peer got %d requests, %d refresh grants, %d client secrets and %d refresh tokens; want zero of each",
					awayRequests.Load(), awayRefreshes.Load(), awayClientSecrets.Load(), awayRefreshTokens.Load())
			}
		})
	}
}

func TestDeviceSignInIssuerDiscoveryEndpoints(t *testing.T) {
	t.Parallel()
	const (
		clientID     = "fixture-device-client"
		clientSecret = "fixture-device-secret"
		deviceCode   = "fixture-device-code"
		userCode     = "fixture-user-code"
		person       = "ada@example.com"
		refreshToken = "fixture-device-refresh"
	)
	idToken := "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"`+person+`"}`)) + ".c2ln"
	for _, tc := range []struct {
		name     string
		httpPeer bool
		refuse   bool
	}{
		{name: "lowercase HTTPS discovery"},
		{name: "uppercase token endpoint after lowercase"},
		{name: "uppercase device endpoint after lowercase"},
		{name: "valid exact fields with unrelated uppercase fields"},
		{name: "uppercase issuer shadows mismatch", refuse: true},
		{name: "HTTP token endpoint", httpPeer: true, refuse: true},
		{name: "HTTP device endpoint", httpPeer: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var awayRequests, awayClientSecrets, awayDeviceCodes atomic.Int32
			away := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				awayRequests.Add(1)
				if r.ParseForm() == nil {
					_, basicSecret, _ := r.BasicAuth()
					if r.PostForm.Get("client_secret") == clientSecret || basicSecret == clientSecret {
						awayClientSecrets.Add(1)
					}
					if r.PostForm.Get("device_code") == deviceCode {
						awayDeviceCodes.Add(1)
					}
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			if tc.httpPeer {
				away.Start()
			} else {
				away.StartTLS()
			}
			t.Cleanup(away.Close)

			var issuerRequests atomic.Int32
			issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				origin := "https://" + r.Host
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					namedIssuer, deviceURL, tokenURL := origin, origin+"/device", origin+"/token"
					var extra string
					switch tc.name {
					case "uppercase token endpoint after lowercase":
						extra = fmt.Sprintf(`,"TOKEN_ENDPOINT":%q`, away.URL+"/token")
					case "uppercase device endpoint after lowercase":
						extra = fmt.Sprintf(`,"DEVICE_AUTHORIZATION_ENDPOINT":%q`, away.URL+"/device")
					case "valid exact fields with unrelated uppercase fields":
						extra = fmt.Sprintf(`,"ISSUER":%q,"TOKEN_ENDPOINT":{},"DEVICE_AUTHORIZATION_ENDPOINT":[]`, away.URL)
					case "uppercase issuer shadows mismatch":
						namedIssuer, tokenURL = away.URL, away.URL+"/token"
						extra = fmt.Sprintf(`,"ISSUER":%q`, origin)
					case "HTTP token endpoint":
						tokenURL = away.URL + "/token"
					case "HTTP device endpoint":
						deviceURL = away.URL + "/device"
					}
					_, _ = fmt.Fprintf(w, `{"issuer":%q,"device_authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q%s}`,
						namedIssuer, deviceURL, tokenURL, origin+"/keys", extra)
				case "/device":
					issuerRequests.Add(1)
					_, _ = fmt.Fprintf(w, `{"device_code":%q,"user_code":%q,"interval":1}`, deviceCode, userCode)
				case "/token":
					issuerRequests.Add(1)
					if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != deviceCodeGrantType ||
						r.PostForm.Get("client_id") != clientID || r.PostForm.Get("client_secret") != clientSecret ||
						r.PostForm.Get("device_code") != deviceCode {
						t.Error("issuer did not receive the fixture device grant")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = fmt.Fprintf(w, `{"access_token":"fixture-access","token_type":"Bearer","refresh_token":%q,"id_token":%q}`, refreshToken, idToken)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(issuer.Close)

			ctx := testwait.Context(t)
			flow := &DeviceFlow{Issuer: issuer.URL, ClientID: clientID, ClientSecret: clientSecret, HTTP: issuer.Client()}
			authorization, err := flow.Start(ctx)
			wantIssuerRequests := int32(2)
			if tc.refuse {
				wantIssuerRequests = 0
				if err == nil || authorization != nil {
					t.Error("Start accepted the discovery document")
				}
				authorization = &oauth2.DeviceAuthResponse{DeviceCode: deviceCode, Interval: 1}
			} else if err != nil || authorization == nil || authorization.UserCode != userCode {
				t.Error("Start did not return the issuer's device authorization")
			}
			if authorization != nil {
				signIn, err := flow.Wait(ctx, authorization)
				if tc.refuse {
					if err == nil || signIn != nil {
						t.Error("Wait accepted the discovery document")
					}
				} else if err != nil || signIn == nil || signIn.Person != person ||
					signIn.IDToken != idToken || signIn.RefreshToken != refreshToken {
					t.Error("Wait did not return the issuer's sign-in")
				}
			}
			if got := issuerRequests.Load(); got != wantIssuerRequests {
				t.Errorf("issuer got %d device authorization and poll requests, want %d", got, wantIssuerRequests)
			}
			if awayRequests.Load() != 0 {
				t.Errorf("other peer got %d requests, %d client secrets and %d device codes, want zero of each",
					awayRequests.Load(), awayClientSecrets.Load(), awayDeviceCodes.Load())
			}
		})
	}
}
