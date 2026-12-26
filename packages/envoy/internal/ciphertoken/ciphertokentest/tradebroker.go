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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type TradeBroker struct {
	Server *httptest.Server

	mu        sync.Mutex
	bound     map[string]ciphertoken.Introspection
	presented []ciphertoken.Introspection
	now       clock.Clock
}

func NewTradeBroker(t testing.TB, now clock.Clock) *TradeBroker {
	t.Helper()
	b := &TradeBroker{bound: map[string]ciphertoken.Introspection{}, now: now}
	b.Server = httptest.NewServer(http.HandlerFunc(b.serve))
	testcleanup.Add(t, b.Server.Close)
	return b
}

func (b *TradeBroker) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == ciphertoken.IntrospectPath {
		b.introspect(w, r)
		return
	}
	b.trade(w, r)
}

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

func (b *TradeBroker) Presented() []ciphertoken.Introspection {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.presented)
}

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
		ValidFor: new(int64(oauthwire.MaxValidFor / time.Second)),
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
}

func (b *TradeBroker) Introspect(_ context.Context, token string) (ciphertoken.Introspection, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[token], nil
}
