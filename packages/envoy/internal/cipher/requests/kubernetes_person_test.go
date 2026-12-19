package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The person-token fixture: the cluster whose namespace holds one account per person, by its
// issuer, the roster group whose members the secret KUBE_PERSON serves, and its people.
var (
	personCentral  = oidc.NamedIssuer{Name: "example-central", URL: "https://container.example/clusters/example-central"}
	personDispatch = oidc.NamedIssuer{Name: "example-dispatch", URL: "https://container.example/clusters/example-dispatch"}
)

const (
	personRoster    = "engineering@example.com"
	personNamespace = "engineering"
	personSami      = "sami@example.com"
	personAlice     = "alice@example.com"
	// personNobody is a member of the roster group whose account the namespace does not hold.
	personNobody = "nobody@example.com"
	// personOutsider is no member of the roster group.
	personOutsider = "outsider@example.com"
	samiPodUID     = "0b9e7c1a-sami-pod-uid"
	samiPodName    = "sami-session-1"
	samiAccount    = "system:serviceaccount:" + personNamespace + ":person-sami"
)

// personClusterStandIn answers IAM's generateAccessToken for the minter account and the cluster's
// TokenRequests of person-sami, person-alice and person-outsider, and records each TokenRequest's
// path and spec.
type personClusterStandIn struct {
	iam, api *httptest.Server
	mu       sync.Mutex
	seen     []tokenRequestOf
}

type tokenRequestOf struct {
	path string
	spec map[string]any
}

