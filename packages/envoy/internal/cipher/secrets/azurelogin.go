package secrets

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
)

const DefaultAzureTokenFile = "/var/run/secrets/azure/tokens/azure-identity-token"

type AzureLogin struct {
	TokenFile  string
	SecretName string
	Issuer     string
	Kubernetes *KubernetesAPI
	Retry      *Retry
	Now        func() time.Time
}

type azureLoginRelease struct {
	TenantID       string    `json:"tenant_id"`
	ClientID       string    `json:"client_id"`
	FederatedToken string    `json:"federated_token"`
	ExpiresAt      time.Time `json:"expires_at"`
}

func (m AzureLogin) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	if m.SecretName == "" || req.Source != m.SecretName {
		return m.mintServiceAccountToken(ctx, req)
	}
	if !req.HumanTier {
		return Minted{}, fmt.Errorf("%w: Azure login requires the configured human-tier secret", ErrMintRefused)
	}
	parsed, err := ParseValue(typeAzureLogin, req.Value)
	if err != nil {
		return Minted{}, err
	}
	identity := parsed.AzureLogin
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
	encoded, err := json.Marshal(azureLoginRelease{
		TenantID: identity.TenantID, ClientID: identity.ClientID,
		FederatedToken: token, ExpiresAt: expires,
	})
	if err != nil {
		return Minted{}, fmt.Errorf("%w: Azure projected token expiry cannot be encoded", ErrMintUpstream)
	}
	return Minted{Value: string(encoded), Expires: expires}, nil
}

const (
	azureNamespace       = "cipher-azure"
	azureServiceAccounts = "/api/v1/namespaces/" + azureNamespace + "/serviceaccounts"
	azureTokenAudience   = "api://AzureADTokenExchange"
	azureTokenSeconds    = 3600
)

type kubernetesObjectMeta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type kubernetesServiceAccount struct {
	APIVersion string               `json:"apiVersion"`
	Kind       string               `json:"kind"`
	Metadata   kubernetesObjectMeta `json:"metadata"`
}

type kubernetesTokenRequest struct {
	APIVersion string                     `json:"apiVersion"`
	Kind       string                     `json:"kind"`
	Spec       kubernetesTokenRequestSpec `json:"spec"`
}

type kubernetesTokenRequestSpec struct {
	Audiences         []string `json:"audiences"`
	ExpirationSeconds int64    `json:"expirationSeconds"`
}

var azureTokenRequestBody, _ = json.Marshal(kubernetesTokenRequest{
	APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest",
	Spec: kubernetesTokenRequestSpec{Audiences: []string{azureTokenAudience}, ExpirationSeconds: azureTokenSeconds},
})

// kubernetesTokenAnswer is the part of the TokenRequest API's answer the minter reads: the token
// and its expiry, RFC 3339, as Kubernetes writes a timestamp.
type kubernetesTokenAnswer struct {
	Status struct {
		Token               string `json:"token"`
		ExpirationTimestamp string `json:"expirationTimestamp"`
	} `json:"status"`
}

func (m AzureLogin) mintServiceAccountToken(ctx context.Context, req MintRequest) (Minted, error) {
	name := req.Source
	if !validServiceAccountName(name) {
		return Minted{}, fmt.Errorf("%w: secret %s: an azure-login secret mints as the Kubernetes ServiceAccount of its stored name, and %q is no ServiceAccount name: lowercase letters, digits, '-' and '.', at most %d characters",
			ErrMintRefused, req.named(), name, serviceAccountNameLimit)
	}
	if m.Issuer == "" {
		return Minted{}, fmt.Errorf("%w: secret %s: Azure login mints a ServiceAccount's token only while BROKER_AZURE_ISSUER names the cluster's issuer", ErrMintRefused, req.named())
	}
	if m.Kubernetes == nil {
		return Minted{}, fmt.Errorf("%w: secret %s: this broker reaches no Kubernetes API to mint an Azure login's token", ErrMintRefused, req.named())
	}
	parsed, err := ParseValue(typeAzureLogin, req.Value)
	if err != nil {
		return Minted{}, err
	}
	identity := parsed.AzureLogin
	cluster, err := m.Kubernetes.connect()
	if err != nil {
		return Minted{}, err
	}
	defer cluster.close()
	mint := m.Retry.start(req.Type)
	account := azureServiceAccounts + "/" + name
	_, err = cluster.call(ctx, mint, http.MethodGet, account, nil, "get the Azure login's ServiceAccount", http.StatusOK)
	var status *mintStatusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		created, _ := json.Marshal(kubernetesServiceAccount{
			APIVersion: "v1", Kind: "ServiceAccount",
			Metadata: kubernetesObjectMeta{Name: name, Namespace: azureNamespace},
		})
		_, err = cluster.call(ctx, mint, http.MethodPost, azureServiceAccounts, created, "create the Azure login's ServiceAccount", http.StatusCreated)
		if errors.As(err, &status) && status.code == http.StatusConflict {
			err = nil
		}
	}
	if err != nil {
		return Minted{}, err
	}
	payload, err := cluster.call(ctx, mint, http.MethodPost, account+"/token", azureTokenRequestBody, "create the Azure login's ServiceAccount token", http.StatusCreated)
	if err != nil {
		return Minted{}, err
	}
	var answer kubernetesTokenAnswer
	if json.Unmarshal(payload, &answer) != nil {
		return Minted{}, fmt.Errorf("%w: decode the Kubernetes TokenRequest answer: not a JSON object of its fields", ErrMintUpstream)
	}
	token := answer.Status.Token
	if token == "" {
		return Minted{}, fmt.Errorf("%w: Kubernetes answered the TokenRequest with no token", ErrMintUpstream)
	}
	if !oidc.LooksLikeJWT(token) {
		return Minted{}, fmt.Errorf("%w: the token Kubernetes answered is not a JWT", ErrMintUpstream)
	}
	expires, err := time.Parse(time.RFC3339, answer.Status.ExpirationTimestamp)
	if err != nil {
		return Minted{}, fmt.Errorf("%w: Kubernetes answered the TokenRequest with no RFC 3339 expirationTimestamp", ErrMintUpstream)
	}
	expires = expires.UTC()
	now := m.Now
	if now == nil {
		now = time.Now
	}
	if !now().Before(expires) {
		return Minted{}, fmt.Errorf("%w: the token Kubernetes answered has expired", ErrMintUpstream)
	}
	claims, err := base64.RawURLEncoding.DecodeString(token[strings.IndexByte(token, '.')+1 : strings.LastIndexByte(token, '.')])
	var issued struct {
		Issuer string `json:"iss"`
	}
	if err != nil || json.Unmarshal(claims, &issued) != nil {
		return Minted{}, fmt.Errorf("%w: the token Kubernetes answered has no payload of JSON claims", ErrMintUpstream)
	}
	if issued.Issuer != m.Issuer {
		return Minted{}, fmt.Errorf("%w: the token Kubernetes answered is not of the issuer BROKER_AZURE_ISSUER names", ErrMintUpstream)
	}
	encoded, err := json.Marshal(azureLoginRelease{
		TenantID: identity.TenantID, ClientID: identity.ClientID,
		FederatedToken: token, ExpiresAt: expires,
	})
	if err != nil {
		return Minted{}, fmt.Errorf("%w: the TokenRequest token's expiry cannot be encoded", ErrMintUpstream)
	}
	return Minted{Value: string(encoded), Expires: expires}, nil
}
