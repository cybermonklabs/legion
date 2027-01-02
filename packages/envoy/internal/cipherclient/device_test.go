package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/roundtrip"
)

func TestDeviceSignInAsksForWhoTheyAreAndNothingElse(t *testing.T) {
	t.Parallel()
	const (
		clientID     = "example-device-client.apps.googleusercontent.example"
		clientSecret = "ex" + "ample-device-client-secret"
		person       = "ada@example.com"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	issuer.EnableDeviceFlow(key, clientID, clientSecret)
	issuer.SignInByDefault(map[string]any{
		"sub": person, "email": person, "email_verified": true, "hd": "example.com",
	})

	asked := &recordingTransport{base: ownTransport(t)}
	flow := &DeviceFlow{
		Issuer: issuer.URL(), ClientID: clientID, ClientSecret: clientSecret,
		HTTP: &http.Client{Transport: asked},
	}
	ctx := context.Background()
	authorization, err := flow.Start(ctx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if authorization.UserCode == "" || authorization.VerificationURI == "" {
		t.Fatalf("the sign-in answered %+v, want a code for the person to type and the page to type it on", authorization)
	}
	if scopes := asked.scopes(); !slices.Equal(scopes, []string{"openid", "email"}) {
		t.Errorf("the sign-in asked for the scopes %v, want openid and email alone", scopes)
	}
	if err := issuer.ApproveDeviceCode(authorization.UserCode); err != nil {
		t.Fatalf("the person types the code in: %v", err)
	}
	authorization.Interval = 1
	signIn, err := flow.Wait(ctx, authorization)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if signIn.Person != person {
		t.Errorf("the sign-in names %q, want %q: the person the identity token's email claim names", signIn.Person, person)
	}
	if signIn.IDToken == "" || signIn.RefreshToken == "" {
		t.Fatal("the sign-in left no identity token or no refresh token, so this machine could not renew it without the person")
	}

	identity := &PersonIdentity{Flow: flow, RefreshToken: signIn.RefreshToken, Person: person}
	token, tokenType, err := identity.Token(ctx)
	if err != nil {
		t.Fatalf("the person's identity at the next trade: %v", err)
	}
	if tokenType != oauthwire.SubjectTokenTypePerson {
		t.Errorf("a person's token is presented as %q, want %q", tokenType, oauthwire.SubjectTokenTypePerson)
	}
	if token == "" {
		t.Error("the refresh answered no identity token")
	}
	if got, err := PersonOf(token); err != nil || got != person {
		t.Errorf("the renewed token names %q (%v), want %q", got, err, person)
	}
}

func TestASignInTheIssuerNoLongerHonoursNamesTheCommandThatMakesAnother(t *testing.T) {
	t.Parallel()
	const clientID, clientSecret = "ex" + "ample-device-client", "example-device-client-secret"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	issuer.EnableDeviceFlow(key, clientID, clientSecret)
	issuer.SignInByDefault(map[string]any{"sub": "ada", "email": "ada@example.com", "email_verified": true})
	flow := &DeviceFlow{Issuer: issuer.URL(), ClientID: clientID, ClientSecret: clientSecret, HTTP: &http.Client{Transport: ownTransport(t)}}
	_, err := flow.Refresh(context.Background(), "a-refresh-token-this-issuer-never-issued")
	if err == nil || !strings.Contains(err.Error(), "agent-secrets login") {
		t.Fatalf("Refresh with a retired refresh token = %v, want a refusal naming `agent-secrets login`", err)
	}
}

func TestOnlyTheIssuersRefusalEndsASignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		code   string
		ended  bool
	}{
		{http.StatusBadRequest, "invalid_grant", true},
		{http.StatusUnauthorized, "invalid_grant", true},
		{http.StatusForbidden, "invalid_grant", false},
		{http.StatusTooManyRequests, "invalid_grant", false},
		{http.StatusInternalServerError, "invalid_grant", false},
		{http.StatusServiceUnavailable, "invalid_grant", false},
		{http.StatusBadRequest, "invalid_request", false},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.code), func(t *testing.T) {
			rig := newSignInRig(t, nil)
			record := rig.signIn(t, "ada@example.com")
			rig.issuer.FailToken(tc.status, tc.code)
			signIn, err := rig.flow.Refresh(context.Background(), record.RefreshToken)
			if signIn != nil || err == nil {
				t.Fatalf("Refresh answered %+v, %v; want the failure", signIn, err)
			}
			if ended := errors.Is(err, ErrSignInEnded); ended != tc.ended {
				t.Errorf("Refresh = %v, ErrSignInEnded %t; want %t", err, ended, tc.ended)
			}
			if named := strings.Contains(err.Error(), SignInCommand); named != tc.ended {
				t.Errorf("Refresh = %v, naming %s %t; want %t: only an ended sign-in names the command that makes another", err, SignInCommand, named, tc.ended)
			}
		})
	}
}

