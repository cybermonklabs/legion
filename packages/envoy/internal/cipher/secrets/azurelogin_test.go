package secrets_test

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const azureLoginValue = `{"tenant_id":"tenant-id","client_id":"client-id"}`

func azureProjectedToken(payload string) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".c2lnbmF0dXJl"
}

func TestAzureLoginMintReleasesTheCurrentProjectedToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	minter := secrets.AzureLogin{
		TokenFile:  file,
		SecretName: "AZURE_LOGIN",
		Now:        func() time.Time { return time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC) },
	}
	for _, row := range []struct{ claims, expiry string }{
		{`{"exp":1793754000}`, "2026-11-04T01:00:00Z"},
		{`{"exp":1793757600}`, "2026-11-04T02:00:00Z"},
	} {
		token := azureProjectedToken(row.claims)
		if err := os.WriteFile(file, []byte("\n "+token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		minted, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", HumanTier: true, Value: azureLoginValue})
		if err != nil {
			t.Fatalf("Mint: %v", err)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(minted.Value), &got); err != nil {
			t.Fatalf("Mint returned invalid JSON: %v", err)
		}
		if len(got) != 4 || got["tenant_id"] != "tenant-id" || got["client_id"] != "client-id" || got["federated_token"] != token || got["expires_at"] != row.expiry {
			t.Fatal("Mint did not return the stored identity, the current projected token and its JWT expiry")
		}
		// The minted expiry is the projected token's own, which is what the airlock's proxy
		// mints again five minutes before.
		if got := minted.Expires.UTC().Format(time.RFC3339); got != row.expiry {
			t.Errorf("Mint's expiry = %s, want the projected token's own %s", got, row.expiry)
		}
	}
}

func TestAzureLoginMintRefusesMalformedStoredIdentities(t *testing.T) {
	for _, value := range []string{
		"stored-credential-must-not-leak", "null", "[]", `{`, `{}`, `{"tenant_id":"tenant-id"}`,
		`{"client_id":"client-id"}`, `{"tenant_id":" ","client_id":"client-id"}`,
		`{"tenant_id":"tenant-id","client_id":" "}`, `{"tenant_id":123,"client_id":"client-id"}`,
	} {
		got, err := (secrets.AzureLogin{SecretName: "AZURE_LOGIN"}).Mint(t.Context(), secrets.MintRequest{Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", HumanTier: true, Value: value})
		if got.Value != "" || secrets.MintErrorClass(err) != "stored-value" {
			t.Fatalf("Mint of malformed identity returned class %s, value present %t; want stored-value and no value", secrets.MintErrorClass(err), got.Value != "")
		}
		if strings.Contains(err.Error(), "stored-credential-must-not-leak") {
			t.Fatal("Mint error disclosed the stored value")
		}
	}
}

func TestAzureLoginMintRefusesUnreadableProjectedTokens(t *testing.T) {
	for _, file := range []string{filepath.Join(t.TempDir(), "do-not-print-this-token"), t.TempDir()} {
		got, err := (secrets.AzureLogin{TokenFile: file, SecretName: "AZURE_LOGIN"}).Mint(t.Context(), secrets.MintRequest{Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", HumanTier: true, Value: azureLoginValue})
		if got.Value != "" || secrets.MintErrorClass(err) != "upstream" {
			t.Fatalf("Mint of unreadable file returned class %s, value present %t; want upstream and no value", secrets.MintErrorClass(err), got.Value != "")
		}
		if strings.Contains(err.Error(), "do-not-print-this-token") {
			t.Fatal("Mint error disclosed the token file's path")
		}
	}
}

func TestAzureLoginMintRefusesInvalidOrExpiredProjectedTokensWithoutDisclosingThem(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	for name, token := range map[string]string{
		"empty":             "",
		"whitespace":        " \n ",
		"not a JWT":         "do-not-print-this-token",
		"invalid base64":    "header.@@do-not-print-this-token.signature",
		"invalid JSON":      azureProjectedToken(`{"exp":"do-not-print-this-token"`),
		"no signature":      "header.eyJleHAiOjE3OTM3NTQwMDB9.",
		"extra segment":     "header.eyJleHAiOjE3OTM3NTQwMDB9.signature.extra",
		"no expiry":         azureProjectedToken(`{"sub":"do-not-print-this-token"}`),
		"null expiry":       azureProjectedToken(`{"exp":null}`),
		"string expiry":     azureProjectedToken(`{"exp":"1793754000"}`),
		"fractional expiry": azureProjectedToken(`{"exp":1793754000.5}`),
		"past expiry":       azureProjectedToken(`{"exp":1793750399}`),
		"at expiry":         azureProjectedToken(`{"exp":1793750400}`),
		"negative expiry":   azureProjectedToken(`{"exp":-1}`),
		"unencodable date":  azureProjectedToken(`{"exp":9223372036854775807}`),
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := (secrets.AzureLogin{TokenFile: file, SecretName: "AZURE_LOGIN", Now: func() time.Time { return now }}).Mint(t.Context(), secrets.MintRequest{Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", HumanTier: true, Value: azureLoginValue})
			if got.Value != "" || secrets.MintErrorClass(err) != "upstream" {
				t.Fatalf("Mint returned class %s, value present %t; want upstream and no value", secrets.MintErrorClass(err), got.Value != "")
			}
			if strings.Contains(err.Error(), "do-not-print-this-token") || (strings.TrimSpace(token) != "" && strings.Contains(err.Error(), token)) {
				t.Fatal("Mint error disclosed the projected token")
			}
		})
	}
}

// TestAzureLoginMintRequiresTheConfiguredHumanTierSecret: the projected token is released only for
// the stored secret BROKER_AZURE_LOGIN_SECRET names, held human tier; while that setting is empty,
// or for a request that names no secret, it is released to nobody. The minter compares that
// setting with the stored secret the value was read from (MintRequest.Source), so a profile of the
// configured secret under a name of its own releases it too, at human tier alone. Every other
// secret mints its own ServiceAccount's token instead:
// TestTheOldSecretKeepsTheProjectedTokenWhileItsSettingIsSet and
// TestAnUppercaseAzureSecretIsRefused show that none of them gets the projected token.
func TestAzureLoginMintRequiresTheConfiguredHumanTierSecret(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	token := azureProjectedToken(`{"exp":4102444800}`)
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, configured, requested, source string
		human, allowed                      bool
	}{
		{"disabled by default", "", "AZURE_LOGIN", "AZURE_LOGIN", true, false},
		{"configured agent secret", "AZURE_LOGIN", "AZURE_LOGIN", "AZURE_LOGIN", false, false},
		{"missing name", "AZURE_LOGIN", "", "", true, false},
		{"configured human secret", "AZURE_LOGIN", "AZURE_LOGIN", "AZURE_LOGIN", true, true},
		{"a human profile of the configured secret", "AZURE_LOGIN", "AZURE_LOGIN_PROXIED", "AZURE_LOGIN", true, true},
		{"an agent profile of the configured secret", "AZURE_LOGIN", "AZURE_LOGIN_PROXIED", "AZURE_LOGIN", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted, err := (secrets.AzureLogin{TokenFile: file, SecretName: row.configured}).Mint(t.Context(), secrets.MintRequest{
				Name: row.requested, Source: row.source, HumanTier: row.human, Value: azureLoginValue,
			})
			if row.allowed {
				var got map[string]string
				if err != nil || json.Unmarshal([]byte(minted.Value), &got) != nil || got["federated_token"] != token {
					t.Fatalf("Mint = %v; want the projected token released", err)
				}
			} else if minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
				t.Fatalf("Mint returned class %s, value present %t; want refused and no value", secrets.MintErrorClass(err), minted.Value != "")
			}
		})
	}
}

// The TokenRequest fixtures: the path of the ServiceAccounts in cipher-azure, the audience of
// Entra's federated sign-in, the issuer the stand-in cluster signs its tokens as, and the issuer
// of another cluster.
const (
	serviceAccountsPath   = "/api/v1/namespaces/cipher-azure/serviceaccounts"
	azureExchangeAudience = "api://AzureADTokenExchange"
	azureClusterIssuer    = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/cipher"
	azureOtherIssuer      = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/other"
)

// kubernetesNow is the stand-in cluster's clock, and the minter's in each test below: every token
// the stand-in answers starts at it and lives the seconds its TokenRequest asks for, so a token of
// the hour a mint asks for expires at kubernetesExpiry.
var kubernetesNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const kubernetesExpiry = "2026-12-01T10:00:00Z"

// azureSubject is the subject of a token of the ServiceAccount name in cipher-azure.
func azureSubject(name string) string { return "system:serviceaccount:cipher-azure:" + name }

// clusterToken is an unsigned JWT with the claims a cluster's ServiceAccount token carries, which
// is all the minter and the stand-in Microsoft read of it.
func clusterToken(issuer, subject string, audiences []string, expires time.Time) string {
	payload, _ := json.Marshal(map[string]any{"iss": issuer, "sub": subject, "aud": audiences, "exp": expires.Unix(), "iat": kubernetesNow.Unix()})
	return azureProjectedToken(string(payload))
}

// azureProjectedTokenFile writes the broker's projected token, good until 2100, to a file of its
// own, and answers the file and the token.
func azureProjectedTokenFile(t *testing.T) (string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	token := azureProjectedToken(`{"exp":4102444800,"sub":"system:serviceaccount:cipher:cipherd"}`)
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return file, token
}

// kubernetesCall is one request the stand-in cluster got: its method, its path, its body decoded
// as JSON (nil for none, and for a body that is no JSON) and the status the stand-in answered.
type kubernetesCall struct {
	Method string
	Path   string
	Body   any
	Status int
}

// The stand-in cluster's refusals, as the Kubernetes API words them.
const (
	kubernetesUnauthorized = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`
	kubernetesNotFound     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`
	kubernetesConflict     = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"AlreadyExists","code":409}`
	kubernetesBadRequest   = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"BadRequest","code":400}`
)

// kubernetesStand is a stand-in of the cluster's API, reached as a pod reaches it (api): at the
// address in KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT, over TLS that its CA file
// signs, with the pod's token from its token file. It holds the ServiceAccounts of cipher-azure
// and serves the three calls a TokenRequest mint makes: the GET of an account (404 for one it does
// not hold); its create (409 for a name in conflicts, as another replica's create that came
// first, after which it holds the account); and its TokenRequest, which it answers with a token
// of that account signed as issuer, for the audiences asked, living the seconds asked from
// kubernetesNow, or with tokenStatus and tokenAnswer when tokenStatus is set. It refuses a request
// that does not carry the pod's token, answers any other request 400, and records every request
// in order, refused ones too.
type kubernetesStand struct {
	api      *secrets.KubernetesAPI
	podToken string

	mu          sync.Mutex
	issuer      string
	accounts    map[string]bool
	conflicts   map[string]bool
	tokenStatus int
	tokenAnswer string
	calls       []kubernetesCall
	lastToken   string
}

func newKubernetesStand(t *testing.T) *kubernetesStand {
	t.Helper()
	s := &kubernetesStand{podToken: "do-not-print-this-pod-token", issuer: azureClusterIssuer, accounts: map[string]bool{}, conflicts: map[string]bool{}}
	server := httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	dir := filepath.Join(t.TempDir(), "do-not-print-this-path")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile, caFile := filepath.Join(dir, "token"), filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(tokenFile, []byte(s.podToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s.api = &secrets.KubernetesAPI{
		Getenv: func(key string) string {
			switch key {
			case "KUBERNETES_SERVICE_HOST":
				return host
			case "KUBERNETES_SERVICE_PORT":
				return port
			}
			return ""
		},
		TokenFile: tokenFile,
		CAFile:    caFile,
	}
	return s
}

// set changes what the stand-in holds or answers.
func (s *kubernetesStand) set(change func(*kubernetesStand)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// recorded is every request the stand-in got, in order.
func (s *kubernetesStand) recorded() []kubernetesCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// lastIssued is the last token the stand-in answered a TokenRequest with, "" before the first.
func (s *kubernetesStand) lastIssued() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastToken
}

func (s *kubernetesStand) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body any
	if json.Unmarshal(raw, &body) != nil {
		body = nil
	}
	s.mu.Lock()
	status, answer := s.answer(r, raw)
	s.calls = append(s.calls, kubernetesCall{Method: r.Method, Path: r.URL.Path, Body: body, Status: status})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

// answer is the stand-in's status and body for one request whose body is raw, with s.mu held.
func (s *kubernetesStand) answer(r *http.Request, raw []byte) (int, string) {
	if r.Header.Get("Authorization") != "Bearer "+s.podToken {
		return http.StatusUnauthorized, kubernetesUnauthorized
	}
	if r.Method == http.MethodPost && r.URL.Path == serviceAccountsPath {
		return s.create(raw)
	}
	rest, under := strings.CutPrefix(r.URL.Path, serviceAccountsPath+"/")
	name, token := strings.CutSuffix(rest, "/token")
	switch {
	case !under || name == "" || strings.Contains(name, "/"):
	case r.Method == http.MethodGet && !token:
		if s.accounts[name] {
			return http.StatusOK, serviceAccountJSON(name)
		}
		return http.StatusNotFound, kubernetesNotFound
	case r.Method == http.MethodPost && token:
		return s.token(name, raw)
	}
	return http.StatusBadRequest, kubernetesBadRequest
}

// create is the stand-in's answer to the create of the ServiceAccount raw names, with s.mu held.
func (s *kubernetesStand) create(raw []byte) (int, string) {
	var account struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &account) != nil || account.Metadata.Name == "" {
		return http.StatusBadRequest, kubernetesBadRequest
	}
	name := account.Metadata.Name
	if s.conflicts[name] || s.accounts[name] {
		s.accounts[name] = true
		return http.StatusConflict, kubernetesConflict
	}
	s.accounts[name] = true
	return http.StatusCreated, serviceAccountJSON(name)
}

// token is the stand-in's answer to the TokenRequest raw for the ServiceAccount name, with s.mu
// held.
func (s *kubernetesStand) token(name string, raw []byte) (int, string) {
	if s.tokenStatus != 0 {
		return s.tokenStatus, s.tokenAnswer
	}
	if !s.accounts[name] {
		return http.StatusNotFound, kubernetesNotFound
	}
	var request struct {
		Spec struct {
			Audiences         []string `json:"audiences"`
			ExpirationSeconds int64    `json:"expirationSeconds"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return http.StatusBadRequest, kubernetesBadRequest
	}
	expires := kubernetesNow.Add(time.Duration(request.Spec.ExpirationSeconds) * time.Second)
	token := clusterToken(s.issuer, azureSubject(name), request.Spec.Audiences, expires)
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

// getAccount, createAccount and requestToken are the three calls a TokenRequest mint makes for the
// ServiceAccount name, with the bodies the contract names, as the stand-in records them with the
// status it answered.
func getAccount(name string, status int) kubernetesCall {
	return kubernetesCall{Method: http.MethodGet, Path: serviceAccountsPath + "/" + name, Status: status}
}

func createAccount(name string, status int) kubernetesCall {
	return kubernetesCall{Method: http.MethodPost, Path: serviceAccountsPath, Status: status, Body: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": name, "namespace": "cipher-azure"},
	}}
}

func requestToken(name string) kubernetesCall {
	return kubernetesCall{Method: http.MethodPost, Path: serviceAccountsPath + "/" + name + "/token", Status: http.StatusCreated, Body: map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest",
		"spec": map[string]any{"audiences": []any{azureExchangeAudience}, "expirationSeconds": float64(3600)},
	}}
}

// tokenRequestMinter is the minter cmd/cipherd builds, with AZURE_ADMIN the secret
// BROKER_AZURE_LOGIN_SECRET names and its projected token in file, against cluster, on the
// stand-in's clock.
func tokenRequestMinter(file string, cluster *kubernetesStand) secrets.AzureLogin {
	return secrets.AzureLogin{
		TokenFile:  file,
		SecretName: "AZURE_ADMIN",
		Issuer:     azureClusterIssuer,
		Kubernetes: cluster.api,
		Now:        func() time.Time { return kubernetesNow },
	}
}

// azureRequest is a release of name, a profile of source where the two differ, whose stored
// identity names clientID.
func azureRequest(name, source string, human bool, clientID string) secrets.MintRequest {
	return secrets.MintRequest{Name: name, Source: source, Type: "azure-login", HumanTier: human, Value: `{"tenant_id":"tenant-id","client_id":"` + clientID + `"}`}
}

// azureRelease is the released document's fields, failing the test unless it is a JSON object of
// strings.
func azureRelease(t *testing.T, minted secrets.Minted) map[string]string {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(minted.Value), &got); err != nil {
		t.Fatalf("Mint returned invalid JSON: %v", err)
	}
	return got
}

// federatedClaims are the claims of a token the stand-in cluster answered.
type federatedClaims struct {
	Issuer   string   `json:"iss"`
	Subject  string   `json:"sub"`
	Audience []string `json:"aud"`
}

func tokenClaims(t *testing.T, token string) federatedClaims {
	t.Helper()
	segments := strings.Split(token, ".")
	if len(segments) != 3 {
		t.Fatal("the released federated token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	var claims federatedClaims
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		t.Fatal("the released federated token's payload does not decode")
	}
	return claims
}

// federatedCredential is the one federated credential an Entra identity trusts: a token's issuer,
// subject and audience.
type federatedCredential struct{ issuer, subject, audience string }

// microsoftStand is a stand-in of Entra's token endpoint for a federated sign-in: each client id
// it holds trusts one federated credential, and an exchange of a client assertion for that client
// is answered 200, where Entra answers an access token, only when the assertion's iss and sub are
// exactly the credential's and its aud holds the credential's audience, else 400. It reads the
// assertion's claims without its signature, which Entra checks against the issuer's keys first;
// the stand-in cluster signs nothing.
type microsoftStand struct {
	server     *httptest.Server
	identities map[string]federatedCredential
}

func newMicrosoftStand(t *testing.T, identities map[string]federatedCredential) *microsoftStand {
	t.Helper()
	s := &microsoftStand{identities: identities}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "client_credentials" ||
			r.PostForm.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" ||
			!s.trusts(r.PostForm.Get("client_id"), r.PostForm.Get("client_assertion")) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		_, _ = io.WriteString(w, `{"token_type":"Bearer","expires_in":3599}`)
	}))
	t.Cleanup(s.server.Close)
	return s
}

// trusts reports whether the credential clientID trusts matches assertion's claims.
func (s *microsoftStand) trusts(clientID, assertion string) bool {
	credential, held := s.identities[clientID]
	segments := strings.Split(assertion, ".")
	if !held || len(segments) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	var claims struct {
		Issuer   string          `json:"iss"`
		Subject  string          `json:"sub"`
		Audience json.RawMessage `json:"aud"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return false
	}
	var audiences []string
	if json.Unmarshal(claims.Audience, &audiences) != nil {
		var one string
		if json.Unmarshal(claims.Audience, &one) != nil {
			return false
		}
		audiences = []string{one}
	}
	return claims.Issuer == credential.issuer && claims.Subject == credential.subject && slices.Contains(audiences, credential.audience)
}

// answers reports whether the stand-in answers an exchange of assertion for clientID with an
// access token.
func (s *microsoftStand) answers(t *testing.T, clientID, assertion string) bool {
	t.Helper()
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {clientID},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
		"scope":                 {"https://management.azure.com/.default"},
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.server.URL+"/tenant-id/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.server.Client().Do(request)
	if err != nil {
		t.Fatalf("exchange at the stand-in Microsoft: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode == http.StatusOK
}

// azureIdentities are the two Entra identities of the tests below, each trusting the token of its
// own secret's ServiceAccount alone.
func azureIdentities() map[string]federatedCredential {
	return map[string]federatedCredential{
		"client-read":  {azureClusterIssuer, azureSubject("azure.theorem.read"), azureExchangeAudience},
		"client-probe": {azureClusterIssuer, azureSubject("azure.example.probe"), azureExchangeAudience},
	}
}

// TestTheStandInTrustsOnlyItsSubject: the stand-in Microsoft answers a client's exchange only for
// a token whose issuer, subject and audience are that client's federated credential, as Entra
// does, so a token it answers below signs in to its own secret's identity and to no other.
func TestTheStandInTrustsOnlyItsSubject(t *testing.T) {
	microsoft := newMicrosoftStand(t, azureIdentities())
	expires := kubernetesNow.Add(time.Hour)
	exchange := []string{azureExchangeAudience}
	for _, row := range []struct {
		name, client, token string
		answered            bool
	}{
		{"its own subject", "client-read", clusterToken(azureClusterIssuer, azureSubject("azure.theorem.read"), exchange, expires), true},
		{"the other client's own subject", "client-probe", clusterToken(azureClusterIssuer, azureSubject("azure.example.probe"), exchange, expires), true},
		{"another subject", "client-read", clusterToken(azureClusterIssuer, azureSubject("azure.example.probe"), exchange, expires), false},
		{"a subject that only starts as its own", "client-read", clusterToken(azureClusterIssuer, azureSubject("azure.theorem.read.other"), exchange, expires), false},
		{"another issuer", "client-read", clusterToken(azureOtherIssuer, azureSubject("azure.theorem.read"), exchange, expires), false},
		{"another audience", "client-read", clusterToken(azureClusterIssuer, azureSubject("azure.theorem.read"), []string{"api://another-audience"}, expires), false},
		{"a client that trusts nothing", "client-unknown", clusterToken(azureClusterIssuer, azureSubject("azure.theorem.read"), exchange, expires), false},
		{"no JWT", "client-read", "not-a-jwt", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := microsoft.answers(t, row.client, row.token); got != row.answered {
				t.Fatalf("the stand-in answered the exchange: %t; want %t", got, row.answered)
			}
		})
	}
}

// TestEachAzureSecretMintsItsOwnSubject: an azure-login secret that BROKER_AZURE_LOGIN_SECRET does
// not name mints a token of its own ServiceAccount, named as the stored secret, at either tier,
// and a profile of it under another name mints its source's. Each release holds the four fields
// tenant_id, client_id, federated_token and expires_at, with the stored identity; its token is for
// Entra's exchange audience and lives the hour the TokenRequest asks for; and it signs in to its
// own secret's identity and not to the other secret's.
func TestEachAzureSecretMintsItsOwnSubject(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	microsoft := newMicrosoftStand(t, azureIdentities())
	minter := tokenRequestMinter(file, cluster)
	for _, row := range []struct {
		name, source        string
		human               bool
		client, otherClient string
	}{
		{"azure.theorem.read", "azure.theorem.read", true, "client-read", "client-probe"},
		{"azure.example.probe", "azure.example.probe", false, "client-probe", "client-read"},
		{"azure.example.probe.proxied", "azure.example.probe", false, "client-probe", "client-read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(cluster.recorded())
			minted, err := minter.Mint(t.Context(), azureRequest(row.name, row.source, row.human, row.client))
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			got := azureRelease(t, minted)
			if len(got) != 4 || got["tenant_id"] != "tenant-id" || got["client_id"] != row.client || got["expires_at"] != kubernetesExpiry {
				t.Fatalf("Mint released the fields %q with tenant_id %q, client_id %q and expires_at %q; want tenant_id, client_id, federated_token and expires_at alone, with tenant-id, %s and %s",
					slices.Sorted(maps.Keys(got)), got["tenant_id"], got["client_id"], got["expires_at"], row.client, kubernetesExpiry)
			}
			if got := minted.Expires.UTC().Format(time.RFC3339); got != kubernetesExpiry {
				t.Errorf("Mint's expiry = %s, want the TokenRequest's own %s", got, kubernetesExpiry)
			}
			token := got["federated_token"]
			if token == projected || token == "" || token != cluster.lastIssued() {
				t.Fatal("Mint did not release the token the cluster answered")
			}
			if claims := tokenClaims(t, token); claims.Subject != azureSubject(row.source) || !slices.Contains(claims.Audience, azureExchangeAudience) {
				t.Fatalf("the released token is for %q with the audiences %q; want %q for %s", claims.Subject, claims.Audience, azureSubject(row.source), azureExchangeAudience)
			}
			calls := cluster.recorded()
			for _, call := range calls[before:] {
				if call.Path != serviceAccountsPath && call.Path != serviceAccountsPath+"/"+row.source && call.Path != serviceAccountsPath+"/"+row.source+"/token" {
					t.Errorf("the mint called %s %s, which is no call for the ServiceAccount %s", call.Method, call.Path, row.source)
				}
			}
			if len(calls) == before || !reflect.DeepEqual(calls[len(calls)-1], requestToken(row.source)) {
				t.Fatalf("the mint called %+v; want it to end on the TokenRequest %+v", calls[before:], requestToken(row.source))
			}
			if !microsoft.answers(t, row.client, token) {
				t.Errorf("the stand-in Microsoft refused the token for its own secret's identity %s", row.client)
			}
			if microsoft.answers(t, row.otherClient, token) {
				t.Errorf("the stand-in Microsoft answered the token for the other secret's identity %s", row.otherClient)
			}
		})
	}
}

// TestTheOldSecretKeepsTheProjectedTokenWhileItsSettingIsSet: while BROKER_AZURE_LOGIN_SECRET is
// set, the secret it names, and a profile of that secret under another name, still release the
// projected file's token at human tier, and the cluster gets no call for them. No other secret
// gets that token, not even through a profile named as the configured secret: each mints its own
// ServiceAccount's token.
func TestTheOldSecretKeepsTheProjectedTokenWhileItsSettingIsSet(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	minter := tokenRequestMinter(file, cluster)
	for _, row := range []struct {
		name, requested, source string
		projected               bool
	}{
		{"the configured secret", "AZURE_ADMIN", "AZURE_ADMIN", true},
		{"a profile of it under another name", "AZURE_ADMIN_PROXIED", "AZURE_ADMIN", true},
		{"another secret", "azure.example.probe", "azure.example.probe", false},
		{"a profile of another secret named as the configured one", "AZURE_ADMIN", "azure.example.probe", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(cluster.recorded())
			minted, err := minter.Mint(t.Context(), secrets.MintRequest{Name: row.requested, Source: row.source, Type: "azure-login", HumanTier: true, Value: azureLoginValue})
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			token := azureRelease(t, minted)["federated_token"]
			if row.projected {
				if token != projected {
					t.Error("Mint did not release the projected file's token")
				}
				if calls := cluster.recorded()[before:]; len(calls) != 0 {
					t.Errorf("the mint called the cluster %+v; want no call", calls)
				}
				return
			}
			if token == projected {
				t.Fatal("Mint released the projected file's token to another secret")
			}
			if token == "" || token != cluster.lastIssued() || tokenClaims(t, token).Subject != azureSubject("azure.example.probe") {
				t.Fatal("Mint did not release the token of azure.example.probe's own ServiceAccount")
			}
		})
	}
}

// TestAServiceAccountIsMadeAtTheFirstMint: a secret's first mint finds no ServiceAccount, makes it
// in cipher-azure and asks for its token; a later mint of that secret finds it and makes nothing;
// and a create that another replica's create came before (409) goes on to the token. Each mint
// releases the token the cluster answered, and the cluster gets no call of any other kind.
func TestAServiceAccountIsMadeAtTheFirstMint(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	minter := tokenRequestMinter(file, cluster)
	mint := func(name string, want ...kubernetesCall) {
		t.Helper()
		before := len(cluster.recorded())
		minted, err := minter.Mint(t.Context(), azureRequest(name, name, false, "client-id"))
		if err != nil {
			t.Fatalf("Mint of %s: %v", name, err)
		}
		if calls := cluster.recorded()[before:]; !reflect.DeepEqual(calls, want) {
			t.Fatalf("the mint of %s called %+v; want %+v", name, calls, want)
		}
		if got := azureRelease(t, minted)["federated_token"]; got == "" || got != cluster.lastIssued() {
			t.Fatalf("the mint of %s did not release the token the cluster answered", name)
		}
	}
	mint("azure.example.probe",
		getAccount("azure.example.probe", http.StatusNotFound),
		createAccount("azure.example.probe", http.StatusCreated),
		requestToken("azure.example.probe"))
	mint("azure.example.probe",
		getAccount("azure.example.probe", http.StatusOK),
		requestToken("azure.example.probe"))
	cluster.set(func(s *kubernetesStand) { s.conflicts["azure.theorem.read"] = true })
	mint("azure.theorem.read",
		getAccount("azure.theorem.read", http.StatusNotFound),
		createAccount("azure.theorem.read", http.StatusConflict),
		requestToken("azure.theorem.read"))
	if calls := cluster.recorded(); len(calls) != 8 {
		t.Fatalf("the cluster got %d calls, %+v; want the 8 of the three mints alone", len(calls), calls)
	}
}

// TestAnUppercaseAzureSecretIsRefused: a secret whose stored name is no ServiceAccount name (a
// DNS-1123 subdomain of at most 253 characters), such as OTHER_LOGIN, is refused at human tier
// too, and the cluster gets no call for it; a dotted name of exactly 253 characters mints.
func TestAnUppercaseAzureSecretIsRefused(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	minter := tokenRequestMinter(file, cluster)
	for _, row := range []struct{ name, secret string }{
		{"an uppercase name", "OTHER_LOGIN"},
		{"an empty name", ""},
		{"an underscore", "under_score"},
		{"a leading hyphen", "-leading"},
		{"a trailing dot", "trailing."},
		{"an empty label", "a..b"},
		{"254 characters", strings.Repeat("a", 254)},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted, err := minter.Mint(t.Context(), azureRequest(row.secret, row.secret, true, "client-id"))
			if minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
				t.Fatalf("Mint returned class %s, value present %t; want refused and no value", secrets.MintErrorClass(err), minted.Value != "")
			}
			if calls := cluster.recorded(); len(calls) != 0 {
				t.Fatalf("the refused mint called the cluster %+v; want no call", calls)
			}
		})
	}
	t.Run("253 characters", func(t *testing.T) {
		name := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
		if len(name) != 253 {
			t.Fatalf("the name has %d characters; want 253", len(name))
		}
		minted, err := minter.Mint(t.Context(), azureRequest(name, name, true, "client-id"))
		if err != nil {
			t.Fatalf("Mint: %v", err)
		}
		if token := azureRelease(t, minted)["federated_token"]; token == "" || tokenClaims(t, token).Subject != azureSubject(name) {
			t.Fatal("Mint did not release the token of the name's own ServiceAccount")
		}
		want := []kubernetesCall{getAccount(name, http.StatusNotFound), createAccount(name, http.StatusCreated), requestToken(name)}
		if calls := cluster.recorded(); !reflect.DeepEqual(calls, want) {
			t.Fatalf("the mint called %+v; want %+v", calls, want)
		}
	})
}

