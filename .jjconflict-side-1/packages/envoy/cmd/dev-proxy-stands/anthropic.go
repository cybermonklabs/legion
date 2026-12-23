// packages/envoy/cmd/dev-proxy-stands/anthropic.go
//
// The stand-ins an anthropic-federation secret is minted at, which the anthropic kind's check
// (scripts/airlock-check.sh k47) reads back: IAM Service Account Credentials' generateIdToken,
// where the broker reads the Google identity token of the account BROKER_SERVICE_ACCOUNT_SECRETS
// binds to the secret (BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL); Anthropic's token exchange,
// POST /v1/oauth/token, where it trades that token for an sk-ant-oat01- token
// (BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL); and the metadata server's access-token path, which
// the broker spends at generateIdToken as a pod spends its own. The Admin API the minted token is
// spent at is the anthropic stand, a recording service like S whose certificate names
// api.anthropic.com, so it is no code of this file's.
//
// The broker's minter reaches the two plain stands with a client that trusts the host's own roots
// alone (secrets.AnthropicFederation, ciphertoken.GoogleAccount), which is why both are served
// over http, as the GitHub and Google minter stands are.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const (
	iamAccountPrefix  = "/v1/projects/-/serviceAccounts/"
	iamAccountSuffix  = ":generateIdToken"
	metadataTokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"
	anthropicExchange = "/v1/oauth/token"
)

const (
	anthropicJWTBearer   = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	anthropicTokenPrefix = "sk-ant-oat01-"
)

const defaultAnthropicLifetime = 3600

func randomText(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func metadataAccessAnswer(access string) proxyrulestest.Answer {
	return func(w http.ResponseWriter, _ *http.Request, seen proxyrulestest.Request) bool {
		if seen.Path != metadataTokenPath {
			return false
		}
		w.Header().Set("Metadata-Flavor", "Google")
		if seen.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "Missing Metadata-Flavor:Google header.", http.StatusForbidden)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "expires_in": 3600, "token_type": "Bearer"})
		return true
	}
}

type identityToken struct {
	Account  string `json:"account"`
	Audience string `json:"audience"`
	Token    string `json:"token"`
}

type iamStand struct {
	access string

	mu     sync.Mutex
	minted []identityToken
}

// Answer is generateIdToken's answer, and false for every other request.
func (s *iamStand) Answer(w http.ResponseWriter, _ *http.Request, seen proxyrulestest.Request) bool {
	rest, ok := strings.CutPrefix(seen.Path, iamAccountPrefix)
	if !ok {
		return false
	}
	account, ok := strings.CutSuffix(rest, iamAccountSuffix)
	if !ok || account == "" || strings.Contains(account, "/") {
		return false
	}
	if seen.Method != http.MethodPost {
		googleError(w, http.StatusMethodNotAllowed, "generateIdToken takes POST, not "+seen.Method)
		return true
	}
	if seen.Header.Get("Authorization") != "Bearer "+s.access {
		googleError(w, http.StatusUnauthorized, "Request had invalid authentication credentials: the bearer is not this machine's access token")
		return true
	}
	var body struct {
		Audience     string `json:"audience"`
		IncludeEmail bool   `json:"includeEmail"`
	}
	if err := json.Unmarshal([]byte(seen.Body), &body); err != nil || body.Audience == "" {
		googleError(w, http.StatusBadRequest, "the body names no audience")
		return true
	}
	token := identityJWT(account, body.Audience)
	s.mu.Lock()
	s.minted = append(s.minted, identityToken{Account: account, Audience: body.Audience, Token: token})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	return true
}

// Minted is every identity token this stand answered, in order, as a copy.
func (s *iamStand) Minted() []identityToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.minted)
}

func (s *iamStand) issued(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.minted, func(t identityToken) bool { return t.Token == token })
}

func identityJWT(account, audience string) string {
	now := time.Now().Unix()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss": "https://accounts.google.com", "aud": audience, "azp": account, "email": account,
		"email_verified": true, "iat": now, "exp": now + 3600,
	})
	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims) + "." + randomText(32)
}

func googleError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "message": message, "status": http.StatusText(status)}})
}

type anthropicToken struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	ServiceAccountID string `json:"service_account_id"`
}

type anthropicExchangeStand struct {
	iam *iamStand

	mu        sync.Mutex
	expiresIn int64
	minted    []anthropicToken
}

type anthropicExchangeBody struct {
	GrantType        string `json:"grant_type"`
	Assertion        string `json:"assertion"`
	FederationRuleID string `json:"federation_rule_id"`
	OrganizationID   string `json:"organization_id"`
	ServiceAccountID string `json:"service_account_id"`
	WorkspaceID      string `json:"workspace_id"`
}

// Answer is the exchange's answer, and false for every other request.
func (a *anthropicExchangeStand) Answer(w http.ResponseWriter, _ *http.Request, seen proxyrulestest.Request) bool {
	if seen.Path != anthropicExchange {
		return false
	}
	if seen.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "the token exchange takes POST, not "+seen.Method)
		return true
	}
	var body anthropicExchangeBody
	if err := json.Unmarshal([]byte(seen.Body), &body); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body is no JSON object")
		return true
	}
	switch {
	case body.GrantType != anthropicJWTBearer:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "the grant type is not "+anthropicJWTBearer)
		return true
	case body.Assertion == "" || body.FederationRuleID == "" || body.OrganizationID == "" || body.ServiceAccountID == "":
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body names no assertion, federation_rule_id, organization_id or service_account_id")
		return true
	case !a.iam.issued(body.Assertion):
		oauthError(w, http.StatusUnauthorized, "invalid_grant", "the assertion is no identity token the stand-in IAM minted")
		return true
	}
	a.mu.Lock()
	token := anthropicToken{AccessToken: anthropicTokenPrefix + randomText(48), ExpiresIn: a.expiresIn, ServiceAccountID: body.ServiceAccountID}
	a.minted = append(a.minted, token)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token.AccessToken, "expires_in": token.ExpiresIn, "token_type": "bearer"})
	return true
}

// Answers sets the expires_in every later exchange answers.
func (a *anthropicExchangeStand) Answers(expiresIn int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expiresIn = expiresIn
}

// Minted is every token this stand answered, in order, as a copy.
func (a *anthropicExchangeStand) Minted() []anthropicToken {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.minted)
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
}

type anthropicAnswerRequest struct {
	ExpiresIn int64 `json:"expires_in"`
}

func anthropicAnswerOf(body anthropicAnswerRequest) (int64, error) {
	if body.ExpiresIn <= 0 {
		return 0, errors.New(`the answer names no expires_in above zero: {"expires_in": <seconds>}`)
	}
	return body.ExpiresIn, nil
}

func tokensRoute[T any](minted func() []T) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		list := minted()
		if list == nil {
			list = []T{}
		}
		w.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(list); err != nil {
			http.Error(w, fmt.Sprintf("encode the list: %v", err), http.StatusInternalServerError)
		}
	}
}
