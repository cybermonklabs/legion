package secrets_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets/secretstest"
)

const azureLoginValue = `{"tenant_id":"tenant-id","client_id":"client-id"}`

func azureProjectedToken(payload string) string {
	return secretstest.UnsignedJWT([]byte(payload))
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

const (
	azureClusterIssuer = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/cipher"
	azureOtherIssuer   = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/other"
)

var kubernetesNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const kubernetesExpiry = "2026-12-01T10:00:00Z"

func azureProjectedTokenFile(t *testing.T) (string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	token := azureProjectedToken(`{"exp":4102444800,"sub":"system:serviceaccount:cipher:cipherd"}`)
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return file, token
}

func newKubernetesStand(t *testing.T, issuer string) *secretstest.Kubernetes {
	t.Helper()
	return secretstest.NewKubernetes(t, secretstest.KubernetesOptions{Issuer: issuer, Now: func() time.Time { return kubernetesNow }})
}

func kubernetesAPI(cluster *secretstest.Kubernetes) *secrets.KubernetesAPI {
	return &secrets.KubernetesAPI{
		Getenv: func(key string) string {
			switch key {
			case "KUBERNETES_SERVICE_HOST":
				return cluster.Host
			case "KUBERNETES_SERVICE_PORT":
				return cluster.Port
			}
			return ""
		},
		TokenFile: cluster.TokenFile,
		CAFile:    cluster.CAFile,
	}
}

func tokenRequestMinter(file string, cluster *secretstest.Kubernetes) secrets.AzureLogin {
	return secrets.AzureLogin{
		TokenFile:  file,
		SecretName: "AZURE_ADMIN",
		Issuer:     azureClusterIssuer,
		Kubernetes: kubernetesAPI(cluster),
		Now:        func() time.Time { return kubernetesNow },
	}
}

func azureRequest(name, source string, human bool, clientID string) secrets.MintRequest {
	return secrets.MintRequest{Name: name, Source: source, Type: "azure-login", HumanTier: human, Value: `{"tenant_id":"tenant-id","client_id":"` + clientID + `"}`}
}

func azureRelease(t *testing.T, minted secrets.Minted) map[string]string {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(minted.Value), &got); err != nil {
		t.Fatalf("Mint returned invalid JSON: %v", err)
	}
	return got
}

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

type federatedCredential struct{ issuer, subject, audience string }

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

func azureIdentities() map[string]federatedCredential {
	return map[string]federatedCredential{
		"client-read":  {azureClusterIssuer, secretstest.Subject("azure.sample.read"), secretstest.ExchangeAudience},
		"client-probe": {azureClusterIssuer, secretstest.Subject("azure.example.probe"), secretstest.ExchangeAudience},
	}
}

