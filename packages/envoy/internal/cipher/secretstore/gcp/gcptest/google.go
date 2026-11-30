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

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

// The stand-ins in this file are what Google's own loaders read, for a test that arms those
// loaders by name (UseCredentialsFileLoading, UseMetadataServer, UsePathGcloud) rather than the
// seams the Use helpers of use.go fill: a token endpoint and the service-account key files that
// name it, a metadata server GCE_METADATA_HOST points at, and a gcloud configuration directory
// with a stub gcloud alone on PATH.

// StartGoogleTokenServer answers Google's JWT-bearer grant, as oauth2.googleapis.com/token does
// for a service-account key, with the token not-a-secret-for-<the assertion's iss>, so a call read
// back names the key that signed it. It answers its URL, which WriteServiceAccountFile writes as
// the key's token_uri.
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

// WriteServiceAccountFile writes a service_account key file for email at path, with an RSA key
// made here and tokenURI as the endpoint its tokens come from.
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

// MetadataServer is a fake Compute Engine metadata server, StartMetadataServer's,
// ServeMetadata's or StartPartialMetadataServer's: it counts the requests to each path.
type MetadataServer struct {
	mu       sync.Mutex
	requests map[string]int
}

// MetadataTokenPath is where the metadata server hands out the default service account's access
// token.
const MetadataTokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"

// metadataIdentityPath is where the metadata server mints the default service account's identity
// token.
const metadataIdentityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"

// MetadataEmailPath is where the metadata server names the default service account.
const MetadataEmailPath = "/computeMetadata/v1/instance/service-accounts/default/email"

// metadataAccessToken is the access token both metadata servers hand out, as the real one answers
// it.
const metadataAccessToken = `{"access_token":"metadata-not-a-secret","expires_in":3600,"token_type":"Bearer"}`

// StartMetadataServer serves, at the address GCE_METADATA_HOST names for the rest of t, a
// metadata server that answers the instance's default service account's access token
// (metadata-not-a-secret), its email (email), its identity token and the project id, each with the
// Metadata-Flavor: Google header the real one sends, and answers 404 to any other path and to a
// request without that header.
func StartMetadataServer(t *testing.T, email string) *MetadataServer {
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
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	return m
}

// ServeMetadata serves the metadata server StartMetadataServer serves, with the same answers, and
// answers its host, the value GCE_METADATA_HOST takes to name it, where StartMetadataServer sets
// that variable: it sets no variable of the test process, so a test that gives the host to a child
// process alone can run in parallel.
func ServeMetadata(t *testing.T, email string) (*MetadataServer, string) {
	t.Helper()
	m := &MetadataServer{requests: map[string]int{}}
	// The answers and their handler are StartMetadataServer's, written again rather than shared:
	// its body stays as it is, so the reasons that name its t.Setenv by its line stay true, and the
	// gcp package's tests keep the helper they ran on.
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

// count notes one request to r's path.
func (m *MetadataServer) count(r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[r.URL.Path]++
}

// TokenRequests is how many times the default service account's access token was asked for.
func (m *MetadataServer) TokenRequests() int {
	return m.RequestsTo(MetadataTokenPath)
}

// IdentityRequests is how many identity tokens the metadata server minted.
func (m *MetadataServer) IdentityRequests() int {
	return m.RequestsTo(metadataIdentityPath)
}

// RequestsTo is how many times path was asked for.
func (m *MetadataServer) RequestsTo(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[path]
}

// TotalRequests is every request the metadata server answered, on any path.
func (m *MetadataServer) TotalRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, count := range m.requests {
		n += count
	}
	return n
}

// MetadataAnswer is how StartPartialMetadataServer answers one path.
type MetadataAnswer int

const (
	// AnswerHeld holds the request open until the test lets it go or ends
	// (StartPartialMetadataServer).
	AnswerHeld MetadataAnswer = iota
	// AnswerGoogle is the real server's answer, with Metadata-Flavor: Google.
	AnswerGoogle
	// AnswerGoogleFault is HTTP 500 with Metadata-Flavor: Google: a Google server that is present
	// and fails.
	AnswerGoogleFault
	// AnswerNotGoogle is the real server's answer without Metadata-Flavor: Google, as a resolver
	// that sends every name to one web server would bring it.
	AnswerNotGoogle
)

// StartPartialMetadataServer serves, at the address GCE_METADATA_HOST names for the rest of t, a
// metadata server that answers the default service account's access token path (with
// metadata-not-a-secret) as token says and its email path (with
// machine@example.iam.gserviceaccount.com) as email says, and holds every other request open
// until release is called or the test ends. Before it holds a request it reports the request's
// path on the channel it answers, which has room for more requests than a sign-in makes here
// (each path at most once), so the report never holds the handler up. release lets every held
// request go and every later one through at once, as an answer that is not Google's.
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
			holding <- r.URL.Path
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

// UseGcloudConfigurations gives the rest of t a gcloud configuration directory of its own: HOME
// a test directory and CLOUDSDK_CONFIG its .config/gcloud, holding configurations/config_<name>
// with core/account configs[name] for each configuration (none where that is empty), and
// active_config naming active (written only when active is not empty). It clears every variable
// that chooses a Google credential, and puts a stub gcloud alone on PATH that holds a login for
// each configuration's account. The stub answers `auth list` (every login, the effective account
// marked ACTIVE), `config list` (core.account) and `auth print-access-token … ACCOUNT`
// (gcloud-not-a-secret-for-ACCOUNT, or a refresh failure while STUB_GCLOUD_REFUSE_TOKEN is set),
// where the configuration is the --configuration= its command line names, else
// CLOUDSDK_ACTIVE_CONFIG_NAME, else active_config, and CLOUDSDK_CORE_ACCOUNT, where set, replaces
// that configuration's account; any other command fails, and o finds gcloud on PATH
// (UsePathGcloud). Where the configuration names no account, the effective account is the active
// configuration's, as real gcloud on a Compute Engine VM answers one with the metadata server's
// service account (its core/account callback): measured on a developer's Compute Engine VM on
// 2026-11-15, `gcloud config list --configuration=person` for a configuration whose file is
// `[core]` alone named the VM's account. It answers the configuration directory.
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
	UsePathGcloud(o)
	for _, name := range []string{"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		t.Setenv(name, "")
	}
	return dir
}

// VMConfigurations are the two gcloud configurations of a Google VM a person also works on, as
// UseGcloudConfigurations takes them: the machine's own, box, and the person's, person.
var VMConfigurations = map[string]string{"box": "box@example.iam.gserviceaccount.com", "person": "grace@example.com"}
