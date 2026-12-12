// Package secretstest is the stand-in of the cluster's Kubernetes API that the azure-login
// minter's TokenRequest mint reaches, shared by the tests that start it: internal/cipher/secrets's,
// which drive the minter against it, and cmd/cipherd's, which point the minter newRequestMachine
// builds at it through the local stack's settings. It is an ordinary package rather than a _test.go
// file because Go cannot share test-only code across packages, and only tests import it.
//
// It does not import internal/cipher/secrets: a caller reaches the stand-in from what it exposes
// (Address, Host, Port, TokenFile and CAFile), as a pod or a broker of the local stack does.
package secretstest

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The terms of the azure-login minter's contract the stand-in answers by: the path of the
// ServiceAccounts in cipher-azure, where the minter reads and makes a secret's account, and the
// audience of Entra's federated sign-in, which each TokenRequest asks for.
const (
	ServiceAccountsPath = "/api/v1/namespaces/cipher-azure/serviceaccounts"
	ExchangeAudience    = "api://AzureADTokenExchange"
)

// PodToken is the pod's token the stand-in takes as a request's bearer, the one TokenFile holds,
// and FilesDir the name of the directory TokenFile and CAFile are in: no error of the minter may
// quote either.
const (
	PodToken = "do-not-print-this-pod-token"
	FilesDir = "do-not-print-this-path"
)

// The stand-in's refusals, as the Kubernetes API words them.
const (
	unauthorized = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`
	notFound     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`
	conflict     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"AlreadyExists","code":409}`
	badRequest   = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"BadRequest","code":400}`
)

// Subject is the subject of a token of the ServiceAccount name in cipher-azure.
func Subject(name string) string { return "system:serviceaccount:cipher-azure:" + name }

// UnsignedJWT is a JWT whose payload segment is payload, base64url-encoded, under a fixed RS256
// header and a placeholder signature that nothing verifies.
func UnsignedJWT(payload []byte) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c2lnbmF0dXJl"
}

// ClusterToken is an unsigned JWT with the claims a cluster's ServiceAccount token carries, issued
// at issued and expiring at expires. The minter reads its iss and exp, and a stand-in of Entra its
// iss, sub and aud, so nothing reads a signature.
func ClusterToken(issuer, subject string, audiences []string, issued, expires time.Time) string {
	payload, _ := json.Marshal(map[string]any{"iss": issuer, "sub": subject, "aud": audiences, "exp": expires.Unix(), "iat": issued.Unix()})
	return UnsignedJWT(payload)
}

// Call is one request the stand-in got: its method, its path, its body decoded as JSON (nil for
// none, and for a body that is no JSON) and the status the stand-in answered.
type Call struct {
	Method string
	Path   string
	Body   any
	Status int
}

// GetAccount, CreateAccount and RequestToken are the three calls a TokenRequest mint makes for
// the ServiceAccount name, with the bodies the contract names, as the stand-in records them with
// the status it answered.
func GetAccount(name string, status int) Call {
	return Call{Method: http.MethodGet, Path: ServiceAccountsPath + "/" + name, Status: status}
}

func CreateAccount(name string, status int) Call {
	return Call{Method: http.MethodPost, Path: ServiceAccountsPath, Status: status, Body: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": name, "namespace": "cipher-azure"},
	}}
}

func RequestToken(name string) Call {
	return Call{Method: http.MethodPost, Path: ServiceAccountsPath + "/" + name + "/token", Status: http.StatusCreated, Body: map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest",
		"spec": map[string]any{"audiences": []any{ExchangeAudience}, "expirationSeconds": float64(3600)},
	}}
}

// KubernetesOptions is what a stand-in cluster starts with.
type KubernetesOptions struct {
	// Issuer is the iss of every token the stand-in answers a TokenRequest with: the issuer
	// BROKER_AZURE_ISSUER names, or another one for a mint the minter must refuse.
	Issuer string
	// Now is the stand-in's clock, at which each token it answers starts; nil is time.Now, the
	// clock a broker checks a token's expiry against.
	Now func() time.Time
}

// Kubernetes is a stand-in of the cluster's API, reached as a pod reaches it: at Address, over
// loopback TLS whose certificate CAFile holds, with PodToken, the token in TokenFile, as its
// bearer. It holds the ServiceAccounts of cipher-azure and serves the three calls a TokenRequest
// mint makes: the GET of an account (404 for one it does not hold); its create (409 for a name
// ConflictOnCreate named, as another replica's create that came first, after which it holds the
// account); and its TokenRequest, which it answers with an unsigned token of that account
// (Subject) whose iss is the Issuer it started with, for the audiences asked, living the seconds
// asked from its clock's now, or as AnswerTokenRequests says. It refuses a request that does not
// carry the pod's token 401, answers any other request 400, and records every request in order,
// refused ones too.
type Kubernetes struct {
	// Address is the API's <host>:<port>, which BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS names to a
	// broker; Host and Port are its two parts, which a pod reads from KUBERNETES_SERVICE_HOST and
	// KUBERNETES_SERVICE_PORT.
	Address, Host, Port string
	// TokenFile is the pod's token file, holding PodToken, and CAFile the PEM file of the
	// certificate the API serves, by which a client trusts it. Both are in a directory named
	// FilesDir under the test's temporary directory.
	TokenFile, CAFile string

	issuer string
	now    func() time.Time

	mu          sync.Mutex
	accounts    map[string]bool
	conflicts   map[string]bool
	tokenStatus int
	tokenAnswer string
	calls       []Call
	lastToken   string
}