func newPersonClusterStandIn(t *testing.T) *personClusterStandIn {
	t.Helper()
	s := &personClusterStandIn{}
	s.iam = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "minter-google-token", "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(s.iam.Close)
	s.api = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Spec map[string]any `json:"spec"`
		}
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.seen = append(s.seen, tokenRequestOf{path: r.URL.Path, spec: body.Spec})
		s.mu.Unlock()
		account := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"+personNamespace+"/serviceaccounts/"), "/token")
		if account != "person-sami" && account != "person-alice" && account != "person-outsider" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"kind":"Status","code":404,"reason":"NotFound"}`)
			return
		}
		expires := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
		claims := map[string]any{"iss": personCentral.URL, "sub": "system:serviceaccount:" + personNamespace + ":" + account, "exp": expires.Unix()}
		if ref, bound := body.Spec["boundObjectRef"].(map[string]any); bound {
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": ref["name"], "uid": ref["uid"]}}
		}
		payload, _ := json.Marshal(claims)
		token := "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c2lnbmF0dXJl"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]string{"token": token, "expirationTimestamp": expires.Format(time.RFC3339)}})
	}))
	t.Cleanup(s.api.Close)
	return s
}

func (s *personClusterStandIn) requests() []tokenRequestOf {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]tokenRequestOf(nil), s.seen...)
}

// personFixture is a Machine serving KUBE_PERSON, a kubernetes-person secret the roster group owns
// and lists at agent tier, minted by the real minter at the stand-ins, with a box session of each
// person and the pods enrolled below. sami's pod account maps to sami as a person's pod account
// does.
type personFixture struct {
	m       *Machine
	cluster *personClusterStandIn
}

func newPersonFixture(t *testing.T) *personFixture {
	t.Helper()
	st := storetest.Open(t)
	secret := policytest.TypeSecret("KUBE_PERSON", record.GroupPrefix+personRoster, policy.TierAgent, policy.TypeKubernetesPerson, `{"cluster":"`+personCentral.Name+`"}`)
	secret.Tags[policy.TagRequesters] = record.GroupPrefix + personRoster
	local := memory.New(secret)
	directory := groupstest.New()
	directory.Set(personRoster, personSami, personAlice, personNobody)
	loader := policytest.Loader(local)
	loader.Groups = directory
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	if _, served := current.Get().Secrets["KUBE_PERSON"]; !served {
		t.Fatalf("the policy does not serve KUBE_PERSON: %+v", current.Get().Refused)
	}
	cluster := newPersonClusterStandIn(t)
	minter := &secrets.KubernetesPerson{
		Account: "person-token-minter@example-project.iam.gserviceaccount.com",
		Clusters: map[string]secrets.PersonTokenCluster{"KUBE_PERSON": {
			Issuer: personCentral.Name, Host: cluster.api.Listener.Addr().String(), Namespace: personNamespace,
		}},
		Domain:            "example.com",
		IAMCredentialsURL: cluster.iam.URL,
		HTTP:              cluster.api.Client(),
		Source:            oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-token"}),
	}
	m := &Machine{
		Store: st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour,
		Audience: testAudience, Skew: time.Minute, Replay: replayer(st),
		Groups:       directory,
		Issuers:      []oidc.NamedIssuer{personDispatch, personCentral},
		PodOperators: map[string]string{samiAccount: personSami},
		Minters:      map[string]Minter{policy.TypeKubernetesPerson: minter.Mint},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	m.Chain.Groups = directory
	return &personFixture{m: m, cluster: cluster}
}

// boxSession is a live box session of person.
func (f *personFixture) boxSession(t *testing.T, person string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	return newEnrollment(t, f.m.Store, "session", "box-"+person+"-"+t.Name(), new(person), nil)
}

// samiPod is a live enrollment of sami's pod of person-sami, from the central cluster's token,
// whose session the broker named session ("" for none).
func (f *personFixture) samiPod(t *testing.T, session string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	id, key := newEnrollment(t, f.m.Store, "pod", samiPodUID, new(personSami), new(samiAccount))
	if _, err := f.m.Store.Pool.Exec(context.Background(), `update enrollments set issuer=$2, session_id=nullif($3, '') where id=$1`, id, personCentral.URL, session); err != nil {
		t.Fatalf("record the pod's issuer and session: %v", err)
	}
	return id, key
}

// release asks for KUBE_PERSON as enrollment enr and releases the grant it gets at once.
func (f *personFixture) release(t *testing.T, enr string, key *ecdsa.PrivateKey) (Release, error) {
	t.Helper()
	req, err := f.m.Create(context.Background(), enr, signRequest(t, f.m, key, "launch a session", "KUBE_PERSON"), "")
	if err != nil || req.State != "granted" || req.GrantID == nil {
		t.Fatalf("Create(KUBE_PERSON) = %+v, %v; want a grant at once", req, err)
	}
	return f.m.Values(context.Background(), *req.GrantID, enr, ReleaseCall{})
}

// TestABoxSessionIsReleasedAnUnboundTokenOfItsOwnPersonAccount: sami's box session, a member of
// the roster group, gets KUBE_PERSON at once, and its release is a token of person-sami bound to
// no object, which the minter asked the cluster for.
func TestABoxSessionIsReleasedAnUnboundTokenOfItsOwnPersonAccount(t *testing.T) {
	t.Parallel()
	f := newPersonFixture(t)
	enr, key := f.boxSession(t, personSami)
	release, err := f.release(t, enr, key)
	if err != nil || release.Values["KUBE_PERSON"] == "" {
		t.Fatalf("Values = %+v, %v; want person-sami's token", release.Values, err)
	}
	seen := f.cluster.requests()
	if len(seen) != 1 || seen[0].path != "/api/v1/namespaces/engineering/serviceaccounts/person-sami/token" {
		t.Fatalf("the cluster was asked %+v, want one TokenRequest of person-sami", seen)
	}
	if _, bound := seen[0].spec["boundObjectRef"]; bound || seen[0].spec["expirationSeconds"] != float64(secrets.PersonTokenSeconds) {
		t.Fatalf("the TokenRequest's spec was %v, want %d seconds bound to no object", seen[0].spec, secrets.PersonTokenSeconds)
	}
}

// TestAPodSessionIsReleasedATokenBoundToItsOwnPod: sami's pod, running as person-sami in the
// central cluster, gets a token of that account bound to the pod by the name its session carries
// and the UID its enrollment proved.
func TestAPodSessionIsReleasedATokenBoundToItsOwnPod(t *testing.T) {
	t.Parallel()
	f := newPersonFixture(t)
	enr, key := f.samiPod(t, personNamespace+"/"+samiPodName)
	release, err := f.release(t, enr, key)
	if err != nil || release.Values["KUBE_PERSON"] == "" {
		t.Fatalf("Values = %+v, %v; want person-sami's token bound to the pod", release.Values, err)
	}
	seen := f.cluster.requests()
	if len(seen) != 1 || seen[0].path != "/api/v1/namespaces/engineering/serviceaccounts/person-sami/token" {
		t.Fatalf("the cluster was asked %+v, want one TokenRequest of person-sami", seen)
	}
	ref, _ := seen[0].spec["boundObjectRef"].(map[string]any)
	if ref["kind"] != "Pod" || ref["name"] != samiPodName || ref["uid"] != samiPodUID {
		t.Fatalf("the TokenRequest bound the token to %v, want the pod %s of UID %s", ref, samiPodName, samiPodUID)
	}
}

// TestAPodSessionWithNoVerifiedPodGetsNoUnboundToken: a pod session whose pod name the broker
// never verified - its session names no pod of its account's namespace - is refused the release,
// and the cluster is asked for no token: a pod never gets the unbound token a box session gets.
func TestAPodSessionWithNoVerifiedPodGetsNoUnboundToken(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"", "research/" + samiPodName, "sami-chosen-name"} {
		t.Run("session "+session, func(t *testing.T) {
			f := newPersonFixture(t)
			enr, key := f.samiPod(t, session)
			release, err := f.release(t, enr, key)
			if !errors.Is(err, ErrMintFailed) || !errors.Is(err, secrets.ErrMintRefused) || len(release.Values) != 0 {
				t.Fatalf("Values = %+v, %v; want a refused mint and no value", release.Values, err)
			}
			if !strings.Contains(err.Error(), "bound to no object") {
				t.Fatalf("the refusal %q does not say a pod gets no token bound to no object", err)
			}
			if seen := f.cluster.requests(); len(seen) != 0 {
				t.Fatalf("the cluster was asked %+v, want nothing", seen)
			}
		})
	}
}

// TestAnotherPersonsSessionIsNeverReleasedSamisAccount: alice's session, a member of the roster
// group, is released her own account's token and asks the cluster for nobody else's; a session
// of a person outside the roster group is refused the secret before anything is minted.
func TestAnotherPersonsSessionIsNeverReleasedSamisAccount(t *testing.T) {
	t.Parallel()
	f := newPersonFixture(t)
	enr, key := f.boxSession(t, personAlice)
	if _, err := f.release(t, enr, key); err != nil {
		t.Fatalf("Values for alice: %v", err)
	}
	if seen := f.cluster.requests(); len(seen) != 1 || seen[0].path != "/api/v1/namespaces/engineering/serviceaccounts/person-alice/token" {
		t.Fatalf("alice's release asked the cluster %+v, want one TokenRequest of person-alice", seen)
	}
	outsider, outsiderKey := f.boxSession(t, personOutsider)
	req, err := f.m.Create(context.Background(), outsider, signRequest(t, f.m, outsiderKey, "launch a session", "KUBE_PERSON"), "")
	if err != nil || req.State != "denied" || req.GrantID != nil {
		t.Fatalf("the outsider's Create(KUBE_PERSON) = %+v, %v; want denied with no grant", req, err)
	}
	if seen := f.cluster.requests(); len(seen) != 1 {
		t.Fatalf("the outsider's request asked the cluster %+v, want nothing more", seen[1:])
	}
}

// TestAPersonWithNoAccountIsRefusedCleanly: a member of the roster group whose account the
// namespace does not hold is refused the release as a refused mint that names the account, not an
// outage.
func TestAPersonWithNoAccountIsRefusedCleanly(t *testing.T) {
	t.Parallel()
	f := newPersonFixture(t)
	enr, key := f.boxSession(t, personNobody)
	release, err := f.release(t, enr, key)
	if !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" || len(release.Values) != 0 {
		t.Fatalf("Values = %+v, %v (class %s); want a refused mint and no value", release.Values, err, secrets.MintErrorClass(err))
	}
	if !strings.Contains(err.Error(), "no ServiceAccount person-nobody") {
		t.Fatalf("the refusal %q does not name the missing account", err)
	}
}