func TestEachAzureSecretMintsItsOwnSubject(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
	microsoft := newMicrosoftStand(t, azureIdentities())
	minter := tokenRequestMinter(file, cluster)
	for _, row := range []struct {
		name, source        string
		human               bool
		client, otherClient string
	}{
		{"azure.sample.read", "azure.sample.read", true, "client-read", "client-probe"},
		{"azure.example.probe", "azure.example.probe", false, "client-probe", "client-read"},
		{"azure.example.probe.proxied", "azure.example.probe", false, "client-probe", "client-read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(cluster.Recorded())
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
			if token == projected || token == "" || token != cluster.LastIssued() {
				t.Fatal("Mint did not release the token the cluster answered")
			}
			if claims := tokenClaims(t, token); claims.Subject != secretstest.Subject(row.source) || !slices.Contains(claims.Audience, secretstest.ExchangeAudience) {
				t.Fatalf("the released token is for %q with the audiences %q; want %q for %s", claims.Subject, claims.Audience, secretstest.Subject(row.source), secretstest.ExchangeAudience)
			}
			calls := cluster.Recorded()
			for _, call := range calls[before:] {
				if call.Path != secretstest.ServiceAccountsPath && call.Path != secretstest.ServiceAccountsPath+"/"+row.source && call.Path != secretstest.ServiceAccountsPath+"/"+row.source+"/token" {
					t.Errorf("the mint called %s %s, which is no call for the ServiceAccount %s", call.Method, call.Path, row.source)
				}
			}
			if len(calls) == before || !reflect.DeepEqual(calls[len(calls)-1], secretstest.RequestToken(row.source)) {
				t.Fatalf("the mint called %+v; want it to end on the TokenRequest %+v", calls[before:], secretstest.RequestToken(row.source))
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

func TestTheOldSecretKeepsTheProjectedTokenWhileItsSettingIsSet(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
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
			before := len(cluster.Recorded())
			minted, err := minter.Mint(t.Context(), secrets.MintRequest{Name: row.requested, Source: row.source, Type: "azure-login", HumanTier: true, Value: azureLoginValue})
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			token := azureRelease(t, minted)["federated_token"]
			if row.projected {
				if token != projected {
					t.Error("Mint did not release the projected file's token")
				}
				if calls := cluster.Recorded()[before:]; len(calls) != 0 {
					t.Errorf("the mint called the cluster %+v; want no call", calls)
				}
				return
			}
			if token == projected {
				t.Fatal("Mint released the projected file's token to another secret")
			}
			if token == "" || token != cluster.LastIssued() || tokenClaims(t, token).Subject != secretstest.Subject("azure.example.probe") {
				t.Fatal("Mint did not release the token of azure.example.probe's own ServiceAccount")
			}
		})
	}
}

func TestAServiceAccountIsMadeAtTheFirstMint(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
	minter := tokenRequestMinter(file, cluster)
	mint := func(name string, want ...secretstest.Call) {
		t.Helper()
		before := len(cluster.Recorded())
		minted, err := minter.Mint(t.Context(), azureRequest(name, name, false, "client-id"))
		if err != nil {
			t.Fatalf("Mint of %s: %v", name, err)
		}
		if calls := cluster.Recorded()[before:]; !reflect.DeepEqual(calls, want) {
			t.Fatalf("the mint of %s called %+v; want %+v", name, calls, want)
		}
		if got := azureRelease(t, minted)["federated_token"]; got == "" || got != cluster.LastIssued() {
			t.Fatalf("the mint of %s did not release the token the cluster answered", name)
		}
	}
	mint("azure.example.probe",
		secretstest.GetAccount("azure.example.probe", http.StatusNotFound),
		secretstest.CreateAccount("azure.example.probe", http.StatusCreated),
		secretstest.RequestToken("azure.example.probe"))
	mint("azure.example.probe",
		secretstest.GetAccount("azure.example.probe", http.StatusOK),
		secretstest.RequestToken("azure.example.probe"))
	cluster.ConflictOnCreate("azure.sample.read")
	mint("azure.sample.read",
		secretstest.GetAccount("azure.sample.read", http.StatusNotFound),
		secretstest.CreateAccount("azure.sample.read", http.StatusConflict),
		secretstest.RequestToken("azure.sample.read"))
	if calls := cluster.Recorded(); len(calls) != 8 {
		t.Fatalf("the cluster got %d calls, %+v; want the 8 of the three mints alone", len(calls), calls)
	}
}

func TestAnUppercaseAzureSecretIsRefused(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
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
			if calls := cluster.Recorded(); len(calls) != 0 {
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
		if token := azureRelease(t, minted)["federated_token"]; token == "" || tokenClaims(t, token).Subject != secretstest.Subject(name) {
			t.Fatal("Mint did not release the token of the name's own ServiceAccount")
		}
		want := []secretstest.Call{secretstest.GetAccount(name, http.StatusNotFound), secretstest.CreateAccount(name, http.StatusCreated), secretstest.RequestToken(name)}
		if calls := cluster.Recorded(); !reflect.DeepEqual(calls, want) {
			t.Fatalf("the mint called %+v; want %+v", calls, want)
		}
	})
}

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
			cluster := newKubernetesStand(t, row.issuer)
			minted, err := tokenRequestMinter(file, cluster).Mint(t.Context(), azureRequest("azure.example.probe", "azure.example.probe", false, "client-id"))
			issued := cluster.LastIssued()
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

