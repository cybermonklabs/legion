package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testport"
)

const testAudience = "agent-secrets-vm"

type detectMetadata struct{ requests atomic.Int64 }

func startDetectMetadata(t *testing.T) *detectMetadata {
	t.Helper()
	m := &detectMetadata{}
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		m.requests.Add(1)
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/email" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("machine@example.iam.gserviceaccount.com"))
	})
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(base, "http://"))
	return m
}

func externalAccountFile(t *testing.T, sts, impersonation string) {
	t.Helper()
	dir := t.TempDir()
	subject := filepath.Join(dir, "subject")
	if err := os.WriteFile(subject, []byte("the.workload.credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"type":                              "external_account",
		"audience":                          "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/v",
		"subject_token_type":                "urn:ietf:params:oauth:token-type:jwt",
		"token_url":                         sts + "/v1/token",
		"service_account_impersonation_url": impersonation + "/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateAccessToken",
		"credential_source":                 map[string]any{"file": subject},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
}

func impersonationStandIn(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer not-a-secret-federated-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"status":"UNAUTHENTICATED"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"accessToken":"not-a-secret-robot-access-token","expireTime":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
	})
	return base, &calls
}

func accountIAM(t *testing.T) (string, func() (string, map[string]any)) {
	t.Helper()
	return iamGranting(t, "not-a-secret-robot-access-token")
}

func federationIAM(t *testing.T) (string, func() (string, map[string]any)) {
	t.Helper()
	return iamGranting(t, "not-a-secret-federated-access-token")
}

