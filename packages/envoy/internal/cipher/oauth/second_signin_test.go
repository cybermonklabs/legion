package oauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const secondSignInType = "urn:example:params:oauth:token-type:second-sign-in"

type secondSignIn struct{}

func (secondSignIn) Kind() identity.Kind { return "second-sign-in" }

func (secondSignIn) TokenTypes() []identity.TokenType {
	return []identity.TokenType{{Name: secondSignInType, Launcher: identity.LauncherSignIn}}
}

func (secondSignIn) Listings() []exchange.Listing { return nil }

func (secondSignIn) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, exchange.ErrNoEntry
}

func (secondSignIn) LauncherSubject(identity.Trade, exchange.Claims, string) (string, string) {
	return "", ""
}

func (secondSignIn) ReadSubject(string) (identity.Subject, bool) { return identity.Subject{}, false }

func (secondSignIn) Principal(address string) string { return "second-sign-in:" + address }

// If this test fails because it is brittle, delete it.
func TestASecondSignInProviderIsHeldToTheHolderRule(t *testing.T) {
	t.Parallel()
	registry, err := identity.NewRegistry([]identity.Provider{secondSignIn{}}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	t.Run("the DPoP-Holder rule", func(t *testing.T) {
		p := &Provider{exchange: ExchangeConfig{Registry: registry}}
		if !p.signIn(secondSignInType) {
			t.Fatalf("the registry does not read %s as a sign-in, though its provider declares LauncherSignIn", secondSignInType)
		}
		request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/oauth/token", nil)
		session := &oauthstore.ExchangeSession{}
		key, err := p.holderKey(t.Context(), request, secondSignInType, session, true)
		if err == nil {
			t.Fatalf("a sign-in's read trade with no DPoP-Holder proof was given the holder key %q, want the refusal", key)
		}
		if !strings.Contains(describe(err), "DPoP-Holder") {
			t.Errorf("the refusal reads %q, which does not name the DPoP-Holder proof", describe(err))
		}
		if key, err := p.holderKey(t.Context(), request, secondSignInType, session, false); err != nil || key != "" {
			t.Errorf("a trade asking for no read = %q, %v; want no holder key and no refusal", key, err)
		}
	})

	t.Run("the approve capability", func(t *testing.T) {
		st, err := store.Open(t.Context(), storetest.URL(t))
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}
		t.Cleanup(st.Close)
		p := &Provider{
			exchange: ExchangeConfig{Registry: registry},
			store:    oauthstore.New(st.Pool),
			approve: &ApproveSettings{
				Entry: func(*policy.Set) (MintedEntry, bool) {
					return MintedEntry{Digest: strings.Repeat("ab", 32), Hosts: []string{"dispatch.test"}}, true
				},
				ProxyURL: "http://proxy.test:3128",
			},
		}
		_, err = p.grantApprove(t.Context(), oauthstore.NewExchangeSession(), oauthwire.Claims{}, secondSignInType, "credential-1")
		if err != nil && strings.Contains(describe(err), approveTypeRefusal) {
			t.Errorf("grantApprove of the second provider's sign-in was refused as a type that mints no sign-in: %q", describe(err))
		}
		_, err = p.grantApprove(t.Context(), oauthstore.NewExchangeSession(), oauthwire.Claims{}, oauthwire.SubjectTokenTypeKubernetes, "credential-1")
		if err == nil || !strings.Contains(describe(err), approveTypeRefusal) {
			t.Errorf("grantApprove of a pod's trade = %v, want the refusal of a type that mints no sign-in", err)
		}
	})
}

const approveTypeRefusal = "Only a person's sign-in is traded for the approve capability's proxy placeholder"

// If this test fails because it is brittle, delete it.
func TestALauncherSubjectIsNeverEmpty(t *testing.T) {
	t.Parallel()
	registry, err := identity.NewRegistry([]identity.Provider{secondSignIn{}}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	p := &Provider{exchange: ExchangeConfig{Registry: registry}}
	subject, _, err := p.launcherSubject(secondSignInType, oauthstore.NewExchangeSession(), oauthwire.Claims{}, "thumbprint")
	if err == nil || !strings.Contains(err.Error(), "wrote no launcher subject") {
		t.Errorf("launcherSubject of a provider that writes \"\" = %q, %v; want the refusal", subject, err)
	}
}

func describe(err error) string {
	var refusal *oauth2.RFC6749Error
	if !errors.As(err, &refusal) {
		return err.Error()
	}
	return refusal.GetDescription() + " " + refusal.Debug()
}
