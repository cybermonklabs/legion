package ciphertokentest

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
)

// TradeBroker is a stub of the secrets broker's token endpoint: it mints tok-N for each trade,
// bound to the key the trade's DPoP proof embeds, for the session the trade names, and Introspect
// reads that binding back, as the NATS auth service's introspection does. Each binding expires an
// hour past the present of the clock it stamps on.
type TradeBroker struct {
	// Server is the stub's own server: its URL is the broker URL a client trades at
	// (cipherclient.BrokerURLVar).
	Server *httptest.Server

	mu    sync.Mutex
	bound map[string]ciphertoken.Introspection
	now   clock.Clock
}

// NewTradeBroker serves the stub until the test ends, stamping each binding on now.
func NewTradeBroker(t testing.TB, now clock.Clock) *TradeBroker {
	t.Helper()
	b := &TradeBroker{bound: map[string]ciphertoken.Introspection{}, now: now}
	b.Server = httptest.NewServer(http.HandlerFunc(b.trade))
	t.Cleanup(b.Server.Close)
	return b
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