func iamGranting(t *testing.T, bearer string) (string, func() (string, map[string]any)) {
	t.Helper()
	var mu sync.Mutex
	var path string
	var request map[string]any
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path, request = r.URL.Path, readJSONBody(t, r)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"status":"PERMISSION_DENIED"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"robot-identity-token"}`))
	})
	return base, func() (string, map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		return path, request
	}
}

func renameKey(t *testing.T, path, from, to string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	value := object[from]
	delete(object, from)
	object[to] = value
	if data, err = json.Marshal(object); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func federatedExchange(t *testing.T) (string, func() url.Values) {
	t.Helper()
	var mu sync.Mutex
	var last url.Values
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the security token service read no form: %v", err)
		}
		mu.Lock()
		last = r.PostForm
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"not-a-secret-federated-access-token","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3600}`))
	})
	return base, func() url.Values {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

func checkExchange(t *testing.T, exchange url.Values, subject, subjectType string) {
	t.Helper()
	for field, want := range map[string]string{"subject_token": subject, "subject_token_type": subjectType, "scope": poolScope} {
		if got := exchange.Get(field); got != want {
			t.Errorf("the security token service was sent %s %q; want %q", field, got, want)
		}
	}
}

const (
	x509PoolProvider     = "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/x509"
	x509SubjectTokenType = "urn:ietf:params:oauth:token-type:mtls"
)

type x509Files struct {
	credential, config, cert, key string
	subjectToken                  string
}

func writeX509Credential(t *testing.T, dir, sts, impersonation string) x509Files {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "robot-machine"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	files := x509Files{
		credential: filepath.Join(dir, "credentials.json"), config: filepath.Join(dir, "certificate_config.json"),
		cert: filepath.Join(dir, "cert.pem"), key: filepath.Join(dir, "key.pem"),
	}
	subject, err := json.Marshal([]string{base64.StdEncoding.EncodeToString(der)})
	if err != nil {
		t.Fatal(err)
	}
	files.subjectToken = string(subject)
	config, err := json.Marshal(map[string]any{"cert_configs": map[string]any{"workload": map[string]any{"cert_path": files.cert, "key_path": files.key}}})
	if err != nil {
		t.Fatal(err)
	}
	credential, err := json.Marshal(map[string]any{
		"type":                              "external_account",
		"audience":                          x509PoolProvider,
		"subject_token_type":                x509SubjectTokenType,
		"token_url":                         sts + "/v1/token",
		"service_account_impersonation_url": impersonation + "/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateAccessToken",
		"credential_source":                 map[string]any{"certificate": map[string]any{"certificate_config_location": files.config}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{
		files.cert:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		files.key:        pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		files.config:     config,
		files.credential: credential,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func reasons(skipped []Skipped) []string {
	out := make([]string, len(skipped))
	for i, s := range skipped {
		out[i] = s.Reason
	}
	return out
}

func TestMachineIdentityIsFoundWithNoSetting(t *testing.T) {
	// Not parallel: t.Setenv of GOOGLE_APPLICATION_CREDENTIALS and GCE_METADATA_HOST, directly and through externalAccountFile and startDetectMetadata
	t.Run("external_account", func(t *testing.T) {
		sts, exchange := federatedExchange(t)
		impersonation, impersonated := impersonationStandIn(t)
		iam, minted := accountIAM(t)
		externalAccountFile(t, sts, impersonation)
		metadata := startDetectMetadata(t)

		source, skipped, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		external, ok := source.(*ExternalAccountIdentity)
		if !ok {
			t.Fatalf("source = %#v (skipped %v); want the external_account credential", source, reasons(skipped))
		}
		if external.ServiceAccount != "robot@example.iam.gserviceaccount.com" || external.Audience != testAudience {
			t.Fatalf("external_account identity acts as %q for %q; want robot@example.iam.gserviceaccount.com for %s", external.ServiceAccount, external.Audience, testAudience)
		}
		external.IAMCredentialsURL = iam
		token, tokenType, err := external.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if token != "robot-identity-token" || tokenType != oauthwire.SubjectTokenTypeGoogle {
			t.Fatalf("Token = %q, %q; want the identity token generateIdToken minted, as a Google identity token", token, tokenType)
		}
		checkExchange(t, exchange(), "the.workload.credential", "urn:ietf:params:oauth:token-type:jwt")
		if n := impersonated.Load(); n != 1 {
			t.Fatalf("the service_account_impersonation_url saw %d requests; want the one that mints the account's access token", n)
		}
		mintPath, mintRequest := minted()
		if want := "/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateIdToken"; mintPath != want {
			t.Fatalf("generateIdToken was called at %s, want %s", mintPath, want)
		}
		if mintRequest["audience"] != testAudience || mintRequest["includeEmail"] != true {
			t.Fatalf("generateIdToken was asked %v; want audience %s and includeEmail", mintRequest, testAudience)
		}
		if n := metadata.requests.Load(); n != 0 {
			t.Fatalf("the metadata server saw %d requests; a credentials file found first asks it nothing", n)
		}
	})

	for _, key := range []string{"service_account_impersonation_url", "Service_Account_Impersonation_URL"} {
		t.Run("external_account of an X.509 certificate, impersonation key "+key, func(t *testing.T) {
			sts, exchange := federatedExchange(t)
			impersonation, impersonated := impersonationStandIn(t)
			iam, minted := federationIAM(t)
			files := writeX509Credential(t, t.TempDir(), sts, impersonation)
			renameKey(t, files.credential, "service_account_impersonation_url", key)
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", files.credential)
			metadata := startDetectMetadata(t)

			source, skipped, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
			if err != nil {
				t.Fatal(err)
			}
			external, ok := source.(*ExternalAccountIdentity)
			if !ok || external.ServiceAccount != "robot@example.iam.gserviceaccount.com" {
				t.Fatalf("source = %#v (skipped %v); want the X.509 external_account credential acting as robot@example.iam.gserviceaccount.com", source, reasons(skipped))
			}
			external.IAMCredentialsURL = iam
			token, tokenType, err := external.Token(context.Background())
			if err != nil {
				t.Fatalf("Token: %v", err)
			}
			if token != "robot-identity-token" || tokenType != oauthwire.SubjectTokenTypeGoogle {
				t.Fatalf("Token = %q, %q; want the identity token generateIdToken minted, as a Google identity token", token, tokenType)
			}
			checkExchange(t, exchange(), files.subjectToken, x509SubjectTokenType)
			if got := exchange().Get("audience"); got != x509PoolProvider {
				t.Fatalf("the security token service was sent audience %q; want the credential's pool provider, %s", got, x509PoolProvider)
			}
			if n := impersonated.Load(); n != 0 {
				t.Fatalf("the service_account_impersonation_url saw %d requests; want none: the federated token is spent on generateIdToken itself", n)
			}
			if path, _ := minted(); path != "/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateIdToken" {
				t.Fatalf("generateIdToken was called at %q; want it called on the account the impersonation URL names", path)
			}
			if n := metadata.requests.Load(); n != 0 {
				t.Fatalf("the metadata server saw %d requests; a credentials file found first asks it nothing", n)
			}
		})
	}

	t.Run("credentials file does not parse", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "credentials.json")
		if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
		metadata := startDetectMetadata(t)
		source, _, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
		if err == nil || source != nil || !strings.Contains(err.Error(), "GOOGLE_APPLICATION_CREDENTIALS") || strings.Contains(err.Error(), path) {
			t.Fatalf("DetectMachineIdentity = %#v, %v; want an error naming GOOGLE_APPLICATION_CREDENTIALS, which is present but broken, and not its path", source, err)
		}
		if n := metadata.requests.Load(); n != 0 {
			t.Fatalf("the metadata server saw %d requests; a broken credentials file stops before it", n)
		}
	})

	t.Run("metadata server", func(t *testing.T) {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		startDetectMetadata(t)
		source, skipped, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		if metadata, ok := source.(*MetadataIdentity); !ok || metadata.Audience != testAudience {
			t.Fatalf("source = %#v (skipped %v); want the metadata server's identity for %s", source, reasons(skipped), testAudience)
		}
	})

	t.Run("none", func(t *testing.T) {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		t.Setenv("GCE_METADATA_HOST", testport.Refused(t))
		start := time.Now()
		source, skipped, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
		elapsed := time.Since(start)
		if err != nil || source != nil {
			t.Fatalf("DetectMachineIdentity = %#v, %v; want no identity and no error", source, err)
		}
		got := reasons(skipped)
		if len(got) != 2 || !strings.Contains(got[0], "GOOGLE_APPLICATION_CREDENTIALS") || got[1] == "" || strings.Contains(got[1], "GOOGLE_APPLICATION_CREDENTIALS") || skipped[0].Source == skipped[1].Source {
			t.Fatalf("skipped = %q; want the unset GOOGLE_APPLICATION_CREDENTIALS first, then the metadata server that did not answer, each under a source of its own", got)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("finding no identity took %s; a laptop must learn it has none within 2 s", elapsed)
		}
	})
}
