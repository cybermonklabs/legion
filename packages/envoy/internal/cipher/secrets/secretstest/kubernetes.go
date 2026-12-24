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

const (
	ServiceAccountsPath = "/api/v1/namespaces/cipher-azure/serviceaccounts"
	ExchangeAudience    = "api://AzureADTokenExchange"
)

const (
	PodToken = "do-not-print-this-pod-token"
	FilesDir = "do-not-print-this-path"
)

const (
	unauthorized = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`
	notFound     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`
	conflict     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"AlreadyExists","code":409}`
	badRequest   = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"BadRequest","code":400}`
)

func Subject(name string) string { return "system:serviceaccount:cipher-azure:" + name }

func UnsignedJWT(payload []byte) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c2lnbmF0dXJl"
}

func ClusterToken(issuer, subject string, audiences []string, issued, expires time.Time) string {
	payload, _ := json.Marshal(map[string]any{"iss": issuer, "sub": subject, "aud": audiences, "exp": expires.Unix(), "iat": issued.Unix()})
	return UnsignedJWT(payload)
}

type Call struct {
	Method string
	Path   string
	Body   any
	Status int
}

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

type KubernetesOptions struct {
	Issuer string
	Now    func() time.Time
}

type Kubernetes struct {
	Address, Host, Port string
	TokenFile, CAFile   string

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

func (s *Kubernetes) Hold(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[name] = true
}

func (s *Kubernetes) ConflictOnCreate(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflicts[name] = true
}

func (s *Kubernetes) AnswerTokenRequests(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenStatus, s.tokenAnswer = status, body
}

func (s *Kubernetes) Recorded() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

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
