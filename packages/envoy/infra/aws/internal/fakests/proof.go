package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func (s *server) proof(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/proof/availability" {
		var input struct {
			DiscoveryDown bool `json:"discoveryDown"`
			JWKSDown      bool `json:"jwksDown"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.discoveryDown, s.jwksDown = input.DiscoveryDown, input.JWKSDown
		s.mu.Unlock()
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	if r.URL.Path != "/proof/token" {
		http.NotFound(w, r)
		return
	}
	var input struct {
		Subject      string `json:"subject"`
		Principal    any    `json:"principal"`
		Audience     string `json:"audience"`
		Issuer       string `json:"issuer"`
		Expired      bool   `json:"expired"`
		BadSignature bool   `json:"badSignature"`
		UnknownKey   bool   `json:"unknownKey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if input.Subject == "" || input.Audience == "" {
		http.Error(w, "subject and audience are required", http.StatusBadRequest)
		return
	}
	issuer := input.Issuer
	if issuer == "" {
		issuer = s.issuer
	}
	now := time.Now()
	issued, expires := now.Add(-time.Second), now.Add(time.Minute)
	if input.Expired {
		issued, expires = now.Add(-2*time.Hour), now.Add(-time.Hour)
	}
	claims := map[string]any{"iss": issuer, "sub": input.Subject, "aud": input.Audience, "iat": issued.Unix(), "exp": expires.Unix(), "jti": randomID()}
	if input.Principal != nil {
		claims["https://sts.amazonaws.com/"] = map[string]any{"principal_id": input.Principal}
	}
	signer := s.signers["RS256"]
	if input.UnknownKey {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		signer, err = jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "required-unavailable-key"}},
			(&jose.SignerOptions{}).WithType("JWT"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if input.BadSignature {
		parts := strings.Split(token, ".")
		if parts[2][0] == 'A' {
			parts[2] = "B" + parts[2][1:]
		} else {
			parts[2] = "A" + parts[2][1:]
		}
		token = strings.Join(parts, ".")
	}
	writeJSON(w, map[string]string{"token": token})
}