// NewKubernetes starts a stand-in cluster, which serves until the test ends.
func NewKubernetes(t testing.TB, o KubernetesOptions) *Kubernetes {
	t.Helper()
	s := &Kubernetes{issuer: o.Issuer, now: o.Now, accounts: map[string]bool{}, conflicts: map[string]bool{}}
	if s.now == nil {
		s.now = time.Now
	}
	server := httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	dir := filepath.Join(t.TempDir(), FilesDir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.TokenFile, s.CAFile = filepath.Join(dir, "token"), filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(s.TokenFile, []byte(PodToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Address = server.Listener.Addr().String()
	host, port, err := net.SplitHostPort(s.Address)
	if err != nil {
		t.Fatal(err)
	}
	s.Host, s.Port = host, port
	return s
}

// Hold makes the stand-in hold the ServiceAccount name, as one an earlier mint made.
func (s *Kubernetes) Hold(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[name] = true
}

// ConflictOnCreate makes a create of the ServiceAccount name answer 409, as it does when another
// replica's create came first; the stand-in holds the account from that create on.
func (s *Kubernetes) ConflictOnCreate(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflicts[name] = true
}

// AnswerTokenRequests makes the stand-in answer every TokenRequest from now on with status and
// body, whichever account it names.
func (s *Kubernetes) AnswerTokenRequests(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenStatus, s.tokenAnswer = status, body
}

// Recorded is every request the stand-in got, in order.
func (s *Kubernetes) Recorded() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// LastIssued is the last token the stand-in answered a TokenRequest with, "" before the first.
func (s *Kubernetes) LastIssued() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastToken
}

func (s *Kubernetes) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body any
	if json.Unmarshal(raw, &body) != nil {
		body = nil
	}
	s.mu.Lock()
	status, answer := s.answer(r, raw)
	s.calls = append(s.calls, Call{Method: r.Method, Path: r.URL.Path, Body: body, Status: status})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

// answer is the stand-in's status and body for one request whose body is raw, with s.mu held.
func (s *Kubernetes) answer(r *http.Request, raw []byte) (int, string) {
	if r.Header.Get("Authorization") != "Bearer "+PodToken {
		return http.StatusUnauthorized, unauthorized
	}
	if r.Method == http.MethodPost && r.URL.Path == ServiceAccountsPath {
		return s.create(raw)
	}
	rest, under := strings.CutPrefix(r.URL.Path, ServiceAccountsPath+"/")
	name, token := strings.CutSuffix(rest, "/token")
	switch {
	case !under || name == "" || strings.Contains(name, "/"):
	case r.Method == http.MethodGet && !token:
		if s.accounts[name] {
			return http.StatusOK, serviceAccountJSON(name)
		}
		return http.StatusNotFound, notFound
	case r.Method == http.MethodPost && token:
		return s.token(name, raw)
	}
	return http.StatusBadRequest, badRequest
}

// create is the stand-in's answer to the create of the ServiceAccount raw names, with s.mu held.
func (s *Kubernetes) create(raw []byte) (int, string) {
	var account struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &account) != nil || account.Metadata.Name == "" {
		return http.StatusBadRequest, badRequest
	}
	name := account.Metadata.Name
	if s.conflicts[name] || s.accounts[name] {
		s.accounts[name] = true
		return http.StatusConflict, conflict
	}
	s.accounts[name] = true
	return http.StatusCreated, serviceAccountJSON(name)
}

// token is the stand-in's answer to the TokenRequest raw for the ServiceAccount name, with s.mu
// held.
func (s *Kubernetes) token(name string, raw []byte) (int, string) {
	if s.tokenStatus != 0 {
		return s.tokenStatus, s.tokenAnswer
	}
	if !s.accounts[name] {
		return http.StatusNotFound, notFound
	}
	var request struct {
		Spec struct {
			Audiences         []string `json:"audiences"`
			ExpirationSeconds int64    `json:"expirationSeconds"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return http.StatusBadRequest, badRequest
	}
	issued := s.now()
	expires := issued.Add(time.Duration(request.Spec.ExpirationSeconds) * time.Second)
	token := ClusterToken(s.issuer, Subject(name), request.Spec.Audiences, issued, expires)
	s.lastToken = token
	answer, _ := json.Marshal(map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest",
		"status": map[string]string{"token": token, "expirationTimestamp": expires.Format(time.RFC3339)},
	})
	return http.StatusCreated, string(answer)
}

func serviceAccountJSON(name string) string {
	account, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]string{"name": name, "namespace": "cipher-azure"}})
	return string(account)
}
