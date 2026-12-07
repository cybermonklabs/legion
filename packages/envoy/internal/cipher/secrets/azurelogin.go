package secrets

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
)

// DefaultAzureTokenFile is the broker pod's projected ServiceAccount token for Azure federation.
const DefaultAzureTokenFile = "/var/run/secrets/azure/tokens/azure-identity-token"

// AzureLogin releases the broker's projected token with the identity in an azure-login secret.
// TokenFile names the projected volume, read anew on each release so Kubernetes rotation is used.
// Now lets tests replace the clock. Entra verifies the token when the caller exchanges it;
// the broker trusts its own mounted file and reads the JWT claims only to refuse an expired token.
type AzureLogin struct {
	TokenFile string
	// SecretName is the only stored secret allowed to release this token, compared with
	// MintRequest.Source, so a profile of it releases the token too, whatever its own name, and a
	// profile of another secret never does. Empty disables every release.
	SecretName string
	Now        func() time.Time
}

// AzureLoginRelease is the JSON sign-in document, also rendered with an empty token for metadata.
type AzureLoginRelease struct {
	TenantID       string    `json:"tenant_id"`
	ClientID       string    `json:"client_id"`
	FederatedToken string    `json:"federated_token"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// Encode writes the public federated sign-in document, including its token and expiry fields.
func (r AzureLoginRelease) Encode() (string, error) {
	encoded, err := json.Marshal(r)
	return string(encoded), err
}

// Mint returns a JSON document for an Azure federated sign-in only for the configured human-tier
// secret or a human-tier profile of it, and the projected token's own expiry with it; a disabled
// or mismatched release is refused. A malformed identity is a stored-value failure; an unreadable,
// malformed or expired projected token is an upstream failure for the broker's operator. Errors
// never quote stored fields, token bytes or file paths.
func (m AzureLogin) Mint(_ context.Context, req MintRequest) (Minted, error) {
	identity, err := m.identity(req)
	if err != nil {
		return Minted{}, err
	}
	data, err := os.ReadFile(cmp.Or(m.TokenFile, DefaultAzureTokenFile))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: read Azure projected token file", ErrMintUpstream)
	}
	token := strings.TrimSpace(string(data))
	if !oidc.LooksLikeJWT(token) {
		return Minted{}, fmt.Errorf("%w: Azure projected token is not a JWT", ErrMintUpstream)
	}
	payload, err := base64.RawURLEncoding.DecodeString(token[strings.IndexByte(token, '.')+1 : strings.LastIndexByte(token, '.')])
	if err != nil {
		return Minted{}, fmt.Errorf("%w: Azure projected token payload is not base64url", ErrMintUpstream)
	}
	var claims struct {
		Expiry int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Expiry <= 0 {
		return Minted{}, fmt.Errorf("%w: Azure projected token must carry an exp claim in seconds", ErrMintUpstream)
	}
	expires := time.Unix(claims.Expiry, 0).UTC()
	now := m.Now
	if now == nil {
		now = time.Now
	}
	if !now().Before(expires) {
		return Minted{}, fmt.Errorf("%w: Azure projected token has expired", ErrMintUpstream)
	}
	encoded, err := (AzureLoginRelease{
		TenantID: identity.TenantID, ClientID: identity.ClientID,
		FederatedToken: token, ExpiresAt: expires,
	}).Encode()
	if err != nil {
		return Minted{}, fmt.Errorf("%w: Azure projected token expiry cannot be encoded", ErrMintUpstream)
	}
	return Minted{Value: encoded, Expires: expires}, nil
}

// Metadata is the tenant and client ids Mint would release for req, read from the stored value
// alone (ParseValue), with every refusal Mint makes before it reads the projected token file: the
// configured human-tier secret, and an identity the decoder reads. It reads no file: the ids are
// what the release's document names beside the federated token, and the airlock's proxy reads
// the token itself when it first carries a call.
func (m AzureLogin) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	identity, err := m.identity(req)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Azure: identity}, nil
}

// identity is req's stored Entra identity, refused for any secret but the configured human-tier
// one or a human-tier profile of it, and refused as the stored value where it does not decode.
func (m AzureLogin) identity(req MintRequest) (AzureLoginValue, error) {
	if m.SecretName == "" || req.Source != m.SecretName || !req.HumanTier {
		return AzureLoginValue{}, fmt.Errorf("%w: Azure login requires the configured human-tier secret", ErrMintRefused)
	}
	parsed, err := ParseValue(typeAzureLogin, req.Value)
	if err != nil {
		return AzureLoginValue{}, err
	}
	return parsed.AzureLogin, nil
}
