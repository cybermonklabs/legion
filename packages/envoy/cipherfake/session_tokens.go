package cipherfake

import (
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (b *Broker) giveSessionToken(r *http.Request) (any, error) {
	asked, err := readBody[cipherwire.SessionTokenRequest](r, "SESSION_TOKEN_INVALID")
	if err != nil {
		return nil, err
	}
	if b.held[fold.Login(asked.Person)] {
		return nil, refuse(http.StatusForbidden, "MEMBERSHIP_HELD", "Dispatch holds this person until they sign in to Dispatch again")
	}
	if _, err := uuid.Parse(asked.AgentToken); err != nil || fold.Login(asked.Person) == "" || !native.ValidNativeSessionID(asked.Session) {
		return nil, refuse(http.StatusBadRequest, "SESSION_TOKEN_INVALID", "the request names no session, person, agent token or list of projects that a token can name")
	}
	now := time.Now()
	expires := now.Add(accessLifetime)
	if end := asked.AgentTokenExpiresAt; end != nil && end.Before(expires) {
		expires = *end
	}
	told := slices.ContainsFunc(b.losses, func(loss cipherwire.AccessLoss) bool { return loss.AgentToken == asked.AgentToken })
	if told || expires.Unix() <= now.Unix() {
		return nil, refuse(http.StatusForbidden, "AGENT_TOKEN_ENDED", "the agent token has ended")
	}
	thumbprint, ok := b.sessionProofKey(asked, now)
	if !ok {
		return nil, refuse(http.StatusBadRequest, "SESSION_PROOF_INVALID", "the DPoP proof is not for this request, this session and this agent token, or is too old, or was used before; sign a new one")
	}
	answer := b.grant(Token{
		Session: asked.Session, Person: fold.Login(asked.Person), ProjectScope: cipheroauth.ProjectScopePerson,
		Projects: slices.Sorted(slices.Values(asked.Projects)), Thumbprint: thumbprint, ExpiresAt: expires.Unix(),
	})
	delete(answer, "scope")
	answer["envoy_path"] = "native"
	return answer, nil
}

func (b *Broker) sessionProofKey(asked cipherwire.SessionTokenRequest, now time.Time) (string, bool) {
	at, err := url.Parse(asked.ProofURL)
	if err != nil || asked.ProofMethod != http.MethodPost || at.Path != "/api/v2/agents/"+asked.Session+"/envoy-tokens" {
		return "", false
	}
	var claims struct {
		ID        string `json:"jti"`
		Method    string `json:"htm"`
		URL       string `json:"htu"`
		IssuedAt  int64  `json:"iat"`
		TokenHash string `json:"ath"`
	}
	thumbprint, err := ReadSigned(asked.Proof, "dpop+jwt", &claims)
	if err != nil || claims.ID == "" || claims.Method != asked.ProofMethod || claims.URL != asked.ProofURL ||
		claims.TokenHash == "" || claims.TokenHash != asked.AgentTokenHash || now.Sub(time.Unix(claims.IssuedAt, 0)).Abs() > proofSkew {
		return "", false
	}
	return thumbprint, b.firstUse(claims.ID, now)
}