func TestPersonIdentityRefreshesWithoutDeviceAuthorization(t *testing.T) {
	t.Parallel()
	signingIssuer := oidctest.New(t)
	key := signingIssuer.PublishKey(t, "fixture-signing-key")
	claims := signingIssuer.Claims("ada", "example-person-client")
	claims["email"] = "ada@example.com"
	idToken := signingIssuer.Mint(t, key, claims)
	identity := personRefreshFixture(t, idToken, false)

	token, kind, err := identity.Token(t.Context())
	if err != nil {
		t.Fatalf("refresh through an issuer with no device authorization endpoint: %v", err)
	}
	if token != idToken || kind != oauthwire.SubjectTokenTypePerson {
		t.Fatal("the person source did not return the issued identity token and its person token type")
	}
	if _, err := identity.Flow.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "device_authorization_endpoint") {
		t.Fatalf("starting device authorization after refresh should report the missing endpoint, got %v", err)
	}
}

func TestPersonIdentityLeavesIdentityTokenValidationToTheBroker(t *testing.T) {
	t.Parallel()
	const issued = "fixture-issuer-identity"
	identity := personRefreshFixture(t, issued, true)
	token, kind, err := identity.Token(t.Context())
	if err != nil {
		t.Fatalf("get the issuer's identity token for exchange: %v", err)
	}
	if token != issued || kind != oauthwire.SubjectTokenTypePerson {
		t.Fatal("the person source did not return the issuer's exact token and its person token type")
	}
}

func TestPersonIdentityStillRequiresAnIdentityToken(t *testing.T) {
	t.Parallel()
	identity := personRefreshFixture(t, "", true)
	token, kind, err := identity.Token(t.Context())
	if token != "" || kind != "" || err == nil || !strings.Contains(err.Error(), "id_token") {
		t.Fatal("a refresh response without an identity token must produce an error and no subject")
	}
}

func personRefreshFixture(t *testing.T, idToken string, hasDeviceAuthorization bool) *PersonIdentity {
	t.Helper()
	const clientID = "example-person-client"
	const clientSecret = "fixture-client-secret"
	const refreshToken = "fixture-refresh-token"
	issuer := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		origin := "http://" + r.Host
		var answer map[string]string
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			answer = map[string]string{"issuer": origin, "token_endpoint": origin + "/token", "jwks_uri": origin + "/keys"}
			if hasDeviceAuthorization {
				answer["device_authorization_endpoint"] = origin + "/device"
			}
		case "/token":
			if r.Method != http.MethodPost || r.ParseForm() != nil ||
				r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != refreshToken ||
				r.Form.Get("client_id") != clientID || r.Form.Get("client_secret") != clientSecret {
				t.Error("the issuer did not receive the refresh grant and client credentials in the POST form")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answer = map[string]string{"access_token": "fixture-access-token", "token_type": "Bearer"}
			if idToken != "" {
				answer["id_token"] = idToken
			}
		default:
			t.Error("the issuer received a request outside discovery and refresh")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error("could not write the issuer fixture response")
		}
	})
	return &PersonIdentity{
		Flow:         &DeviceFlow{Issuer: issuer, ClientID: clientID, ClientSecret: clientSecret, HTTP: ownHTTPClient(t)},
		RefreshToken: refreshToken,
		Person:       "ada@example.com",
	}
}

type recordingTransport struct {
	base  http.RoundTripper
	forms []url.Values
}

func (r *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil && request.GetBody != nil {
		if body, err := request.GetBody(); err == nil {
			defer body.Close()
			buffer := make([]byte, 1<<16)
			n, _ := body.Read(buffer)
			if form, err := url.ParseQuery(string(buffer[:n])); err == nil {
				r.forms = append(r.forms, form)
			}
		}
	}
	return r.base.RoundTrip(request)
}

func (r *recordingTransport) scopes() []string {
	for _, form := range r.forms {
		if scope := form.Get("scope"); scope != "" {
			return strings.Fields(scope)
		}
	}
	return nil
}

