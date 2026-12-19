// issuers_test.go drives the token exchange over several named cluster issuers: each pod token is
// checked against the keys of the issuer its iss names, taken only from an issuer its entry names,
// and answered temporarily_unavailable while that issuer cannot be read.
package oauth_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// namedClusters is a change that names the fixture's cluster "cluster" beside the issuers others
// gives, each by its name, as BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_ISSUER name them, and
// lists accounts and reads in place of the fixture's entries.
func namedClusters(others map[string]*oidctest.Issuer, order []string, accounts []kubernetes.AccountEntry, reads []kubernetes.ReadEntry) func(*identities) {
	return func(id *identities) {
		id.clusters = []oidc.NamedIssuer{{Name: "cluster", URL: id.cluster.URL}}
		for _, name := range order {
			id.clusters = append(id.clusters, oidc.NamedIssuer{Name: name, URL: others[name].URL()})
		}
		id.accounts, id.reads = accounts, reads
	}
}

// podTokenOfIssuer is a projected token of issuer for the account of, bound to the pod uid, signed
// by signer.
func podTokenOfIssuer(t *testing.T, issuer *oidctest.Issuer, signer *oidctest.Key, of, uid string) string {
	t.Helper()
	claims := issuer.Claims(of, podAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	return issuer.Mint(t, signer, claims)
}

// TestTheExchangeChecksEachPodTokenByTheClusterItNames: given three more cluster issuers beside the
// fixture's, the exchange takes a token of the second for an account whose entry names it, checked
// against that issuer's keys alone. The read entry here names the fixture's issuer alone, so a
// token of that issuer for its account is minted the token that only reads. It refuses 400
// invalid_request, with no access token, a token of an issuer it is not given, reading nothing of
// that issuer, the read entry's account's included, a token naming the second issuer and signed
// with another issuer's key under a key id the second publishes, a token of the second issuer for
// an account whose entry names the first alone, and a token of the second issuer for the read
// entry's account. A token of an issuer whose discovery document cannot be read, and one of an
// issuer whose key set cannot be read, are answered 503 temporarily_unavailable ISSUER_UNAVAILABLE
// with no access token.
func TestTheExchangeChecksEachPodTokenByTheClusterItNames(t *testing.T) {
	t.Parallel()
	away, down, keyless, stranger := oidctest.New(t), oidctest.New(t), oidctest.New(t), oidctest.New(t)
	// One key id across away and stranger, so the forged token below names a key away publishes
	// and only the key itself is wrong.
	awayKey, downKey, keylessKey, strangerKey := away.PublishKey(t, "cluster-key"), down.PublishKey(t, "down-key"), keyless.PublishKey(t, "keyless-key"), stranger.PublishKey(t, "cluster-key")
	down.FailDiscovery(http.StatusServiceUnavailable)
	keyless.FailKeys(http.StatusServiceUnavailable)
	f := newExchangeFixture(t, func(*oauth.Config) {}, namedClusters(
		map[string]*oidctest.Issuer{"away": away, "down": down, "keyless": keyless}, []string{"away", "down", "keyless"},
		[]kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person, Issuers: []string{"cluster", "away", "down", "keyless"}},
			{Account: otherAccount, Project: otherProject, Person: otherPerson, Issuers: []string{"cluster"}},
		},
		[]kubernetes.ReadEntry{{Account: readAccount, Service: readService, Session: readSession, Issuers: []string{"cluster"}}}))
	key := newKey(t)

	t.Run("a token of the second issuer the account's entry names is taken", func(t *testing.T) {
		f.registers(t, account, "pod-uid-away", "implementer-g1")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(podTokenOfIssuer(t, away, awayKey, account, "pod-uid-away"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key), "implementer-g1", person, project)
	})
	t.Run("a read entry's token of the first issuer is taken and only reads", func(t *testing.T) {
		answer := f.introspected(t, f.exchanged(t, exchangeForm(podTokenOfIssuer(t, f.cluster, f.clusterKey, readAccount, "pod-uid-read"), oauthwire.SubjectTokenTypeKubernetes, ""), key))
		want := oauthwire.Introspection{Active: true, Scope: oauthwire.ScopeRead, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), Session: readSession, Service: readService, ProjectScope: oauthwire.ProjectScopeNone, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, IssuedAt: answer.IssuedAt}
		if !reflect.DeepEqual(answer, want) {
			t.Fatalf("Introspect = %+v, want %+v", answer, want)
		}
	})
	refused := func(t *testing.T, status int, body map[string]any, says string) {
		t.Helper()
		hint, _ := body["error_description"].(string)
		if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil || !strings.Contains(hint, says) {
			t.Fatalf("answered %d %v, want 400 invalid_request, no access token and a refusal naming %q", status, body, says)
		}
	}
	for _, of := range []string{account, readAccount} {
		t.Run("a token of an issuer the exchange is not given is refused and reads nothing of it, for "+of, func(t *testing.T) {
			status, body := f.exchange(t, exchangeForm(podTokenOfIssuer(t, stranger, strangerKey, of, "pod-uid-stranger"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
			refused(t, status, body, "Claim 'iss' from token names no issuer this broker's exchange takes.")
			if reads := stranger.DiscoveryRequests() + stranger.JWKSFetches(); reads != 0 {
				t.Fatalf("the issuer the exchange is not given was read %d times, want none", reads)
			}
		})
	}
	t.Run("a read entry's token of the second issuer is refused", func(t *testing.T) {
		status, body := f.exchange(t, exchangeForm(podTokenOfIssuer(t, away, awayKey, readAccount, "pod-uid-read-away"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
		refused(t, status, body, readAccount)
	})
	t.Run("a token naming the second issuer and signed with another issuer's key is refused", func(t *testing.T) {
		// Refused in the library's words for a token it could not verify, not as a token of an
		// issuer the exchange does not take: the key it was checked against is the second
		// issuer's.
		status, body := f.exchange(t, exchangeForm(podTokenOfIssuer(t, away, strangerKey, account, "pod-uid-away"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
		refused(t, status, body, "Unable to parse the JSON web token")
	})
	t.Run("a token of the second issuer for an account whose entry names the first alone is refused", func(t *testing.T) {
		status, body := f.exchange(t, exchangeForm(podTokenOfIssuer(t, away, awayKey, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
		refused(t, status, body, otherAccount)
	})
	for _, c := range []struct {
		name   string
		issuer *oidctest.Issuer
		signer *oidctest.Key
	}{
		{"a token of an issuer whose discovery document cannot be read is answered 503", down, downKey},
		{"a token of an issuer whose key set cannot be read is answered 503", keyless, keylessKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, header, body := f.post(t, "/token", exchangeForm(podTokenOfIssuer(t, c.issuer, c.signer, account, "pod-uid-unread"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
			answeredTemporarilyUnavailable(t, c.name, status, header, body, "5")
			if body["access_token"] != nil {
				t.Fatalf("%s carried an access token: %v", c.name, body)
			}
		})
	}
}

// TestATwoIssuerExchangeAnswersAnUnreadableKeySetTemporarilyUnavailable: the exchange names two
// issuers, A, the fixture's, and B, so its one Kubernetes token type checks each token against the
// keys of the issuer its iss names. B's key set fails: a token of B is answered 503
// temporarily_unavailable with code ISSUER_UNAVAILABLE and Retry-After 5, the key set's default
// FailureSpacing, and carries no access token, and a token of A is taken all the while.
func TestATwoIssuerExchangeAnswersAnUnreadableKeySetTemporarilyUnavailable(t *testing.T) {
	t.Parallel()
	b := oidctest.New(t)
	bKey := b.PublishKey(t, "b-key")
	b.FailKeys(http.StatusServiceUnavailable)
	f := newExchangeFixture(t, func(*oauth.Config) {}, namedClusters(
		map[string]*oidctest.Issuer{"b": b}, []string{"b"},
		[]kubernetes.AccountEntry{{Account: account, Project: project, Person: person, Issuers: []string{"cluster", "b"}}}, nil))
	key := newKey(t)

	status, header, body := f.post(t, "/token", exchangeForm(podTokenOfIssuer(t, b, bKey, account, "pod-uid-b"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	answeredTemporarilyUnavailable(t, "a pod's trade with a token of B", status, header, body, "5")
	if body["access_token"] != nil {
		t.Fatalf("a token of B whose key set cannot be read carried an access token: %v", body)
	}
	f.registers(t, account, "pod-uid-a", "implementer-g1")
	f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-a", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key), "implementer-g1", person, project)
}
