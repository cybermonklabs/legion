package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/redirects"
)

// PersonTokenSeconds is the life of every token the kubernetes-person minter asks a cluster for:
// ten minutes, the shortest the TokenRequest API takes. Every mint asks for it, and asks for no
// audience, so the token is of the API server's own.
const PersonTokenSeconds = 600

// personAccountPrefix opens the name of each person's ServiceAccount, person-<the local part of
// the person's address>.
const personAccountPrefix = "person-"

// personTokenScopes are the scopes of the minter account's Google token: cloud-platform, which
// GKE's API server takes, and userinfo.email, which puts the account's address in the token, so
// GKE names the caller by that address (the user its RBAC binds) rather than by the account's
// unique id.
var personTokenScopes = []string{GoogleCloudPlatformScope, "https://www.googleapis.com/auth/userinfo.email"}

// personGoogleTokenMargin is how long before the minter account's Google token ends the minter
// asks IAM for the next one, so no TokenRequest is sent with a token about to end.
const personGoogleTokenMargin = 5 * time.Minute

// PersonTokenCluster is the cluster one kubernetes-person secret mints on, as the deployment binds
// it (BROKER_PERSON_TOKEN_SECRETS): the name BROKER_K8S_OIDC_ISSUER gives the cluster's issuer,
// which the secret's stored value names too and a pod session's token must be of, the host of the
// cluster's API, which takes the minter account's Google token, and the namespace that holds the
// person accounts.
type PersonTokenCluster struct {
	Issuer, Host, Namespace string
}

// KubernetesPerson mints a Kubernetes token of the session's own person, of a cluster whose
// namespace holds one ServiceAccount per person, person-<local part>: it asks the cluster's
// TokenRequest API for a PersonTokenSeconds token of that account, as the Google account
// Account, whose access token it mints with the broker's own credential.
//
// The session, never the secret or the request, chooses the account (MintRequest.Session):
//
//   - a person's own session that is no pod, such as their box's, acting for <local>@Domain, gets
//     a token of person-<local> in the cluster's namespace, bound to no object;
//   - a person's pod, acting for <local>@Domain, whose own token is of the cluster's issuer and of
//     person-<local> in that namespace, gets a token of that same account bound to the pod, by
//     the pod name and UID the broker verified, so it stops working with the pod;
//   - every other session is refused before any call: one that acts for nobody, a person of
//     another domain (whose local part another person's account may share), a pod of another
//     cluster, account or namespace, and a pod whose name or UID the broker never verified, which
//     gets no token bound to no object.
//
// Whoever may act as Account may mint any person's token the cluster's RBAC and admission let it,
// so the minter mints only for the person a session acts for now; the cluster's own rules hold
// each mint to person-* accounts in the namespace. The deployment binds each secret to its
// cluster (Clusters, keyed by the stored secret's name, MintRequest.Source), and a mint happens
// only where the stored value names the same cluster: the minter account's Google token goes to
// the binding's host and nowhere a stored value names.
//
// IAMCredentialsURL, HTTP and Now let tests replace IAM's endpoint, the client of both calls (nil
// is the minters' own, which trusts the system's roots, follows the environment's proxy and here
// follows no redirect) and the clock. The receiver is a pointer: the minter keeps the broker's
// own credential and the minter account's Google token, which it spends on every mint until
// personGoogleTokenMargin before it ends.
type KubernetesPerson struct {
	// Account is BROKER_PERSON_TOKEN_ACCOUNT: the user-managed Google service account the broker
	// mints as, which holds the cluster's connect permission and its RBAC's TokenRequest grant.
	Account string
	// Clusters is BROKER_PERSON_TOKEN_SECRETS, by stored secret name. Nil binds nothing, so every
	// mint is refused with ErrMintNotBound.
	Clusters map[string]PersonTokenCluster
	// Domain is BROKER_PERSON_DOMAIN: the one domain whose people hold an account.
	Domain            string
	IAMCredentialsURL string
	HTTP              *http.Client
	// Source is the broker's own Google credential, which must hold
	// iam.serviceAccounts.getAccessToken on Account. Nil means the application default
	// credentials, found at the first mint and kept (OwnGoogleCredential).
	Source oauth2.TokenSource
	// Retry is the policy each call of a mint is retried under, and the process-wide budget it
	// draws from; nil makes one attempt of each.
	Retry *Retry
	Now   func() time.Time

	own OwnGoogleCredential

	// mu holds google, the minter account's Google token, while a mint reads it or asks IAM for
	// the next one.
	mu     sync.Mutex
	google oauth2.Token
}