// TestATokenOfAnotherIssuerIsRefused: a token the cluster answers whose iss claim is not exactly
// BROKER_AZURE_ISSUER releases nothing, and the refusal does not quote the token; the same mint
// releases the token when the cluster signs as that issuer.
func TestATokenOfAnotherIssuerIsRefused(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	for _, row := range []struct {
		name, issuer string
		released     bool
	}{
		{"another cluster's issuer", azureOtherIssuer, false},
		{"the issuer with a trailing slash", azureClusterIssuer + "/", false},
		{"the issuer over http", "http://" + strings.TrimPrefix(azureClusterIssuer, "https://"), false},
		{"the configured issuer", azureClusterIssuer, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := newKubernetesStand(t)
			cluster.set(func(s *kubernetesStand) { s.issuer = row.issuer })
			minted, err := tokenRequestMinter(file, cluster).Mint(t.Context(), azureRequest("azure.example.probe", "azure.example.probe", false, "client-id"))
			issued := cluster.lastIssued()
			if row.released {
				if err != nil {
					t.Fatalf("Mint: %v", err)
				}
				if issued == "" || azureRelease(t, minted)["federated_token"] != issued {
					t.Fatal("Mint did not release the token the cluster answered")
				}
				return
			}
			if issued == "" {
				t.Fatalf("the cluster answered no token (class %s); want the mint to reach the TokenRequest", secrets.MintErrorClass(err))
			}
			if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" {
				t.Fatalf("Mint returned class %s, value present %t; want upstream and no value", secrets.MintErrorClass(err), minted.Value != "")
			}
			if strings.Contains(err.Error(), issued) {
				t.Fatal("Mint error quoted the token the cluster answered")
			}
		})
	}
}

