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

// DefaultAzureTokenFile is the broker pod's projected ServiceAccount token for Azure federation.
const DefaultAzureTokenFile = "/var/run/secrets/azure/tokens/azure-identity-token"

// AzureLogin releases a token Entra takes for a federated sign-in, with the identity in an
// azure-login secret, by one of two paths, which the stored secret the value was read from
// (MintRequest.Source) chooses.
//
// The secret SecretName names, and each profile of it, gets the broker's projected token, at
// human tier alone, and the cluster gets no call for it. TokenFile names the projected volume,
// read anew on each release so Kubernetes rotation is used. Entra verifies the token when the
// caller exchanges it; the broker trusts its own mounted file and reads the JWT claims only to
// refuse an expired token.
//
// Every other secret, and each profile of one, gets a token of its own Kubernetes ServiceAccount
// instead, at the tier its owner chose: the ServiceAccount in the namespace cipher-azure named as
// the stored secret, which the minter makes at the secret's first mint, asked of the cluster's
// TokenRequest API for Entra's exchange audience, api://AzureADTokenExchange, and an hour's life.
// Its subject, system:serviceaccount:cipher-azure:<secret name>, is that secret's alone, so the
// token signs in only to an Entra identity whose federated credential names that subject; the
// projected token is the broker's own subject, which any identity trusting it would take, so no
// other secret gets it. A stored name Kubernetes takes for no ServiceAccount is refused.
//
// Now lets tests replace the clock.
type AzureLogin struct {
	TokenFile string
	// SecretName is the only stored secret allowed to release the projected token, compared with
	// MintRequest.Source, so a profile of it releases the token too, whatever its own name, and a
	// profile of another secret never does. Empty releases the projected token to no secret.
	SecretName string
	// Issuer is the issuer the cluster signs its ServiceAccount tokens as (BROKER_AZURE_ISSUER),
	// held exactly against the iss claim of each token the TokenRequest API answers, so a token
	// that is not this cluster's is never released. Empty refuses every TokenRequest mint.
	Issuer string
	// Kubernetes is the cluster the TokenRequest mints are made in, reached as the broker's pod
	// reaches it; nil refuses every TokenRequest mint.
	Kubernetes *KubernetesAPI
	// Retry is the policy the cluster's calls are retried under, and the process-wide budget they
	// draw from, as GoogleServiceAccount's is; nil makes one attempt of each.
	Retry *Retry
	Now   func() time.Time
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
	if !m.now().Before(expires) {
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

// The TokenRequest path's fixed terms: the namespace every azure-login secret's ServiceAccount
// is made in, and the path of its ServiceAccounts on the cluster's API; the audience of Entra's
// federated sign-in, which an Entra identity's federated credential names; and the life each
// token is asked for, an hour, as the projected token's.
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

// kubernetesTokenRequestSpec is a TokenRequest's spec: the audiences, none for the API server's
// own, the life asked for, and the object the token is bound to, none for a token bound to no
// object.
type kubernetesTokenRequestSpec struct {
	Audiences         []string                  `json:"audiences,omitempty"`
	ExpirationSeconds int64                     `json:"expirationSeconds"`
	BoundObjectRef    *kubernetesBoundObjectRef `json:"boundObjectRef,omitempty"`
}

// kubernetesBoundObjectRef is the object a TokenRequest binds its token to. The API server checks
// that the object exists and holds the UID named and, for a pod, that the pod runs as the
// ServiceAccount the token is of; the token stops working once the object is deleted.
type kubernetesBoundObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

// azureTokenRequestBody is every TokenRequest's body: Entra's exchange audience and an hour,
// the same for each mint, so it is marshalled once. Marshalling a struct of strings and an
// integer cannot fail, so its error is dropped.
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
	var issued struct {
		Issuer string `json:"iss"`
	}
	token, expires, err := readTokenRequestAnswer(payload, m.now(), &issued)
	if err != nil {
		return Minted{}, err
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

// now is the minter's clock: Now where a test set one, and the wall clock otherwise.
func (m AzureLogin) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}
	return m.Now()
}

// readTokenRequestAnswer reads the TokenRequest API's answer payload: its token, which must be a
// JWT, its expiry, an RFC 3339 expirationTimestamp in UTC still after now, and the token's claims,
// decoded into claims. Every refusal wraps ErrMintUpstream and quotes nothing of the answer: the
// cluster minted no usable token. The azure-login and kubernetes-person minters each read the
// claims they hold the token to.
func readTokenRequestAnswer(payload []byte, now time.Time, claims any) (string, time.Time, error) {
	var answer kubernetesTokenAnswer
	if json.Unmarshal(payload, &answer) != nil {
		return "", time.Time{}, fmt.Errorf("%w: decode the Kubernetes TokenRequest answer: not a JSON object of its fields", ErrMintUpstream)
	}
	token := answer.Status.Token
	if token == "" {
		return "", time.Time{}, fmt.Errorf("%w: Kubernetes answered the TokenRequest with no token", ErrMintUpstream)
	}
	if !oidc.LooksLikeJWT(token) {
		return "", time.Time{}, fmt.Errorf("%w: the token Kubernetes answered is not a JWT", ErrMintUpstream)
	}
	expires, err := time.Parse(time.RFC3339, answer.Status.ExpirationTimestamp)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: Kubernetes answered the TokenRequest with no RFC 3339 expirationTimestamp", ErrMintUpstream)
	}
	expires = expires.UTC()
	if !now.Before(expires) {
		return "", time.Time{}, fmt.Errorf("%w: the token Kubernetes answered has expired", ErrMintUpstream)
	}
	payload, err = base64.RawURLEncoding.DecodeString(token[strings.IndexByte(token, '.')+1 : strings.LastIndexByte(token, '.')])
	if err != nil || json.Unmarshal(payload, claims) != nil {
		return "", time.Time{}, fmt.Errorf("%w: the token Kubernetes answered has no payload of JSON claims", ErrMintUpstream)
	}
	return token, expires, nil
}