// personTokenClaims are the claims of a token the cluster answers that the minter holds it to: its
// subject and, for a bound token, the pod it is bound to.
type personTokenClaims struct {
	Subject    string `json:"sub"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// Mint returns the bare token of the session's own person account (KubernetesPerson's rules),
// with the expiry the cluster answered, so the airlock's proxy mints again five minutes before it
// ends. A stored value that is no kubernetes-person value is ErrMintStoredValue; a secret the
// deployment binds to no cluster or to another than its value names, and a deployment that names
// no minter account or person domain, ErrMintNotBound; a session the minter mints nothing for,
// and the cluster's 404 to a person whose account its namespace does not hold, ErrMintRefused,
// naming the account; a token the cluster answers of another account or pod, ErrMintUpstream.
// Each refusal before the calls makes none. No error holds a token or quotes an answer.
func (m *KubernetesPerson) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	const what = "mint a person's Kubernetes token"
	parsed, err := ParseValue(typeKubernetesPerson, req.Value)
	if err != nil {
		return Minted{}, err
	}
	cluster, bound := m.Clusters[req.Source]
	switch {
	case !bound:
		return Minted{}, fmt.Errorf("%w: secret %s: the deployment binds no cluster to %s (BROKER_PERSON_TOKEN_SECRETS)", ErrMintNotBound, req.named(), req.Source)
	case cluster.Issuer != parsed.KubernetesPerson.Cluster:
		return Minted{}, fmt.Errorf("%w: secret %s: the deployment binds %s to the cluster %s, which its stored value does not name", ErrMintNotBound, req.named(), req.Source, cluster.Issuer)
	case m.Account == "":
		return Minted{}, fmt.Errorf("%w: secret %s: the deployment names no Google account to mint a person's Kubernetes token as (BROKER_PERSON_TOKEN_ACCOUNT)", ErrMintNotBound, req.named())
	case m.Domain == "":
		return Minted{}, fmt.Errorf("%w: secret %s: the deployment names no domain whose people hold an account (BROKER_PERSON_DOMAIN)", ErrMintNotBound, req.named())
	}
	account, pod, err := m.personAccount(req, cluster)
	if err != nil {
		return Minted{}, err
	}
	mint := m.Retry.start(req.Type)
	google, err := m.googleToken(ctx, mint, what)
	if err != nil {
		return Minted{}, err
	}
	// Marshalling a struct of strings and an integer cannot fail, so its error is dropped.
	body, _ := json.Marshal(kubernetesTokenRequest{
		APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest",
		Spec: kubernetesTokenRequestSpec{ExpirationSeconds: PersonTokenSeconds, BoundObjectRef: pod},
	})
	api := &kubernetesConnection{base: "https://" + cluster.Host, token: google, client: redirects.Refused(cmp.Or(m.HTTP, ownClient))}
	payload, err := api.call(ctx, mint, http.MethodPost, "/api/v1/namespaces/"+cluster.Namespace+"/serviceaccounts/"+account+"/token", body, what, http.StatusCreated)
	var status *mintStatusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return Minted{}, fmt.Errorf("%w: secret %s: the namespace %s holds no ServiceAccount %s, so %s has no Kubernetes account there: %w", ErrMintRefused, req.named(), cluster.Namespace, account, req.Session.Person, err)
	}
	if err != nil {
		return Minted{}, err
	}
	var claims personTokenClaims
	token, expires, err := readTokenRequestAnswer(payload, m.now(), &claims)
	if err != nil {
		return Minted{}, err
	}
	switch subject := "system:serviceaccount:" + cluster.Namespace + ":" + account; {
	case claims.Subject != subject:
		return Minted{}, fmt.Errorf("%w: the token the cluster answered is not of %s, the account its TokenRequest named", ErrMintUpstream, subject)
	case pod != nil && claims.Kubernetes.Pod.UID != pod.UID:
		return Minted{}, fmt.Errorf("%w: the token the cluster answered is not bound to the pod its TokenRequest named", ErrMintUpstream)
	}
	return Minted{Value: token, Expires: expires}, nil
}

// personAccount is the account a release of req mints a token of, in cluster's namespace, and the
// pod that token is bound to, nil for a token bound to no object (KubernetesPerson's rules), or
// the refusal of a session the minter mints nothing for, ErrMintRefused, naming why.
func (m *KubernetesPerson) personAccount(req MintRequest, cluster PersonTokenCluster) (string, *kubernetesBoundObjectRef, error) {
	person := req.Session.Person
	if person == "" {
		return "", nil, fmt.Errorf("%w: secret %s: this session acts for no person, and the token is a person's own", ErrMintRefused, req.named())
	}
	local, domain, _ := strings.Cut(person, "@")
	if local == "" || domain != m.Domain {
		return "", nil, fmt.Errorf("%w: secret %s: %s is not of %s, the one domain whose people hold an account (BROKER_PERSON_DOMAIN)", ErrMintRefused, req.named(), person, m.Domain)
	}
	account := personAccountPrefix + local
	if !validServiceAccountName(account) {
		return "", nil, fmt.Errorf("%w: secret %s: %s's account would be %q, which is no ServiceAccount name", ErrMintRefused, req.named(), person, account)
	}
	pod := req.Session.Pod
	if pod == nil {
		return account, nil, nil
	}
	if pod.Issuer != cluster.Issuer {
		return "", nil, fmt.Errorf("%w: secret %s: this pod's token is of the issuer %q, and the secret mints for the pods of %s alone", ErrMintRefused, req.named(), pod.Issuer, cluster.Issuer)
	}
	if own := "system:serviceaccount:" + cluster.Namespace + ":" + account; pod.Subject != own {
		return "", nil, fmt.Errorf("%w: secret %s: this pod runs as %s, not as %s, and a pod session's token is of its own account, its person's", ErrMintRefused, req.named(), pod.Subject, own)
	}
	if pod.Name == "" || pod.UID == "" {
		return "", nil, fmt.Errorf("%w: secret %s: the broker holds no verified name and UID of this pod, and a pod session's token is bound to its pod: a token bound to no object is a person's box session's alone", ErrMintRefused, req.named())
	}
	return account, &kubernetesBoundObjectRef{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}, nil
}

// googleToken is the minter account's Google access token, the bearer of every TokenRequest: the
// one held, while more than personGoogleTokenMargin of it is left, and otherwise one asked of IAM
// with the broker's own credential under mint, the mint's share of its Retry, and held when IAM
// names its expiry. One mint asks IAM at a time; the others wait for its token.
func (m *KubernetesPerson) googleToken(ctx context.Context, mint *mintRetry, what string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.google.AccessToken != "" && m.now().Add(personGoogleTokenMargin).Before(m.google.Expiry) {
		return m.google.AccessToken, nil
	}
	source := m.Source
	if source == nil {
		var err error
		if source, err = m.own.Source(ctx); err != nil {
			return "", fmt.Errorf("%w: %w", ErrMintUpstream, err)
		}
	}
	// A token source's error can quote the credential it read, so only its class is reported.
	own, err := source.Token()
	if err != nil {
		return "", fmt.Errorf("%w: the broker's own Google credentials gave no token", ErrMintUpstream)
	}
	answer, err := generateAccessToken(ctx, mint, m.HTTP, m.IAMCredentialsURL, own, m.Account, personTokenScopes, what)
	if err != nil {
		return "", err
	}
	// A token whose end IAM does not name is spent on this mint alone, never held.
	if expiry, err := time.Parse(time.RFC3339, answer.ExpireTime); err == nil {
		m.google = oauth2.Token{AccessToken: answer.AccessToken, Expiry: expiry}
	}
	return answer.AccessToken, nil
}

// now is the minter's clock: Now where a test set one, and the wall clock otherwise.
func (m *KubernetesPerson) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}
	return m.Now()
}
