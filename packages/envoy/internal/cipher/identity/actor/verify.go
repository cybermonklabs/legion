// Package actor verifies Substrate identities for the dedicated Cipher bootstrap listener.
package actor

import (
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/oidc"
)

// Verifier trusts only the issuer and public signing keys pinned at startup. It performs no discovery.
type Verifier struct {
	issuer   *oidc.Verifier
	audience string
}

type publicKeys map[string]jose.JSONWebKey

func (keys publicKeys) Key(_ context.Context, kid, alg string) (crypto.PublicKey, error) {
	key, ok := keys[kid]
	if !ok || key.Algorithm != alg {
		return nil, oidc.ErrSignature
	}
	return key.Key, nil
}

// NewVerifier loads a non-empty JSON Web Key Set of public signing keys with unique IDs.
func NewVerifier(issuer, audience string, jwks []byte) (*Verifier, error) {
	if issuer == "" || audience == "" {
		return nil, errors.New("actor bootstrap requires an issuer and audience")
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(jwks, &set); err != nil || len(set.Keys) == 0 {
		return nil, errors.New("actor bootstrap requires a public signing key set")
	}
	keys := make(publicKeys, len(set.Keys))
	for _, key := range set.Keys {
		if !key.Valid() || !key.IsPublic() || key.KeyID == "" || (key.Use != "" && key.Use != "sig") ||
			(key.Algorithm != string(jose.RS256) && key.Algorithm != string(jose.ES256)) {
			return nil, errors.New("actor bootstrap key set contains an invalid signing key")
		}
		if _, exists := keys[key.KeyID]; exists {
			return nil, errors.New("actor bootstrap key set repeats a signing key ID")
		}
		keys[key.KeyID] = key
	}
	return &Verifier{issuer: oidc.NewWithKeys(issuer, audience, keys), audience: audience}, nil
}

// Verify returns the immutable actor UID from the verified assertion, never from the subject name.
func (v *Verifier) Verify(ctx context.Context, raw string) (string, error) {
	if raw == "" || len(raw) > 16<<10 || strings.Count(raw, ".") != 2 {
		return "", oidc.ErrMalformed
	}
	var registered jwt.Claims
	var private struct {
		Actor struct {
			UID string `json:"actorUID"`
		} `json:"actor.ate.dev"`
	}
	claims, err := v.issuer.VerifyClaims(ctx, raw, &registered, &private)
	if err != nil {
		return "", err
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != v.audience {
		return "", oidc.ErrAudience
	}
	space, name, ok := strings.Cut(strings.TrimPrefix(claims.Subject, "actor/"), "/")
	if !strings.HasPrefix(claims.Subject, "actor/") || !ok || space == "" || name == "" || strings.Contains(name, "/") ||
		private.Actor.UID == "" || strings.TrimSpace(private.Actor.UID) != private.Actor.UID || registered.Expiry == nil || registered.NotBefore == nil {
		return "", oidc.ErrMalformed
	}
	if err := registered.ValidateWithLeeway(jwt.Expected{Time: time.Now()}, 0); err != nil {
		return "", oidc.ErrNotYetValid
	}
	return private.Actor.UID, nil
}