// TestNoAzureSecretMintsWhileTheIssuerIsUnset: with BROKER_AZURE_ISSUER empty, a secret that would
// mint its own ServiceAccount's token is refused at either tier, and the cluster gets no call;
// the secret BROKER_AZURE_LOGIN_SECRET names still releases the projected file's token.
func TestNoAzureSecretMintsWhileTheIssuerIsUnset(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	minter := tokenRequestMinter(file, cluster)
	minter.Issuer = ""
	for _, human := range []bool{false, true} {
		minted, err := minter.Mint(t.Context(), azureRequest("azure.example.probe", "azure.example.probe", human, "client-id"))
		if minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
			t.Fatalf("Mint at human tier %t returned class %s, value present %t; want refused and no value", human, secrets.MintErrorClass(err), minted.Value != "")
		}
	}
	if calls := cluster.recorded(); len(calls) != 0 {
		t.Fatalf("the refused mints called the cluster %+v; want no call", calls)
	}
	minted, err := minter.Mint(t.Context(), secrets.MintRequest{Name: "AZURE_ADMIN", Source: "AZURE_ADMIN", Type: "azure-login", HumanTier: true, Value: azureLoginValue})
	if err != nil {
		t.Fatalf("Mint of the configured secret: %v", err)
	}
	if azureRelease(t, minted)["federated_token"] != projected {
		t.Fatal("Mint of the configured secret did not release the projected file's token")
	}
}

