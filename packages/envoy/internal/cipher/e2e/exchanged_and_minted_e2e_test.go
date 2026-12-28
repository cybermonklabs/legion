package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	placeholders "github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The hosts beside GitHub's that one stand-in service of a rig answers (policyRig.other): the authority an
// Azure sign-in's token is exchanged at, the service that token is spent at, and the host of a capability.
const (
	azureAuthorityHost = "login.example.com"
	azureAPIHost       = "management.example.com"
	capabilityHost     = "capability.example.com"
	otherAddress       = "93.184.216.39"
)

// The Azure sign-in of a rig built with policyRigOptions.azure: a stored secret of the ids that
// policytest.TypeValue writes, behind a kind that exchanges its federated token.
const (
	azureKey       = "ADA_AZURE_SIGN_IN"
	azureKind      = `{"name": "azure", "hosts": ["` + azureAuthorityHost + `", "` + azureAPIHost + `"], "headers": ["Authorization"], "ways": ["exchange"]}`
	azureTokenPath = "/tenant/oauth2/v2.0/token"
	azureClientID  = "client"
	azureScope     = "https://" + azureAPIHost + "/.default"
	azureFederated = "the.real.federated-token"
	azureRead      = "/subscriptions"
)

func azureSecret() memory.Secret {
	return policytest.Proxied(policytest.TypeSecret(azureKey, policyOwner, policy.TierAgent, policy.TypeAzureLogin,
		policytest.TypeValue(policy.TypeAzureLogin)), "azure")
}

// newAzureStand is an authority that takes the federated token azureMinter mints and no other, and answers each
// of its first three exchanges a token of its own, good for lifetime, or for Microsoft's own where that is zero.
func newAzureStand(lifetime time.Duration) *proxyrulestest.MicrosoftStand {
	return proxyrulestest.NewMicrosoftStand(proxyrulestest.MicrosoftOptions{
		Tokens: []string{"azure-access-token-1", "azure-access-token-2", "azure-access-token-3"}, Assertion: azureFederated, Lifetime: lifetime,
	})
}

// azureMinter answers what secrets.AzureLogin does, with azureFederated in place of a cluster's token.
func azureMinter() requests.TypeMinter {
	identity := func(req secrets.MintRequest) (secrets.AzureLoginValue, error) {
		value, err := secrets.ParseValue(req.Type, req.Value)
		return value.AzureLogin, err
	}
	return requests.TypeMinter{
		Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			ids, err := identity(req)
			if err != nil {
				return secrets.Minted{}, err
			}
			expires := time.Now().Add(time.Hour).UTC()
			value, err := secrets.AzureLoginRelease{TenantID: ids.TenantID, ClientID: ids.ClientID, FederatedToken: azureFederated, ExpiresAt: expires}.Encode()
			return secrets.Minted{Value: value, Expires: expires}, err
		},
		Metadata: func(_ context.Context, req secrets.MintRequest) (secrets.Metadata, error) {
			ids, err := identity(req)
			return secrets.Metadata{Azure: ids}, err
		},
	}
}

// azureGrant is a released grant of azureKey: the password that opens its connections, and the placeholder
// of the federated token.
type azureGrant struct{ id, password, federated string }

func (r *policyRig) holdAzure(t *testing.T, s session) azureGrant {
	t.Helper()
	id := r.grant(t, s, azureKey)
	password, slots := r.release(t, s, id)
	held := slots[azureKey][requests.SlotAzureFederated]
	if held == "" {
		t.Fatalf("the release of %s holds no placeholder of its federated token: %v", azureKey, slots[azureKey])
	}
	return azureGrant{id: id, password: password, federated: held}
}

// tokenRequest is the token request of g's sign-in, in the form the Azure clients send.
func (g azureGrant) tokenRequest(t *testing.T) *http.Request {
	t.Helper()
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {azureClientID},
		"scope":                 {azureScope},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {g.federated},
	}
	request := requestTo(t, http.MethodPost, "https://"+azureAuthorityHost+azureTokenPath, form.Encode())
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

// signIn makes g's token request on client, which must be answered, and answers the placeholder of the access token.
func (g azureGrant) signIn(t *testing.T, client *http.Client) string {
	t.Helper()
	answer := decode[struct {
		AccessToken string `json:"access_token"`
	}](t, requireAnswered(t, "the token request of the Azure sign-in", client, g.tokenRequest(t)))
	if !strings.HasPrefix(answer.AccessToken, placeholders.Prefix) {
		t.Fatal("the answer to the token request holds no placeholder where its access token was; it is not printed, since it can hold a credential")
	}
	return answer.AccessToken
}

