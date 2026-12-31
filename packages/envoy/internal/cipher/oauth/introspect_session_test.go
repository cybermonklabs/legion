package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

var sessionTestReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-reader"}

type checkedIntrospection struct {
	oauth2.Provider
	request oauth2.AccessRequester
}

func (c checkedIntrospection) IntrospectToken(context.Context, string, oauth2.TokenUse, oauth2.Session, ...string) (oauth2.TokenUse, oauth2.AccessRequester, error) {
	return oauth2.AccessToken, c.request, nil
}

func TestAnActiveAnswerWithoutAReadableSessionHasZeroValidity(t *testing.T) {
	t.Parallel()
	pool, err := testpool.NewPool(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := oauthstore.New(pool)
	if _, err := store.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, err := store.PinIssuer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	strategy := &codeStrategy{HMACCoreStrategy: compose.NewOAuth2HMACStrategy(&issuerConfig{&oauth2.Config{}}), store: store}
	token, _, err := strategy.GenerateAccessToken(ctx, nil)
	if err != nil {
		t.Fatal("generate a token for the library's successful check")
	}
	for _, row := range []struct {
		name    string
		session oauth2.Session
	}{
		{"a default session rather than an exchange session", &oauth2.DefaultSession{}},
		{"an exchange session with no default session", &oauthstore.ExchangeSession{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := oauth2.NewAccessRequest(row.session)
			request.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
			request.GrantedScope = oauth2.Arguments{"example"}
			provider := &Provider{strategy: strategy, store: store, oauth: checkedIntrospection{request: request}}
			answer, err := provider.IntrospectAs(t.Context(), token, sessionTestReader)
			want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Scope: "example", ValidFor: new(int64(0))}
			if err != nil || !reflect.DeepEqual(answer, want) {
				t.Fatalf("a successful library check with %s = %+v, %v, want %+v: no readable expiry can authorize a duration", row.name, answer, err, want)
			}
		})
	}
}

func TestAccessValidationUsesTheSelectedInstantWithoutChangingTheRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	config := &oauth2.Config{AccessTokenLifespan: 20 * time.Second, GlobalSecret: []byte("0123456789abcdef0123456789abcdef")}
	core := compose.NewOAuth2HMACStrategy(config)
	token, _, err := core.GenerateAccessToken(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	random, signature, found := strings.Cut(token, ".")
	if !found || strings.Contains(signature, ".") {
		t.Fatal("the composed strategy did not issue an unprefixed two-part token")
	}
	for _, shape := range []string{"default", "exchange"} {
		for _, expiryMap := range []string{"stored", "empty", "nil"} {
			for _, row := range []struct {
				name    string
				at      time.Time
				expired bool
			}{
				{"before", expiry.Add(-time.Nanosecond), false},
				{"equal", expiry, false},
				{"after", expiry.Add(time.Nanosecond), true},
			} {
				t.Run(fmt.Sprintf("%s/expiry=%s/%s", shape, expiryMap, row.name), func(t *testing.T) {
					session := &oauth2.DefaultSession{}
					var requestSession oauth2.Session = session
					if shape == "exchange" {
						requestSession = &oauthstore.ExchangeSession{DefaultSession: session}
					}
					request := oauth2.NewAccessRequest(requestSession)
					request.RequestedAt = expiry.Add(-20 * time.Second)
					switch expiryMap {
					case "stored":
						session.SetExpiresAt(oauth2.AccessToken, expiry)
						request.RequestedAt = expiry.Add(-time.Hour)
					case "empty":
						session.ExpiresAt = map[oauth2.TokenType]time.Time{}
					}
					before, err := json.Marshal(request)
					if err != nil {
						t.Fatal(err)
					}
					strategy := &codeStrategy{HMACCoreStrategy: core, accessTokenNow: func() time.Time { return row.at.In(time.FixedZone("selected", 3600)) }}
					for _, presented := range []string{token, random, random + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA." + signature} {
						err := strategy.ValidateAccessToken(ctx, request, presented)
						if row.expired {
							if !errors.Is(err, oauth2.ErrTokenExpired) || oauth2.ErrorToRFC6749Error(err).HintField != fmt.Sprintf("Access Token expired at '%s'.", expiry) {
								t.Errorf("expired validation = %v, want the established expiry error and hint", err)
							}
						} else if want := core.Enigma.Validate(ctx, presented); (err == nil) != (want == nil) || err != nil && !reflect.DeepEqual(oauth2.ErrorToRFC6749Error(err), oauth2.ErrorToRFC6749Error(want)) {
							t.Errorf("validation at %s = %v, want the unprefixed signature result %v", row.name, err, want)
						}
					}
					after, err := json.Marshal(request)
					if err != nil || string(after) != string(before) {
						t.Fatalf("validation changed the request: before %s, after %s, %v", before, after, err)
					}
				})
			}
		}
	}
}

func TestNilAccessValidationKeepsTheLibraryDecision(t *testing.T) {
	t.Parallel()
	core := compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: []byte("0123456789abcdef0123456789abcdef")})
	strategy := &codeStrategy{HMACCoreStrategy: core}
	token, _, err := core.GenerateAccessToken(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, expires := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Hour), {}} {
		request := oauth2.NewAccessRequest(&oauth2.DefaultSession{})
		request.GetSession().SetExpiresAt(oauth2.AccessToken, expires)
		for _, presented := range []string{token, "malformed"} {
			got := strategy.ValidateAccessToken(t.Context(), request, presented)
			want := core.ValidateAccessToken(t.Context(), request, presented)
			if (got == nil) != (want == nil) || got != nil && !reflect.DeepEqual(oauth2.ErrorToRFC6749Error(got), oauth2.ErrorToRFC6749Error(want)) {
				t.Errorf("nil-clock validation = %v, want the library's %v", got, want)
			}
		}
	}
}

func TestAccessResponsesKeepTheLibraryRoundingAndZeroExpiryFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2001, 2, 3, 4, 5, 6, 500000000, time.UTC)
	for _, row := range []struct {
		name    string
		expires time.Time
		want    int64
	}{
		{"fractional", now.Add(2800 * time.Millisecond), 2},
		{"negative", now.Add(-2800 * time.Millisecond), -2},
		{"fallback", time.Time{}, 17},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := oauth2.NewAccessRequest(&oauth2.DefaultSession{})
			request.GetSession().SetExpiresAt(oauth2.AccessToken, row.expires)
			response := oauth2.NewAccessResponse()
			selected := accessTokenResponder{AccessResponder: response, request: request, now: func() time.Time { return now }}
			selected.SetExpiresIn(17 * time.Second)
			if got := response.ToMap()["expires_in"]; got != row.want {
				t.Fatalf("expires_in = %v, want %d", got, row.want)
			}
		})
	}
}