func TestASignInHoldsTheIssuersIntervalAndLifetime(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	idToken := issuer.Mint(t, key, map[string]any{"email": person})

	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		authorization := &oauth2.DeviceAuthResponse{DeviceCode: "device-code", Interval: -3, Expiry: started.Add(2 * time.Hour)}
		polls := 0
		flow := deviceTimingFlow(roundtrip.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			polls++
			if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != deviceCodeGrantType || r.Form.Get("device_code") != authorization.DeviceCode {
				t.Errorf("poll form = %v, %v; want the device-code grant", r.Form, err)
			}
			if took := time.Since(started); took != time.Second {
				t.Errorf("first poll after %s; want 1s", took)
			}
			if deadline, ok := r.Context().Deadline(); !ok || !deadline.Equal(started.Add(time.Hour)) {
				t.Errorf("poll deadline = %v, %t; want one hour from the start", deadline, ok)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "access", "token_type": "Bearer", "refresh_token": "refresh", "id_token": idToken,
			})
		})))
		signIn, err := flow.Wait(t.Context(), authorization)
		if err != nil || signIn == nil || signIn.Person != person || polls != 1 {
			t.Fatalf("Wait = %+v, %v after %d polls; want %s after one poll", signIn, err, polls, person)
		}
		if authorization.Interval != -3 || !authorization.Expiry.Equal(started.Add(2*time.Hour)) {
			t.Errorf("Wait changed the caller's authorization to %+v", authorization)
		}
	})
}

func TestASignInWhoseCodeLapsesBeforeItsFirstPollTimesOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		flow := deviceTimingFlow(roundtrip.Func(func(*http.Request) (*http.Response, error) {
			t.Error("the issuer was polled after its code lapsed")
			return nil, errors.New("unexpected device poll")
		}))
		started := time.Now()
		const lifetime = 200 * time.Millisecond
		authorization := &oauth2.DeviceAuthResponse{DeviceCode: "device-code", Interval: 60, Expiry: started.Add(lifetime)}
		signIn, err := flow.Wait(t.Context(), authorization)
		if signIn != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasSuffix(err.Error(), ": "+redact.ClassTimedOut) {
			t.Fatalf("Wait = %+v, %v; want no sign-in and the code's deadline", signIn, err)
		}
		if took := time.Since(started); took != lifetime {
			t.Fatalf("Wait ended after %s; want %s", took, lifetime)
		}
	})
}

func TestTheDeviceGrantsBoundsHoldTheIntervalAndTheLifetime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		interval, wantInterval int64
		expiry, wantExpiry     time.Time
		hourEnds               bool
	}{
		{-3, 1, now.Add(10 * time.Minute), now.Add(10 * time.Minute), false},
		{0, 5, time.Time{}, now.Add(time.Hour), true},
		{30, 30, now.Add(2 * time.Hour), now.Add(time.Hour), true},
		{90, 90, now.Add(time.Hour), now.Add(time.Hour), false},
		{86400, 3600, now.Add(-time.Minute), now.Add(-time.Minute), false},
		{1e12, 3600, now.Add(time.Hour), now.Add(time.Hour), false},
	} {
		da := &oauth2.DeviceAuthResponse{Interval: c.interval, Expiry: c.expiry}
		hourEnds := BoundDeviceAuth(da, now)
		if da.Interval != c.wantInterval || !da.Expiry.Equal(c.wantExpiry) || hourEnds != c.hourEnds {
			t.Errorf("an interval of %d and an end %v held to %d and %v, the hour ending it %v, want %d and %v, %v", c.interval, c.expiry, da.Interval, da.Expiry, hourEnds, c.wantInterval, c.wantExpiry, c.hourEnds)
		}
	}
	da := &oauth2.DeviceAuthResponse{Expiry: time.Now().UTC().Add(10 * time.Minute)}
	BoundDeviceAuth(da, time.Now())
	if da.Expiry == da.Expiry.Round(0) {
		t.Error("the bounded end carries no monotonic reading, so a comparison with it reads the wall clock")
	}
	var wrapped oauth2.DeviceAuthResponse
	if err := json.Unmarshal([]byte(`{"device_code": "d", "user_code": "u", "expires_in": 18446744974}`), &wrapped); err != nil {
		t.Fatalf("read a device authorization whose lifetime wraps: %v", err)
	}
	hourEnds := BoundDeviceAuth(&wrapped, time.Now())
	if left := time.Until(wrapped.Expiry); hourEnds || left > 901*time.Second || left < 800*time.Second {
		t.Errorf("a lifetime of 18446744974 s left %v of the code, the hour ending it %v, want about 900 s, the hour not ending it", left, hourEnds)
	}
}

const deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"

func deviceTimingFlow(transport http.RoundTripper) *DeviceFlow {
	const issuer = "https://issuer.example"
	return &DeviceFlow{
		Issuer: issuer,
		HTTP:   &http.Client{Transport: transport},
		config: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: issuer + "/token", AuthStyle: oauth2.AuthStyleInParams}},
	}
}