// The one capability of a rig built with policyRigOptions.capability: the name its dpop block binds, and the
// word and the entry its grants are made under.
const (
	capabilityName  = "TEST_CAPABILITY_TOKEN"
	capabilityWord  = "testkind"
	capabilityEntry = "3333333333333333333333333333333333333333333333333333333333333333"
	capabilityPath  = "/api/v1/projects/ACME/results"
	capabilityBlock = `{"name": "` + capabilityName + `", "proxy": {"kind": "dpop", "hosts": ["` + capabilityHost + `"], "headers": ["Authorization"], ` +
		`"allow": [{"method": "POST", "pathPrefix": "/api/v1/projects/"}]}}`
)

// capabilityStand holds a capability's grants in memory, in place of the table a kind keeps them in, and
// mints each token a broker asks for one of them.
type capabilityStand struct {
	mu     sync.Mutex
	grants []oauthstore.MintedGrant
	minted int
}

func (c *capabilityStand) live(match func(oauthstore.MintedGrant) bool) (oauthstore.MintedGrant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, grant := range c.grants {
		if match(grant) && grant.ExpiresAt.After(time.Now()) {
			return grant, nil
		}
	}
	return oauthstore.MintedGrant{}, oauthstore.ErrMintedGrantNotLive
}

func (c *capabilityStand) MintedByPlaceholder(_ context.Context, sum string) (oauthstore.MintedGrant, error) {
	return c.live(func(grant oauthstore.MintedGrant) bool { return grant.PlaceholderSHA256 == sum })
}

func (c *capabilityStand) MintedByID(_ context.Context, id string) (oauthstore.MintedGrant, error) {
	return c.live(func(grant oauthstore.MintedGrant) bool { return grant.ID == id })
}

func (c *capabilityStand) MintGrantToken(context.Context, oauthstore.MintedGrant, string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.minted++
	return fmt.Sprintf("capability-token-%d", c.minted), nil
}

// mints is how many tokens were minted.
func (c *capabilityStand) mints() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.minted
}

// grant makes one grant of the capability and answers its placeholder, which opens its connections too.
func (c *capabilityStand) grant(t *testing.T) string {
	t.Helper()
	held, err := placeholders.Mint(placeholders.MintedPrefix(capabilityWord))
	if err != nil {
		t.Fatalf("make a placeholder of the capability: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants = append(c.grants, oauthstore.MintedGrant{
		ID: uuid.NewString(), PlaceholderSHA256: placeholders.Hash(held), Session: "ses_capability", ExpiresAt: time.Now().Add(time.Hour), EntryDigest: capabilityEntry,
	})
	return held
}

// kind is the capability as the request machine serves it.
func (c *capabilityStand) kind() requests.MintedKind {
	return requests.MintedKind{Name: capabilityName, Word: capabilityWord, Grants: c,
		Entry: func(*policy.Set) (string, bool) { return capabilityEntry, true }}
}

// capabilityCall is the one request the capability is for, under the placeholder held.
func capabilityCall(t *testing.T, held string) *http.Request {
	t.Helper()
	request := requestTo(t, http.MethodPost, "https://"+capabilityHost+capabilityPath, `{"verdict": "pass"}`)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "DPoP "+held)
	return request
}

func requestTo(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, target, err)
	}
	return request
}

// requireAnswered sends request on client, requires 200, and answers the body, which no failure prints.
func requireAnswered(t *testing.T, what string, client *http.Client, request *http.Request) []byte {
	t.Helper()
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("%s = %d %q, forwarded %q (%v); want 200", what, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded"), err)
	}
	return body
}

// requireSentOnce sends request on client, requires that it was answered 200 and reached the stand-in service
// once, and answers the Authorization the service was sent.
func (r *policyRig) requireSentOnce(t *testing.T, what string, client *http.Client, request *http.Request) string {
	t.Helper()
	before := len(r.other.Requests())
	requireAnswered(t, what, client, request)
	sent := r.other.Requests()[before:]
	if len(sent) != 1 || sent[0].Host != request.URL.Host || sent[0].Path != request.URL.Path {
		t.Fatalf("%s put %d requests on the stand-in service; want one, of %s%s", what, len(sent), request.URL.Host, request.URL.Path)
	}
	return sent[0].Header.Get("Authorization")
}