// TestAzureTokenRequestErrorsQuoteNoTokenOrPath: a TokenRequest mint that cannot reach the cluster
// as the pod does - no address in the environment, a pod token file that is unreadable or empty,
// a CA file that is unreadable or holds no certificate - fails upstream with no call, and a
// TokenRequest the cluster answers 500 fails upstream. No error quotes a file's path, the pod's
// token or the cluster's answer.
func TestAzureTokenRequestErrorsQuoteNoTokenOrPath(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	dir := filepath.Dir(cluster.api.TokenFile)
	emptyToken, noCertificate := filepath.Join(dir, "empty-token"), filepath.Join(dir, "no-certificate.crt")
	if err := os.WriteFile(emptyToken, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noCertificate, []byte("no certificate here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mint := func(t *testing.T, api *secrets.KubernetesAPI) error {
		t.Helper()
		minter := tokenRequestMinter(file, cluster)
		minter.Kubernetes = api
		minted, err := minter.Mint(t.Context(), azureRequest("azure.example.probe", "azure.example.probe", false, "client-id"))
		if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" {
			t.Fatalf("Mint returned class %s, value present %t; want upstream and no value", secrets.MintErrorClass(err), minted.Value != "")
		}
		if strings.Contains(err.Error(), "do-not-print-this-path") || strings.Contains(err.Error(), cluster.podToken) {
			t.Fatal("Mint error quoted a file's path or the pod's token")
		}
		return err
	}
	unset := func(string) string { return "" }
	for _, row := range []struct {
		name string
		api  secrets.KubernetesAPI
	}{
		{"no address", secrets.KubernetesAPI{Getenv: unset, TokenFile: cluster.api.TokenFile, CAFile: cluster.api.CAFile}},
		{"an unreadable pod token file", secrets.KubernetesAPI{Getenv: cluster.api.Getenv, TokenFile: filepath.Join(dir, "missing-token"), CAFile: cluster.api.CAFile}},
		{"an empty pod token file", secrets.KubernetesAPI{Getenv: cluster.api.Getenv, TokenFile: emptyToken, CAFile: cluster.api.CAFile}},
		{"an unreadable CA file", secrets.KubernetesAPI{Getenv: cluster.api.Getenv, TokenFile: cluster.api.TokenFile, CAFile: filepath.Join(dir, "missing-ca.crt")}},
		{"a CA file holding no certificate", secrets.KubernetesAPI{Getenv: cluster.api.Getenv, TokenFile: cluster.api.TokenFile, CAFile: noCertificate}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mint(t, &row.api)
			if calls := cluster.recorded(); len(calls) != 0 {
				t.Fatalf("the failed mint called the cluster %+v; want no call", calls)
			}
		})
	}
	t.Run("a TokenRequest answered 500", func(t *testing.T) {
		answer := `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500,"message":"Bearer ` + cluster.podToken + `"}`
		cluster.set(func(s *kubernetesStand) { s.tokenStatus, s.tokenAnswer = http.StatusInternalServerError, answer })
		if err := mint(t, cluster.api); strings.Contains(err.Error(), answer) {
			t.Fatal("Mint error quoted the cluster's answer")
		}
		calls := cluster.recorded()
		if len(calls) == 0 || calls[len(calls)-1].Path != serviceAccountsPath+"/azure.example.probe/token" || calls[len(calls)-1].Status != http.StatusInternalServerError {
			t.Fatalf("the mint called %+v; want it to end on the TokenRequest the cluster answered 500", calls)
		}
	})
}

