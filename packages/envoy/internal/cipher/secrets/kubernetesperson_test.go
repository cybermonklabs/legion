package secrets_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secrets/secretstest"
)

// The fixture's deployment: the Google account the broker mints as, the cluster it mints person
// tokens on, by its issuer's name and URL, the namespace of the person accounts there, the domain
// of the broker's people, and the stored secret the deployment binds to that cluster.
const (
	personMinterAccount = "person-token-minter@example-project.iam.gserviceaccount.com"
	personIssuer        = "example-central"
	personIssuerURL     = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-central"
	personNamespace     = "engineering"
	personDomain        = "example.com"
	personSecret        = "KUBE_PERSON"
	personValue         = `{"cluster":"` + personIssuer + `"}`
	// minterGoogleToken is the access token the stand-in IAM answers for the minter account, the
	// bearer every TokenRequest must carry.
	minterGoogleToken = "minter-google-token-7e21"
)

// tokenRequestSeen is one TokenRequest the stand-in cluster received.
type tokenRequestSeen struct {
	method, path, authorization, contentType string
	body                                     map[string]any
}

// personCluster is a stand-in of IAM's generateAccessToken and of the cluster's TokenRequest API,
// each TLS with httptest's one certificate, so the cluster's client trusts both. The cluster mints
// a token of the account its path names, of personIssuerURL, bound to the pod the request names,
// for the seconds it asks; an account not in accounts answers 404 as Kubernetes does. answer, when
// set, replaces the token's claims.
type personCluster struct {
	t        *testing.T
	iam, api *httptest.Server
	now      time.Time
	accounts []string

	mu         sync.Mutex
	iamBodies  []map[string]any
	iamAuth    []string
	iamPaths   []string
	seen       []tokenRequestSeen
	iamExpires time.Duration
	answer     func(claims map[string]any)
}

func newPersonCluster(t *testing.T, accounts ...string) *personCluster {
	t.Helper()
	c := &personCluster{t: t, now: time.Now().UTC().Truncate(time.Second), accounts: accounts, iamExpires: time.Hour}
	c.iam = httptest.NewTLSServer(http.HandlerFunc(c.serveIAM))
	t.Cleanup(c.iam.Close)
	c.api = httptest.NewTLSServer(http.HandlerFunc(c.serveAPI))
	t.Cleanup(c.api.Close)
	return c
}

func (c *personCluster) serveIAM(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	c.mu.Lock()
	c.iamBodies = append(c.iamBodies, body)
	c.iamAuth = append(c.iamAuth, r.Header.Get("Authorization"))
	c.iamPaths = append(c.iamPaths, r.URL.Path)
	expires := c.now.Add(c.iamExpires)
	c.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": minterGoogleToken, "expireTime": expires.Format(time.RFC3339)})
}

