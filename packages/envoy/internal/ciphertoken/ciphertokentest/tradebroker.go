package ciphertokentest

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TradeBroker is a stub of the secrets broker's token endpoint: it mints tok-N for each trade,
// bound to the key the trade's DPoP proof embeds, for the session the trade names, and Introspect
// reads that binding back, as the NATS auth service's introspection does. It also serves the
// broker's introspection route (POST ciphertoken.IntrospectPath), as a listener process that takes
// broker tokens asks it, with the same binding, and keeps each answer it gave there (Presented).
// Each binding expires an hour past the present of the clock it stamps on.
type TradeBroker struct {
	// Server is the stub's own server: its URL is the broker URL a client trades at
	// (cipherclient.BrokerURLVar), and the one a listener introspects at.
	Server *httptest.Server

	mu    sync.Mutex
	bound map[string]ciphertoken.Introspection
	// presented is every answer the introspection route gave, in the order it gave them.
	presented []ciphertoken.Introspection
	now       clock.Clock
}

// NewTradeBroker serves the stub until the test ends, stamping each binding on now.
func NewTradeBroker(t testing.TB, now clock.Clock) *TradeBroker {
	t.Helper()
	b := &TradeBroker{bound: map[string]ciphertoken.Introspection{}, now: now}
	b.Server = httptest.NewServer(http.HandlerFunc(b.serve))
	testcleanup.Add(t, b.Server.Close)
	return b
}

// serve answers a POST of the introspection route as the broker's introspection does, and every
// other request as a trade.
func (b *TradeBroker) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == ciphertoken.IntrospectPath {
		b.introspect(w, r)
		return
	}
	b.trade(w, r)
}

// introspect answers the form's token with the binding the broker minted it with, or the inactive
// answer of a token it never minted, as RFC 7662's JSON, and keeps the answer. A form it cannot
// read is answered 400.
func (b *TradeBroker) introspect(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "unreadable form", http.StatusBadRequest)
		return
	}
	answer, _ := b.Introspect(r.Context(), r.PostForm.Get("token"))
	b.mu.Lock()
	b.presented = append(b.presented, answer)
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// Presented is every answer the introspection route gave, in the order it gave them, as a copy:
// the bindings of the tokens a listener was presented and asked about.
func (b *TradeBroker) Presented() []ciphertoken.Introspection {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.presented)
}

// trade answers one trade: a token bound to the thumbprint of the key the DPoP proof's header
// embeds, for the session the form names. A trade it cannot read is answered 400, naming what it
// lacked.
func (b *TradeBroker) trade(w http.ResponseWriter, r *http.Request) {
	header, _, _ := strings.Cut(r.Header.Get("DPoP"), ".")
	raw, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		http.Error(w, "no proof", http.StatusBadRequest)
		return
	}
	var fields struct {
		JWK jose.JSONWebKey `json:"jwk"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		http.Error(w, "no key", http.StatusBadRequest)
		return
	}
	sum, err := fields.JWK.Thumbprint(crypto.SHA256)
	if err != nil {
		http.Error(w, "no thumbprint", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "unreadable form", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	token := fmt.Sprintf("tok-%d", len(b.bound)+1)
	b.bound[token] = ciphertoken.Introspection{
		Active: true, Session: r.PostForm.Get(oauthwire.FormSession), Person: "person@example.com",
		ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
		Thumbprint: base64.RawURLEncoding.EncodeToString(sum), ExpiresAt: b.now.Now().Add(time.Hour).Unix(),
		// The longest valid_for (oauthwire.MaxValidFor): without it the auth service admits no session.
		ValidFor: new(int64(oauthwire.MaxValidFor / time.Second)),
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
}

// Introspect is the binding of token the broker minted, or an inactive answer for a token it never
// minted.
func (b *TradeBroker) Introspect(_ context.Context, token string) (ciphertoken.Introspection, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[token], nil
}