// Kubernetes's echoed ServiceAccount names are not rate-limit signals. A 429 is still upstream
// and rate_limited, even with no body; with no named wait its default minute is past the mint's
// retry budget, so it stops without sleeping.
func TestAzureKubernetesRateLimitsUseTheHTTPStatus(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		status                 int
		answer, class, outcome string
	}{
		{
			name: "a forbidden name containing ratelimit", status: http.StatusForbidden,
			answer: `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"serviceaccounts azure.example.ratelimit is forbidden","reason":"Forbidden","details":{"name":"azure.example.ratelimit","kind":"serviceaccounts"},"code":403}`,
			class:  "refused", outcome: "refused",
		},
		{
			name: "a Kubernetes rate limit", status: http.StatusTooManyRequests,
			answer: `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"TooManyRequests","code":429}`,
			class:  "upstream", outcome: "rate_limited",
		},
		{
			name: "a rate limit with no body", status: http.StatusTooManyRequests,
			class: "upstream", outcome: "rate_limited",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			file, _ := azureProjectedTokenFile(t)
			cluster := newKubernetesStand(t)
			const name = "azure.example.ratelimit"
			cluster.set(func(s *kubernetesStand) {
				s.accounts[name] = true
				s.tokenStatus, s.tokenAnswer = row.status, row.answer
			})
			retry, clock, registry := testRetry(atTheTop)
			minter := tokenRequestMinter(file, cluster)
			minter.Retry = retry
			minted, err := minter.Mint(t.Context(), azureRequest(name, name, false, "client-id"))
			if minted.Value != "" || secrets.MintErrorClass(err) != row.class || secrets.MintAttempts(err) != 1 {
				t.Fatalf("Mint returned class %s, value present %t, %d attempts; want %s, no value and one attempt", secrets.MintErrorClass(err), minted.Value != "", secrets.MintAttempts(err), row.class)
			}
			tokenCall := requestToken(name)
			tokenCall.Status = row.status
			want := []kubernetesCall{getAccount(name, http.StatusOK), tokenCall}
			if calls := cluster.recorded(); !reflect.DeepEqual(calls, want) {
				t.Fatalf("the mint called %+v; want %+v", calls, want)
			}
			if waits := clock.slept(); len(waits) != 0 {
				t.Fatalf("the mint waited %v; want no wait", waits)
			}
			samples := attemptSamples(registry)
			sample := `broker_mint_attempts_total{type="azure-login",outcome="` + row.outcome + `",attempt="1"} 1`
			if strings.Count(samples, "broker_mint_attempts_total{") != 2 ||
				!strings.Contains(samples, `broker_mint_attempts_total{type="azure-login",outcome="ok",attempt="1"} 1`+"\n") ||
				!strings.Contains(samples, sample+"\n") {
				t.Fatalf("the attempts counter holds\n%s\nwant the get's ok and the token request's sample %s alone", samples, sample)
			}
		})
	}
}

func TestReviewKubernetesNameDoesNotTurnARefusalIntoRateLimit(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t)
	cluster.set(func(s *kubernetesStand) {
		s.tokenStatus = http.StatusForbidden
		s.tokenAnswer = `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"serviceaccounts azure.example.ratelimit is forbidden","reason":"Forbidden","details":{"name":"azure.example.ratelimit","kind":"serviceaccounts"},"code":403}`
	})
	minted, err := tokenRequestMinter(file, cluster).Mint(t.Context(), azureRequest("azure.example.ratelimit", "azure.example.ratelimit", false, "client-id"))
	if got := secrets.MintErrorClass(err); got != "refused" || minted.Value != "" {
		t.Fatalf("a Kubernetes RBAC 403: class=%s, value present=%t, error=%v; want refused, not a rate limit", got, minted.Value != "", err)
	}
}
