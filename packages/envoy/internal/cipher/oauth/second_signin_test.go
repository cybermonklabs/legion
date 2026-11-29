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
)

// secondSignInType is the subject token type of the stand-in below: a second provider whose
// trades mint a person's sign-in credential, as Google's do today. The URN is of no deployment;
// what matters is that no code outside its provider knows it.
const secondSignInType = "urn:example:params:oauth:token-type:second-sign-in"

// secondSignIn is a provider of one token type that mints a person's sign-in credential
// (identity.LauncherSignIn). It decides nothing and lists nothing: the rules under test read a
// type's launcher off the registry, and a provider that declares one is all they need.
type secondSignIn struct{}

func (secondSignIn) Kind() identity.Kind { return "second-sign-in" }

func (secondSignIn) TokenTypes() []identity.TokenType {
	// Unconfigured: the broker was told of no issuer for it, which the registry takes, and the
	// rules under test read its launcher either way.
	return []identity.TokenType{{Name: secondSignInType, Launcher: identity.LauncherSignIn}}
}

func (secondSignIn) Listings() []exchange.Listing { return nil }

func (secondSignIn) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, exchange.ErrNoEntry
}

func (secondSignIn) LauncherSubject(identity.Trade, exchange.Claims, string) (string, string) {
	return "", ""
}

func (secondSignIn) CallerVerifier([]string) identity.CallerVerifier { return nil }

func (secondSignIn) ReadSubject(string) (identity.Subject, bool) { return identity.Subject{}, false }

func (secondSignIn) Principal(address string) string { return "second-sign-in:" + address }

// TestASecondSignInProviderIsHeldToTheHolderRule: the DPoP-Holder rule and the approve grant ask
// the registry what a token type mints, not whether the type is Google's. A second provider whose
// trades mint a person's sign-in credential is held to both the day it is registered: its read
// trade without a DPoP-Holder proof is refused with the sign-in's own words, and its sign-in is
// the one kind of trade the approve capability answers.
//
// This is the rule a kind-named branch would skip. Before the branches read
// identity.LauncherSignIn, this provider's read trade was given a token bound to no holder key.
func TestASecondSignInProviderIsHeldToTheHolderRule(t *testing.T) {
	registry, err := identity.NewRegistry([]identity.Provider{secondSignIn{}}, []identity.Provider{secondSignIn{}}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	p := &Provider{exchange: ExchangeConfig{Registry: registry}}
	if !p.signIn(secondSignInType) {
		t.Fatalf("the registry does not read %s as a sign-in, though its provider declares LauncherSignIn", secondSignInType)
	}

	// A read trade of that type with no DPoP-Holder proof: refused, naming the proof the sign-in
	// must send, as a Google sign-in's read trade is.
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/oauth/token", nil)
	session := &oauthstore.ExchangeSession{}
	key, err := p.holderKey(t.Context(), request, secondSignInType, session, true)
	if err == nil {
		t.Fatalf("a sign-in's read trade with no DPoP-Holder proof was given the holder key %q, want the refusal", key)
	}
	if !strings.Contains(describe(err), "DPoP-Holder") {
		t.Errorf("the refusal reads %q, which does not name the DPoP-Holder proof", describe(err))
	}

	// A trade that asks for no read may send none, as before.
	if key, err := p.holderKey(t.Context(), request, secondSignInType, session, false); err != nil || key != "" {
		t.Errorf("a trade asking for no read = %q, %v; want no holder key and no refusal", key, err)
	}

	// The approve capability answers a sign-in and nothing else: with no approve entry this
	// broker serves none, so the refusal is the capability's, not the token type's.
	_, err = p.grantApprove(t.Context(), &oauthstore.ExchangeSession{}, secondSignInType, "credential-1")
	if err == nil || !strings.Contains(describe(err), "approve capability") {
		t.Errorf("grantApprove of a sign-in on a broker serving no approve capability = %q, want its own refusal", describe(err))
	}
	// A type that mints no sign-in is refused by the same question.
	if _, err := p.grantApprove(t.Context(), &oauthstore.ExchangeSession{}, oauthwire.SubjectTokenTypeKubernetes, "credential-1"); err == nil {
		t.Error("grantApprove of a pod's trade was answered, want the refusal")
	}
}

// describe is what an operator reads of a refusal: its hint and its debug text, which an
// RFC 6749 error keeps apart from its code.
func describe(err error) string {
	var refusal *oauth2.RFC6749Error
	if !errors.As(err, &refusal) {
		return err.Error()
	}
	return refusal.GetDescription() + " " + refusal.Debug()
}
