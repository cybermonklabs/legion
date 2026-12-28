package gcptest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func StartGoogleTokenServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			http.Error(w, "not a JWT-bearer grant", http.StatusBadRequest)
			return
		}
		parts := strings.Split(r.PostForm.Get("assertion"), ".")
		if len(parts) != 3 {
			http.Error(w, "the assertion is not a JWT", http.StatusBadRequest)
			return
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Iss string `json:"iss"`
		}
		if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Iss == "" {
			http.Error(w, "the assertion names no iss", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "not-a-secret-for-" + claims.Iss, "expires_in": 3600, "token_type": "Bearer"})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func WriteServiceAccountFile(t *testing.T, path, email, tokenURI string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "acme-deployment",
		"private_key_id": "test-key",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   email,
		"client_id":      "100000000000000000001",
		"token_uri":      tokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type MetadataServer struct {
	mu       sync.Mutex
	requests map[string]int
}

const MetadataTokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"

const metadataIdentityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"

const MetadataEmailPath = "/computeMetadata/v1/instance/service-accounts/default/email"

const metadataAccessToken = `{"access_token":"metadata-not-a-secret","expires_in":3600,"token_type":"Bearer"}`

func StartMetadataServer(t *testing.T, email string) *MetadataServer {
	t.Helper()
	m, host := ServeMetadata(t, email)
	t.Setenv("GCE_METADATA_HOST", host)
	return m
}

func ServeMetadata(t *testing.T, email string) (*MetadataServer, string) {
	t.Helper()
	m := &MetadataServer{requests: map[string]int{}}
	answers := map[string]string{
		MetadataTokenPath:                        metadataAccessToken,
		MetadataEmailPath:                        email,
		metadataIdentityPath:                     "metadata-identity-token",
		"/computeMetadata/v1/project/project-id": "acme-deployment",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.count(r)
		w.Header().Set("Metadata-Flavor", "Google")
		answer, ok := answers[r.URL.Path]
		if !ok || r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	return m, strings.TrimPrefix(server.URL, "http://")
}

func (m *MetadataServer) count(r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[r.URL.Path]++
}

func (m *MetadataServer) TokenRequests() int {
	return m.RequestsTo(MetadataTokenPath)
}

func (m *MetadataServer) IdentityRequests() int {
	return m.RequestsTo(metadataIdentityPath)
}

func (m *MetadataServer) RequestsTo(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[path]
}

func (m *MetadataServer) TotalRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, count := range m.requests {
		n += count
	}
	return n
}

type MetadataAnswer int

const (
	AnswerHeld MetadataAnswer = iota
	AnswerGoogle
	AnswerGoogleFault
	AnswerNotGoogle
)

func StartPartialMetadataServer(t *testing.T, token, email MetadataAnswer) (*MetadataServer, <-chan string, func()) {
	t.Helper()
	m := &MetadataServer{requests: map[string]int{}}
	held, holding := make(chan struct{}), make(chan string, 8)
	release := sync.OnceFunc(func() { close(held) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.count(r)
		answer, body := AnswerHeld, ""
		switch r.URL.Path {
		case MetadataTokenPath:
			answer, body = token, metadataAccessToken
		case MetadataEmailPath:
			answer, body = email, "machine@example.iam.gserviceaccount.com"
		}
		switch answer {
		case AnswerHeld:
			select {
			case holding <- r.URL.Path:
			case <-held:
				return
			case <-r.Context().Done():
				return
			}
			select {
			case <-held:
			case <-r.Context().Done():
			}
			return
		case AnswerGoogle, AnswerGoogleFault:
			w.Header().Set("Metadata-Flavor", "Google")
		}
		if answer == AnswerGoogleFault {
			http.Error(w, "the test fails it", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	return m, holding, release
}

func UseGcloudConfigurations(t *testing.T, o *gcp.Options, active string, configs map[string]string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "gcloud")
	if err := os.MkdirAll(filepath.Join(dir, "configurations"), 0o700); err != nil {
		t.Fatal(err)
	}
	var accounts, cases []string
	for _, name := range slices.Sorted(maps.Keys(configs)) {
		account, file := configs[name], "[core]\n"
		if account != "" {
			file += "account = " + account + "\n"
			if !slices.Contains(accounts, shellword.Word(account)) {
				accounts = append(accounts, shellword.Word(account))
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "configurations", "config_"+name), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, shellword.Word(name)+") account="+shellword.Word(account)+" ;;")
	}
	if active != "" {
		if err := os.WriteFile(filepath.Join(dir, "active_config"), []byte(active), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	script := strings.Join([]string{
		"#!/bin/sh",
		`config=`,
		`for word; do case "$word" in --configuration=*) config=${word#--configuration=} ;; esac; done`,
		`[ -n "$config" ] || config=$CLOUDSDK_ACTIVE_CONFIG_NAME`,
		`[ -n "$config" ] || { [ -f ` + shellword.Word(filepath.Join(dir, "active_config")) + ` ] && read -r config <` + shellword.Word(filepath.Join(dir, "active_config")) + `; }`,
		`account=`,
		`case "$config" in ` + strings.Join(cases, " ") + ` *) ;; esac`,
		`[ -n "$account" ] || case "` + active + `" in ` + strings.Join(cases, " ") + ` *) ;; esac`,
		`[ -n "$CLOUDSDK_CORE_ACCOUNT" ] && account=$CLOUDSDK_CORE_ACCOUNT`,
		`case "$1 $2" in`,
		`"auth list") printf '['; sep=; for held in ` + strings.Join(accounts, " ") + `; do status=; [ "$held" = "$account" ] && status=ACTIVE; printf '%s{"account":"%s","status":"%s"}' "$sep" "$held" "$status"; sep=,; done; printf ']\n' ;;`,
		`"config list") printf '{"core":{"account":"%s"}}\n' "$account" ;;`,
		`"auth print-access-token") [ -z "$STUB_GCLOUD_REFUSE_TOKEN" ] || { echo 'ERROR: (gcloud.auth.print-access-token) Reauthentication failed.' >&2; exit 1; }; last=; for word; do case "$word" in --*) ;; *) last=$word ;; esac; done; printf 'gcloud-not-a-secret-for-%s\n' "$last" ;;`,
		`*) printf 'stub gcloud: unexpected command: %s\n' "$*" >&2; exit 2 ;;`,
		"esac",
		"",
	}, "\n")
	if err := testexec.WriteFile(filepath.Join(bin, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLOUDSDK_CONFIG", dir)
	t.Setenv("PATH", bin)
	if o.Clock == nil {
		o.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	}
	UsePathGcloud(o)
	for _, name := range []string{"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		t.Setenv(name, "")
	}
	return dir
}

var VMConfigurations = map[string]string{"box": "box@example.iam.gserviceaccount.com", "person": "grace@example.com"}
