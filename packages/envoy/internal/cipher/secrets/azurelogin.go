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

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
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

func (m AzureLogin) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	identity, err := m.identity(req)
	if err != nil {
		return Minted{}, err
	}
	if !m.releasesProjectedToken(req) {
		return m.mintServiceAccountToken(ctx, req, identity)
	}
	token, err := projectedToken(cmp.Or(m.TokenFile, DefaultAzureTokenFile), "Azure")
	if err != nil {
		return Minted{}, err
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

func projectedToken(file, who string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("%w: read %s projected token file", ErrMintUpstream, who)
	}
	token := strings.TrimSpace(string(data))
	if !oidc.LooksLikeJWT(token) {
		return "", fmt.Errorf("%w: %s projected token is not a JWT", ErrMintUpstream, who)
	}
	return token, nil
}

// Metadata is the tenant and client ids Mint would release for req, read from the stored value
// alone (ParseValue), with every refusal Mint makes before it reads the projected token file or
// asks the cluster for anything (identity). It reads no file and makes no call: the ids are what
// the release's document names beside the federated token, and the airlock's proxy has the token
// minted when it first carries a call.
func (m AzureLogin) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	identity, err := m.identity(req)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Azure: identity}, nil
}

// releasesProjectedToken reports whether req's release takes the projected token's path: the
// stored secret it reads is the one SecretName names.
func (m AzureLogin) releasesProjectedToken(req MintRequest) bool {
	return m.SecretName != "" && req.Source == m.SecretName
}

// identity is req's stored Entra identity, with every refusal Mint makes before it reads the
// projected token file or asks the cluster for anything: the secret SecretName names, and each
// profile of it, is refused at any tier but human; every other secret is refused under a stored
// name Kubernetes takes for no ServiceAccount, while BROKER_AZURE_ISSUER names no issuer, and on a
// broker that reaches no Kubernetes API; and a stored value that does not decode is refused as
// the stored value.
func (m AzureLogin) identity(req MintRequest) (AzureLoginValue, error) {
	if m.releasesProjectedToken(req) {
		if !req.HumanTier {
			return AzureLoginValue{}, fmt.Errorf("%w: Azure login requires the configured human-tier secret", ErrMintRefused)
		}
	} else {
		name := req.Source
		if !validServiceAccountName(name) {
			return AzureLoginValue{}, fmt.Errorf("%w: secret %s: an azure-login secret mints as the Kubernetes ServiceAccount of its stored name, and %q is no ServiceAccount name: lowercase letters, digits, '-' and '.', at most %d characters",
				ErrMintRefused, req.named(), name, serviceAccountNameLimit)
		}
		if m.Issuer == "" {
			return AzureLoginValue{}, fmt.Errorf("%w: secret %s: Azure login mints a ServiceAccount's token only while BROKER_AZURE_ISSUER names the cluster's issuer", ErrMintRefused, req.named())
		}
		if m.Kubernetes == nil {
			return AzureLoginValue{}, fmt.Errorf("%w: secret %s: this broker reaches no Kubernetes API to mint an Azure login's token", ErrMintRefused, req.named())
		}
	}
	parsed, err := ParseValue(typeAzureLogin, req.Value)
	if err != nil {
		return AzureLoginValue{}, err
	}
	return parsed.AzureLogin, nil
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

// mintServiceAccountToken is Mint's path for every secret but the one SecretName names, for req
// and the identity Mint read for it once identity's refusals passed.
func (m AzureLogin) mintServiceAccountToken(ctx context.Context, req MintRequest, identity AzureLoginValue) (Minted, error) {
	name := req.Source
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
	encoded, err := (AzureLoginRelease{
		TenantID: identity.TenantID, ClientID: identity.ClientID,
		FederatedToken: token, ExpiresAt: expires,
	}).Encode()
	if err != nil {
		return Minted{}, fmt.Errorf("%w: the TokenRequest token's expiry cannot be encoded", ErrMintUpstream)
	}
	return Minted{Value: encoded, Expires: expires}, nil
}