func (c *personCluster) serveAPI(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	c.mu.Lock()
	c.seen = append(c.seen, tokenRequestSeen{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type"), body: body})
	answer, now := c.answer, c.now
	c.mu.Unlock()
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/")
	namespace, rest, _ := strings.Cut(rest, "/serviceaccounts/")
	account, isToken := strings.CutSuffix(rest, "/token")
	if !ok || !isToken || r.Method != http.MethodPost {
		http.Error(w, "not a TokenRequest", http.StatusBadRequest)
		return
	}
	if !slices.Contains(c.accounts, account) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"serviceaccounts \"`+account+`\" not found","reason":"NotFound","code":404}`)
		return
	}
	spec, _ := body["spec"].(map[string]any)
	seconds, _ := spec["expirationSeconds"].(float64)
	expires := now.Add(time.Duration(seconds) * time.Second)
	claims := map[string]any{"iss": personIssuerURL, "sub": "system:serviceaccount:" + namespace + ":" + account, "exp": expires.Unix()}
	if ref, bound := spec["boundObjectRef"].(map[string]any); bound {
		claims["kubernetes.io"] = map[string]any{"namespace": namespace, "pod": map[string]any{"name": ref["name"], "uid": ref["uid"]}}
	}
	if answer != nil {
		answer(claims)
	}
	payload, _ := json.Marshal(claims)
	token := secretstest.UnsignedJWT(payload)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest",
		"status": map[string]string{"token": token, "expirationTimestamp": expires.Format(time.RFC3339)}})
}

// minter is the kubernetes-person minter of the fixture's deployment, aimed at the stand-ins.
func (c *personCluster) minter() *secrets.KubernetesPerson {
	return &secrets.KubernetesPerson{
		Account: personMinterAccount,
		Clusters: map[string]secrets.PersonTokenCluster{personSecret: {
			Issuer: personIssuer, Host: c.api.Listener.Addr().String(), Namespace: personNamespace,
		}},
		Domain:            personDomain,
		IAMCredentialsURL: c.iam.URL,
		HTTP:              c.api.Client(),
		Source:            brokerSource(),
		Now:               func() time.Time { return c.now },
	}
}

func (c *personCluster) calls() (iam, api int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.iamBodies), len(c.seen)
}

func (c *personCluster) lastSeen() tokenRequestSeen {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 {
		c.t.Fatal("the stand-in cluster saw no TokenRequest")
	}
	return c.seen[len(c.seen)-1]
}

// personRequest is a release of the fixture's secret for session.
func personRequest(session secrets.MintSession) secrets.MintRequest {
	return secrets.MintRequest{Name: personSecret, Source: personSecret, Type: "kubernetes-person", Value: personValue, Session: session}
}

// samiPod is a pod of sami's own account in the person namespace, as the broker verified it.
func samiPod() *secrets.MintPod {
	return &secrets.MintPod{Issuer: personIssuer, Subject: "system:serviceaccount:" + personNamespace + ":person-sami", Name: "sami-session-1", UID: "4f1c2b0e-uid-sami-1"}
}

// TestKubernetesPersonGivesABoxSessionAnUnboundTokenOfItsOwnPerson: a person's box session, which
// acts for sami@example.com and is no pod, gets a 600-second token of person-sami in the
// deployment's namespace, bound to no object and of the API server's own audience. The broker asks
// for it with the minter account's Google token, which it minted with its own credential at the
// cloud-platform and userinfo.email scopes, so GKE names the caller by the account's email.
func TestKubernetesPersonGivesABoxSessionAnUnboundTokenOfItsOwnPerson(t *testing.T) {
	cluster := newPersonCluster(t, "person-sami")
	minted, err := cluster.minter().Mint(t.Context(), personRequest(secrets.MintSession{Person: "sami@example.com"}))
	if err != nil {
		t.Fatalf("Mint for sami's box session: %v", err)
	}
	seen := cluster.lastSeen()
	if seen.method != http.MethodPost || seen.path != "/api/v1/namespaces/engineering/serviceaccounts/person-sami/token" {
		t.Fatalf("the cluster was asked %s %s, want POST of person-sami's token in engineering", seen.method, seen.path)
	}
	if seen.authorization != "Bearer "+minterGoogleToken || seen.contentType != "application/json" {
		t.Fatalf("the TokenRequest carried Authorization %q and Content-Type %q, want the minter's Google token and JSON", seen.authorization, seen.contentType)
	}
	spec, _ := seen.body["spec"].(map[string]any)
	if seen.body["apiVersion"] != "authentication.k8s.io/v1" || seen.body["kind"] != "TokenRequest" || spec["expirationSeconds"] != float64(600) {
		t.Fatalf("the TokenRequest body was %v, want an authentication.k8s.io/v1 TokenRequest of 600 seconds", seen.body)
	}
	if _, bound := spec["boundObjectRef"]; bound {
		t.Fatalf("a box session's TokenRequest named boundObjectRef %v; want a token bound to no object", spec["boundObjectRef"])
	}
	if _, named := spec["audiences"]; named {
		t.Fatalf("the TokenRequest named audiences %v; want none, so the token is of the API server's own audience", spec["audiences"])
	}
	if want := cluster.now.Add(600 * time.Second); !minted.Expires.Equal(want) {
		t.Fatalf("the minted token ends %v, want %v, the expiry the cluster answered", minted.Expires, want)
	}
	if !strings.Contains(minted.Value, ".") || minted.Value == minterGoogleToken {
		t.Fatalf("Mint released %q, want the cluster's token", minted.Value)
	}
	cluster.mu.Lock()
	defer cluster.mu.Unlock()
	if len(cluster.iamPaths) != 1 || cluster.iamPaths[0] != "/v1/projects/-/serviceAccounts/"+personMinterAccount+":generateAccessToken" {
		t.Fatalf("IAM was asked %v, want one generateAccessToken of the minter account", cluster.iamPaths)
	}
	if cluster.iamAuth[0] != "Bearer "+brokerOwnToken {
		t.Fatalf("IAM was asked with %q, want the broker's own credential", cluster.iamAuth[0])
	}
	scopes, _ := cluster.iamBodies[0]["scope"].([]any)
	if len(scopes) != 2 || scopes[0] != "https://www.googleapis.com/auth/cloud-platform" || scopes[1] != "https://www.googleapis.com/auth/userinfo.email" {
		t.Fatalf("the minter's Google token was asked at scopes %v, want cloud-platform and userinfo.email", scopes)
	}
}

// TestKubernetesPersonBindsAPodSessionsTokenToItsOwnPod: a person's pod, whose own account is
// person-sami in the person namespace of the deployment's cluster, gets a token of that account
// bound to the pod by the name and UID the broker verified, so it lapses with the pod.
func TestKubernetesPersonBindsAPodSessionsTokenToItsOwnPod(t *testing.T) {
	cluster := newPersonCluster(t, "person-sami")
	pod := samiPod()
	if _, err := cluster.minter().Mint(t.Context(), personRequest(secrets.MintSession{Person: "sami@example.com", Pod: pod})); err != nil {
		t.Fatalf("Mint for sami's pod: %v", err)
	}
	seen := cluster.lastSeen()
	if seen.path != "/api/v1/namespaces/engineering/serviceaccounts/person-sami/token" {
		t.Fatalf("the cluster was asked %s, want person-sami's token in engineering", seen.path)
	}
	spec, _ := seen.body["spec"].(map[string]any)
	ref, _ := spec["boundObjectRef"].(map[string]any)
	want := map[string]any{"apiVersion": "v1", "kind": "Pod", "name": pod.Name, "uid": pod.UID}
	if len(ref) != len(want) || ref["apiVersion"] != want["apiVersion"] || ref["kind"] != want["kind"] || ref["name"] != want["name"] || ref["uid"] != want["uid"] {
		t.Fatalf("the TokenRequest's boundObjectRef was %v, want %v", ref, want)
	}
	if spec["expirationSeconds"] != float64(600) {
		t.Fatalf("the TokenRequest asked %v seconds, want 600", spec["expirationSeconds"])
	}
}

// TestKubernetesPersonRefusesEverySessionThatIsNotAPersonsOwn: the minter mints only the session's
// own person's account, and only in the form that person's session takes. Every other session is
// refused before any call reaches Google or the cluster: one that acts for nobody (a machine's own
// session, a service's pod), a person of another domain, whose local part another person's
// account may share, a person whose local part names no ServiceAccount, and a pod session the
// broker cannot bind to its own pod of its own account in the cluster's person namespace. A pod
// session never gets a token bound to no object: that is the box session's form alone.
func TestKubernetesPersonRefusesEverySessionThatIsNotAPersonsOwn(t *testing.T) {
	withPod := func(change func(*secrets.MintPod)) *secrets.MintPod {
		pod := samiPod()
		change(pod)
		return pod
	}
	for _, row := range []struct {
		name    string
		session secrets.MintSession
		says    string
	}{
		{"a session that acts for no person", secrets.MintSession{}, "acts for no person"},
		{"a service's pod", secrets.MintSession{Pod: samiPod()}, "acts for no person"},
		{"a person of another domain", secrets.MintSession{Person: "sami@other.example"}, "not of example.com"},
		{"a person whose local part names no ServiceAccount", secrets.MintSession{Person: "sami_x@example.com"}, "no ServiceAccount name"},
		{"a pod session whose pod name the broker never verified", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Name = "" })}, "bound to no object"},
		{"a pod session whose pod UID the broker never verified", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.UID = "" })}, "bound to no object"},
		{"a pod of another cluster's issuer", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Issuer = "example-dispatch" })}, "example-dispatch"},
		{"a pod of an issuer no setting names", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Issuer = "" })}, "issuer"},
		{"a pod running as another person's account", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Subject = "system:serviceaccount:engineering:person-alice" })}, "person-alice"},
		{"a pod running as its person's account in another namespace", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Subject = "system:serviceaccount:research:person-sami" })}, "research"},
		{"a pod running as a shared account", secrets.MintSession{Person: "sami@example.com", Pod: withPod(func(p *secrets.MintPod) { p.Subject = "system:serviceaccount:engineering:agent-session" })}, "agent-session"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := newPersonCluster(t, "person-sami", "person-alice")
			minted, err := cluster.minter().Mint(t.Context(), personRequest(row.session))
			if minted.Value != "" || !errors.Is(err, secrets.ErrMintRefused) {
				t.Fatalf("Mint = value present %t, %v; want ErrMintRefused and no value", minted.Value != "", err)
			}
			if !strings.Contains(err.Error(), row.says) {
				t.Fatalf("the refusal %q does not say %q", err, row.says)
			}
			if iam, api := cluster.calls(); iam != 0 || api != 0 {
				t.Fatalf("the refused mint made %d IAM calls and %d cluster calls, want none", iam, api)
			}
		})
	}
}

// TestKubernetesPersonGivesAnotherPersonTheirOwnAccountAlone: a session of another person of the
// domain is minted that person's own account, never sami's: no field of a request names the
// account, so a session cannot ask for anyone else's.
func TestKubernetesPersonGivesAnotherPersonTheirOwnAccountAlone(t *testing.T) {
	cluster := newPersonCluster(t, "person-sami", "person-alice")
	if _, err := cluster.minter().Mint(t.Context(), personRequest(secrets.MintSession{Person: "alice@example.com"})); err != nil {
		t.Fatalf("Mint for alice's box session: %v", err)
	}
	cluster.mu.Lock()
	defer cluster.mu.Unlock()
	if len(cluster.seen) != 1 || cluster.seen[0].path != "/api/v1/namespaces/engineering/serviceaccounts/person-alice/token" {
		t.Fatalf("alice's mint asked the cluster %v, want one TokenRequest of person-alice", cluster.seen)
	}
}

// TestKubernetesPersonRefusesAPersonWithNoAccountCleanly: the cluster's 404 to the TokenRequest of
// a person whose account the namespace does not hold is a refusal, asked once, that names the
// account and the namespace, so the person learns what is missing; it quotes nothing the cluster
// answered.
func TestKubernetesPersonRefusesAPersonWithNoAccountCleanly(t *testing.T) {
	cluster := newPersonCluster(t, "person-sami")
	minted, err := cluster.minter().Mint(t.Context(), personRequest(secrets.MintSession{Person: "nobody@example.com"}))
	if minted.Value != "" || !errors.Is(err, secrets.ErrMintRefused) {
		t.Fatalf("Mint = value present %t, %v; want ErrMintRefused and no value", minted.Value != "", err)
	}
	for _, says := range []string{"person-nobody", "engineering", "no ServiceAccount"} {
		if !strings.Contains(err.Error(), says) {
			t.Fatalf("the refusal %q does not say %q", err, says)
		}
	}
	if strings.Contains(err.Error(), "not found") {
		t.Fatalf("the refusal %q quotes the cluster's answer", err)
	}
	if got := secrets.MintAttempts(err); got != 1 {
		t.Fatalf("the TokenRequest was attempted %d times, want 1: a missing account is no outage", got)
	}
}

// TestKubernetesPersonHoldsTheSecretToTheDeploymentsBinding: the deployment, not the stored value,
// chooses the cluster the minter's Google token is sent to (BROKER_PERSON_TOKEN_SECRETS): a secret
// the deployment binds to no cluster, one whose stored value names another cluster than its
// binding, and a deployment that names no minter account each mint nothing, and a value that is no
// kubernetes-person value is the stored value's fault. None makes a call.
func TestKubernetesPersonHoldsTheSecretToTheDeploymentsBinding(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*secrets.KubernetesPerson, *secrets.MintRequest)
		target error
	}{
		{"a secret bound to no cluster", func(_ *secrets.KubernetesPerson, r *secrets.MintRequest) { r.Source, r.Name = "OTHER_KUBE", "OTHER_KUBE" }, secrets.ErrMintNotBound},
		{"a stored value naming another cluster", func(_ *secrets.KubernetesPerson, r *secrets.MintRequest) { r.Value = `{"cluster":"example-dispatch"}` }, secrets.ErrMintNotBound},
		{"no minter account", func(m *secrets.KubernetesPerson, _ *secrets.MintRequest) { m.Account = "" }, secrets.ErrMintNotBound},
		{"no person domain", func(m *secrets.KubernetesPerson, _ *secrets.MintRequest) { m.Domain = "" }, secrets.ErrMintNotBound},
		{"a value of another type", func(_ *secrets.KubernetesPerson, r *secrets.MintRequest) { r.Value = `{"service_account":"robot-1@example.iam.gserviceaccount.com"}` }, secrets.ErrMintStoredValue},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := newPersonCluster(t, "person-sami")
			minter := cluster.minter()
			request := personRequest(secrets.MintSession{Person: "sami@example.com"})
			row.change(minter, &request)
			minted, err := minter.Mint(t.Context(), request)
			if minted.Value != "" || !errors.Is(err, row.target) {
				t.Fatalf("Mint = value present %t, %v; want %v and no value", minted.Value != "", err, row.target)
			}
			if iam, api := cluster.calls(); iam != 0 || api != 0 {
				t.Fatalf("the refused mint made %d IAM calls and %d cluster calls, want none", iam, api)
			}
		})
	}
}

// TestKubernetesPersonReleasesOnlyATokenOfTheAccountAndPodItAskedFor: a token the cluster answers
// is released only when it is of the account the TokenRequest named and, for a pod session, bound
// to that pod: any other is the upstream's fault and released to nobody.
func TestKubernetesPersonReleasesOnlyATokenOfTheAccountAndPodItAskedFor(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(map[string]any)
	}{
		{"another account", func(c map[string]any) { c["sub"] = "system:serviceaccount:engineering:person-alice" }},
		{"another pod", func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"namespace": personNamespace, "pod": map[string]any{"name": "sami-session-1", "uid": "another-uid"}}
		}},
		{"no pod", func(c map[string]any) { delete(c, "kubernetes.io") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := newPersonCluster(t, "person-sami")
			cluster.mu.Lock()
			cluster.answer = row.answer
			cluster.mu.Unlock()
			minted, err := cluster.minter().Mint(t.Context(), personRequest(secrets.MintSession{Person: "sami@example.com", Pod: samiPod()}))
			if minted.Value != "" || !errors.Is(err, secrets.ErrMintUpstream) {
				t.Fatalf("Mint = value present %t, %v; want ErrMintUpstream and no value", minted.Value != "", err)
			}
		})
	}
}

// TestKubernetesPersonReusesItsGoogleTokenUntilItNearsItsEnd: the minter account's Google token is
// asked of IAM once and spent on every TokenRequest after it, until five minutes before it ends.
func TestKubernetesPersonReusesItsGoogleTokenUntilItNearsItsEnd(t *testing.T) {
	cluster := newPersonCluster(t, "person-sami")
	minter := cluster.minter()
	session := secrets.MintSession{Person: "sami@example.com"}
	for range 2 {
		if _, err := minter.Mint(t.Context(), personRequest(session)); err != nil {
			t.Fatalf("Mint: %v", err)
		}
	}
	if iam, api := cluster.calls(); iam != 1 || api != 2 {
		t.Fatalf("two mints made %d IAM calls and %d cluster calls, want 1 and 2", iam, api)
	}
	cluster.mu.Lock()
	cluster.now = cluster.now.Add(56 * time.Minute)
	cluster.mu.Unlock()
	if _, err := minter.Mint(t.Context(), personRequest(session)); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if iam, _ := cluster.calls(); iam != 2 {
		t.Fatalf("a mint four minutes before the Google token's end made %d IAM calls in all, want 2", iam)
	}
}