func TestNoAzureSecretMintsWhileTheIssuerIsUnset(t *testing.T) {
	file, projected := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
	minter := tokenRequestMinter(file, cluster)
	minter.Issuer = ""
	for _, human := range []bool{false, true} {
		minted, err := minter.Mint(t.Context(), azureRequest("azure.example.probe", "azure.example.probe", human, "client-id"))
		if minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
			t.Fatalf("Mint at human tier %t returned class %s, value present %t; want refused and no value", human, secrets.MintErrorClass(err), minted.Value != "")
		}
	}
	if calls := cluster.Recorded(); len(calls) != 0 {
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

func TestAzureTokenRequestErrorsQuoteNoTokenOrPath(t *testing.T) {
	file, _ := azureProjectedTokenFile(t)
	cluster := newKubernetesStand(t, azureClusterIssuer)
	api := kubernetesAPI(cluster)
	dir := filepath.Dir(cluster.TokenFile)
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
		if strings.Contains(err.Error(), secretstest.FilesDir) || strings.Contains(err.Error(), secretstest.PodToken) {
			t.Fatal("Mint error quoted a file's path or the pod's token")
		}
		return err
	}
	unset := func(string) string { return "" }
	for _, row := range []struct {
		name string
		api  secrets.KubernetesAPI
	}{
		{"no address", secrets.KubernetesAPI{Getenv: unset, TokenFile: cluster.TokenFile, CAFile: cluster.CAFile}},
		{"an unreadable pod token file", secrets.KubernetesAPI{Getenv: api.Getenv, TokenFile: filepath.Join(dir, "missing-token"), CAFile: cluster.CAFile}},
		{"an empty pod token file", secrets.KubernetesAPI{Getenv: api.Getenv, TokenFile: emptyToken, CAFile: cluster.CAFile}},
		{"an unreadable CA file", secrets.KubernetesAPI{Getenv: api.Getenv, TokenFile: cluster.TokenFile, CAFile: filepath.Join(dir, "missing-ca.crt")}},
		{"a CA file holding no certificate", secrets.KubernetesAPI{Getenv: api.Getenv, TokenFile: cluster.TokenFile, CAFile: noCertificate}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mint(t, &row.api)
			if calls := cluster.Recorded(); len(calls) != 0 {
				t.Fatalf("the failed mint called the cluster %+v; want no call", calls)
			}
		})
	}
	t.Run("a TokenRequest answered 500", func(t *testing.T) {
		answer := `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500,"message":"Bearer ` + secretstest.PodToken + `"}`
		cluster.AnswerTokenRequests(http.StatusInternalServerError, answer)
		if err := mint(t, api); strings.Contains(err.Error(), answer) {
			t.Fatal("Mint error quoted the cluster's answer")
		}
		calls := cluster.Recorded()
		if len(calls) == 0 || calls[len(calls)-1].Path != secretstest.ServiceAccountsPath+"/azure.example.probe/token" || calls[len(calls)-1].Status != http.StatusInternalServerError {
			t.Fatalf("the mint called %+v; want it to end on the TokenRequest the cluster answered 500", calls)
		}
	})
}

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
			cluster := newKubernetesStand(t, azureClusterIssuer)
			const name = "azure.example.ratelimit"
			cluster.Hold(name)
			cluster.AnswerTokenRequests(row.status, row.answer)
			retry, clock, registry := testRetry(atTheTop)
			minter := tokenRequestMinter(file, cluster)
			minter.Retry = retry
			minted, err := minter.Mint(t.Context(), azureRequest(name, name, false, "client-id"))
			if minted.Value != "" || secrets.MintErrorClass(err) != row.class || secrets.MintAttempts(err) != 1 {
				t.Fatalf("Mint returned class %s, value present %t, %d attempts; want %s, no value and one attempt", secrets.MintErrorClass(err), minted.Value != "", secrets.MintAttempts(err), row.class)
			}
			tokenCall := secretstest.RequestToken(name)
			tokenCall.Status = row.status
			want := []secretstest.Call{secretstest.GetAccount(name, http.StatusOK), tokenCall}
			if calls := cluster.Recorded(); !reflect.DeepEqual(calls, want) {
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
