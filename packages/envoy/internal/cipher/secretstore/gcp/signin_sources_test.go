// The GCP writer's sign-in through the sources Google's own loaders read, not the seams gcptest
// arms: a stub gcloud alone on PATH with a gcloud configuration directory of its own
// (useGcloudConfigurations), service-account key files whose token endpoint is a local server
// (writeServiceAccountFile, startGoogleTokenServer), and a metadata server GCE_METADATA_HOST points
// at (startMetadataServer, startPartialMetadataServer), each loader armed by name
// (gcptest.UseCredentialsFileLoading, gcptest.UseMetadataServer, gcptest.UsePathGcloud). Each test
// reads the bearer token the fake Secret Manager saw, so it reads which source signed the call, and
// the writer's own words: Identity, ChooseAnother and the refusals. The agent-secrets CLI's own
// tests (cmd/cipher secret_gcp_order_test.go and secret_gcp_test.go) check the same through its
// forms.

package gcp_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// startGoogleTokenServer answers Google's JWT-bearer grant, as oauth2.googleapis.com/token does
// for a service-account key, with the token not-a-secret-for-<the assertion's iss>, so a call read
// back names the key that signed it. It answers its URL, which writeServiceAccountFile writes as
// the key's token_uri.
func startGoogleTokenServer(t *testing.T) string {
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

// writeServiceAccountFile writes a service_account key file for email at path, with an RSA key
// made here and tokenURI as the endpoint its tokens come from.
func writeServiceAccountFile(t *testing.T, path, email, tokenURI string) {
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

// metadataServer is a fake Compute Engine metadata server: it answers the instance's default
// service account's access token (metadata-not-a-secret), its email, its identity token and the
// project id, each with the Metadata-Flavor: Google header the real one sends, and counts the
// requests to each path.
type metadataServer struct {
	mu       sync.Mutex
	requests map[string]int
}

// metadataTokenPath is where the metadata server hands out the default service account's access
// token.
const metadataTokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"

// startMetadataServer serves a metadataServer for email and points GCE_METADATA_HOST at it for the
// rest of t.
func startMetadataServer(t *testing.T, email string) *metadataServer {
	t.Helper()
	m := &metadataServer{requests: map[string]int{}}
	answers := map[string]string{
		metadataTokenPath: `{"access_token":"metadata-not-a-secret","expires_in":3600,"token_type":"Bearer"}`,
		"/computeMetadata/v1/instance/service-accounts/default/email":    email,
		"/computeMetadata/v1/instance/service-accounts/default/identity": "metadata-identity-token",
		"/computeMetadata/v1/project/project-id":                         "acme-deployment",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests[r.URL.Path]++
		m.mu.Unlock()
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

// tokenRequests is how many times the default service account's access token was asked for.
func (m *metadataServer) tokenRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[metadataTokenPath]
}

// metadataAnswer is how startPartialMetadataServer answers one path.
type metadataAnswer int

const (
	// answerHeld holds the request open until the test ends.
	answerHeld metadataAnswer = iota
	// answerGoogle is the real server's answer, with Metadata-Flavor: Google.
	answerGoogle
	// answerGoogleFault is HTTP 500 with Metadata-Flavor: Google: a Google server that is present
	// and fails.
	answerGoogleFault
	// answerNotGoogle is the real server's answer without Metadata-Flavor: Google, as a resolver
	// that sends every name to one web server would bring it.
	answerNotGoogle
)

// startPartialMetadataServer serves, at the address GCE_METADATA_HOST names for the rest of t, a
// metadata server that answers the default service account's access token path (with
// metadata-not-a-secret) as token says and its email path (with
// machine@example.iam.gserviceaccount.com) as email says, and holds every other request open
// until the test ends.
func startPartialMetadataServer(t *testing.T, token, email metadataAnswer) {
	t.Helper()
	held := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, body := answerHeld, ""
		switch r.URL.Path {
		case metadataTokenPath:
			answer, body = token, `{"access_token":"metadata-not-a-secret","expires_in":3600,"token_type":"Bearer"}`
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			answer, body = email, "machine@example.iam.gserviceaccount.com"
		}
		switch answer {
		case answerHeld:
			select {
			case <-held:
			case <-r.Context().Done():
			}
			return
		case answerGoogle, answerGoogleFault:
			w.Header().Set("Metadata-Flavor", "Google")
		}
		if answer == answerGoogleFault {
			http.Error(w, "the test fails it", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(held) })
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
}

// useGcloudConfigurations gives the rest of t a gcloud configuration directory of its own: HOME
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
// (gcptest.UsePathGcloud). Where the configuration names no account, the effective account is the
// active configuration's, as real gcloud on a Compute Engine VM answers one with the metadata
// server's service account (its core/account callback). It answers the configuration directory.
func useGcloudConfigurations(t *testing.T, o *gcp.Options, active string, configs map[string]string) string {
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
	gcptest.UsePathGcloud(o)
	for _, name := range []string{"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		t.Setenv(name, "")
	}
	return dir
}

// orderConfigurations are the two gcloud configurations of a Google VM a person also works on:
// the machine's own, box, active, and the person's, person.
var orderConfigurations = map[string]string{"box": "box@example.iam.gserviceaccount.com", "person": "grace@example.com"}

// orderSetup is one source of the order made present, on top of the rows before it
// (useOrderSources).
type orderSetup struct {
	wellKnown, chosenConfig, chosenAccount, credentialsFile, lentToken string
}

// useOrderSources makes present each source setup names, writing the key files with tokenURI as
// their token endpoint: the well-known credentials file in dir, a credentials file
// GOOGLE_APPLICATION_CREDENTIALS names, CLOUDSDK_ACTIVE_CONFIG_NAME, CLOUDSDK_CORE_ACCOUNT and a
// lent access token.
func useOrderSources(t *testing.T, dir, tokenURI string, setup orderSetup) {
	t.Helper()
	if setup.wellKnown != "" {
		writeServiceAccountFile(t, filepath.Join(dir, "application_default_credentials.json"), setup.wellKnown, tokenURI)
	}
	if setup.chosenConfig != "" {
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", setup.chosenConfig)
	}
	if setup.chosenAccount != "" {
		t.Setenv("CLOUDSDK_CORE_ACCOUNT", setup.chosenAccount)
	}
	if setup.credentialsFile != "" {
		path := filepath.Join(t.TempDir(), "credentials.json")
		writeServiceAccountFile(t, path, setup.credentialsFile, tokenURI)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	if setup.lentToken != "" {
		t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", setup.lentToken)
	}
}

// heldScratchTest is a fake Secret Manager holding scratch-test under the settings' prefix,
// owned by ada@example.com at tier agent, with one enabled version, as an earlier write left it,
// and the secret's resource name.
func heldScratchTest() (*gcptest.FakeSecretManager, string) {
	id := gcptest.SettingsPrefix + "scratch-test"
	return gcptest.NewFake(map[string]gcptest.Stored{id: {
		Annotations: map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent},
		State:       secretmanagerpb.SecretVersion_ENABLED,
	}}), id
}

// TestAChosenConfigurationSignsInWithItsLogin: CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud
// configuration, and every call runs under that configuration's login, though another is active.
func TestAChosenConfigurationSignsInWithItsLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (useGcloudConfigurations' t.Setenv, and its own).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	useGcloudConfigurations(t, &opts, "box", orderConfigurations)
	t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person")
	w, err := gcptest.OpenWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got, calls := fake.CalledUnder(); got != "Bearer gcloud-not-a-secret-for-grace@example.com" || calls == 0 {
		t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the person configuration's grace@example.com", got, calls)
	}
}

// TestAStoreRefusalNamesTheSourceAndHowToChooseAnother: Identity names the source the credential
// came from and whom it acts as - or that the principal is unknown, with no userinfo call to learn
// it - and ChooseAnother how to choose another, built from that source: a lent token outranks
// every other source, so only unsetting it chooses another; a credentials file outranks the gcloud
// variables, so they choose only once it is unset; under every later source the gcloud variables
// and GOOGLE_APPLICATION_CREDENTIALS choose, with the gcloud configurations here. Where
// CLOUDSDK_CORE_ACCOUNT is set, it outranks a configuration's account, so a configuration chooses
// only once it is unset, and the advice says so. Under each, a create the store refuses
// PermissionDenied says so and reads as access denied, and a create IAM lets make the secret but
// not add its value is refused in words that name the sign-in and its advice; neither refusal
// carries another source's advice.
func TestAStoreRefusalNamesTheSourceAndHowToChooseAnother(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startMetadataServer's and useGcloudConfigurations' t.Setenv, and its own).
	const (
		later       = "choose another with a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME, an account in CLOUDSDK_CORE_ACCOUNT, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS (gcloud configurations here: box, person)"
		lent        = "choose another by unsetting CLOUDSDK_AUTH_ACCESS_TOKEN, which outranks every other source, or by lending another token in it"
		file        = "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME or an account in CLOUDSDK_CORE_ACCOUNT (gcloud configurations here: box, person)"
		account     = "choose another with an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting CLOUDSDK_CORE_ACCOUNT to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME (gcloud configurations here: box, person)"
		fileAccount = "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or, with CLOUDSDK_CORE_ACCOUNT unset too, a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME (gcloud configurations here: box, person)"
	)
	useCredentialsFile := func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "credentials.json")
		writeServiceAccountFile(t, path, "gac@example.iam.gserviceaccount.com", startGoogleTokenServer(t))
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	id := gcptest.SettingsPrefix + "new-test"
	for _, row := range []struct {
		name, identity, choice string
		use                    func(t *testing.T)
	}{
		{"metadata alone", "the metadata server: machine@example.iam.gserviceaccount.com", later, func(t *testing.T) { t.Setenv("PATH", t.TempDir()) }},
		{"active gcloud", "the active gcloud account (gcloud configuration box): box@example.iam.gserviceaccount.com", later, func(*testing.T) {}},
		{"chosen configuration", "the gcloud configuration person (CLOUDSDK_ACTIVE_CONFIG_NAME): grace@example.com", later, func(t *testing.T) { t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person") }},
		{"chosen account, a configuration chosen too", "the gcloud account (CLOUDSDK_CORE_ACCOUNT): grace@example.com", account, func(t *testing.T) {
			t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "box")
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
		}},
		{"lent token", "the access token in CLOUDSDK_AUTH_ACCESS_TOKEN: principal unknown", lent, func(t *testing.T) { t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-token") }},
		{"credentials file", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: gac@example.iam.gserviceaccount.com", file, useCredentialsFile},
		{"credentials file, an account exported", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: gac@example.iam.gserviceaccount.com", fileAccount, func(t *testing.T) {
			useCredentialsFile(t)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
		}},
	} {
		for _, refusal := range []struct {
			name  string
			setUp func(fake *gcptest.FakeSecretManager)
			check func(t *testing.T, w secretstore.Writer, err error)
		}{
			{"the store refuses the create", func(fake *gcptest.FakeSecretManager) {
				fake.RefuseMethods = map[string]codes.Code{"CreateSecret": codes.PermissionDenied}
			}, func(t *testing.T, w secretstore.Writer, err error) {
				if err == nil || !strings.Contains(err.Error(), "PermissionDenied") || !w.AccessDenied(err) {
					t.Fatalf("Begin = %v; want the store's PermissionDenied, read as access denied", err)
				}
			}},
			{"IAM grants the create and not the add", func(fake *gcptest.FakeSecretManager) {
				fake.Withheld = []string{"secretmanager.versions.add"}
			}, func(t *testing.T, _ secretstore.Writer, err error) {
				want := row.identity + " may create " + id + " but not add its value: IAM grants it no secretmanager.versions.add on the secret, so no value was asked for; " + row.choice
				if err == nil || err.Error() != want {
					t.Fatalf("Begin = %v; want %q", err, want)
				}
			}},
		} {
			t.Run(row.name+", "+refusal.name, func(t *testing.T) {
				fake := gcptest.NewFakeSecretManager()
				refusal.setUp(fake)
				opts := gcptest.Failing(t)
				gcptest.UseMetadataServer(&opts)
				gcptest.UseCredentialsFileLoading(&opts)
				gcptest.UseFake(t, &opts, fake)
				startMetadataServer(t, "machine@example.iam.gserviceaccount.com")
				useGcloudConfigurations(t, &opts, "box", orderConfigurations)
				row.use(t)
				var userinfoCalls int
				opts.Userinfo = func(context.Context, *google.Credentials) (string, error) {
					userinfoCalls++
					return "", errors.New("the test answers no userinfo")
				}
				w, err := gcptest.OpenWriter(t, opts)
				if err != nil {
					t.Fatalf("OpenWriter: %v", err)
				}
				if got := w.Identity(); got != row.identity {
					t.Fatalf("Identity() = %q, want %q", got, row.identity)
				}
				if got := w.ChooseAnother(); got != row.choice {
					t.Fatalf("ChooseAnother() = %q, want %q", got, row.choice)
				}
				_, err = w.PrepareCreate(id, map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent}).Begin(context.Background())
				refusal.check(t, w, err)
				for _, other := range []string{later, lent, file, account, fileAccount} {
					if other != row.choice && strings.Contains(err.Error(), other) {
						t.Fatalf("the refusal %q gives advice for another source than %s: %q", err, row.name, other)
					}
				}
				if userinfoCalls != 0 {
					t.Fatalf("the sign-in and the refusal made %d userinfo calls, want none", userinfoCalls)
				}
			})
		}
	}
}

// TestEachSourceOutranksEveryLaterOne: each source of the order wins over every source after it, a
// person's chosen gcloud login over the machine's, on a Google VM whose active gcloud configuration
// is the machine's own (box) and whose person's login is in another (person). Each row adds one
// source to the row before it and reads the bearer token a describe's calls carried.
func TestEachSourceOutranksEveryLaterOne(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startMetadataServer's, useGcloudConfigurations' and useOrderSources' t.Setenv, and its own).
	const (
		wk     = "wk@example.iam.gserviceaccount.com"
		gac    = "gac@example.iam.gserviceaccount.com"
		boxSA  = "box@example.iam.gserviceaccount.com"
		person = "grace@example.com"
	)
	for _, row := range []struct {
		name     string
		noGcloud bool
		setup    orderSetup
		bearer   string
	}{
		{"1 metadata alone", true, orderSetup{}, "metadata-not-a-secret"},
		{"2 active gcloud over metadata", false, orderSetup{}, "gcloud-not-a-secret-for-" + boxSA},
		{"3 well-known file over active gcloud", false, orderSetup{wellKnown: wk}, "not-a-secret-for-" + wk},
		{"4 chosen configuration over well-known file", false, orderSetup{wellKnown: wk, chosenConfig: "person"}, "gcloud-not-a-secret-for-" + person},
		{"5 chosen account over well-known file", false, orderSetup{wellKnown: wk, chosenAccount: person}, "gcloud-not-a-secret-for-" + person},
		{"6 credentials file over chosen configuration", false, orderSetup{wellKnown: wk, chosenConfig: "person", credentialsFile: gac}, "not-a-secret-for-" + gac},
		{"7 lent token over credentials file", false, orderSetup{wellKnown: wk, chosenConfig: "person", credentialsFile: gac, lentToken: "lent-token"}, "lent-token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake, id := heldScratchTest()
			opts := gcptest.Failing(t)
			gcptest.UseMetadataServer(&opts)
			gcptest.UseCredentialsFileLoading(&opts)
			gcptest.UseFake(t, &opts, fake)
			startMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			var dir string
			if row.noGcloud {
				dir = useGcloudConfigurations(t, &opts, "", nil)
				t.Setenv("PATH", t.TempDir())
			} else {
				dir = useGcloudConfigurations(t, &opts, "box", orderConfigurations)
			}
			useOrderSources(t, dir, startGoogleTokenServer(t), row.setup)
			w, err := gcptest.OpenWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if _, err := w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true}); err != nil {
				t.Fatalf("Describe: %v", err)
			}
			if got, calls := fake.CalledUnder(); got != "Bearer "+row.bearer || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only Bearer %s", got, calls, row.bearer)
			}
		})
	}
}

// TestWithNoSourceTheRefusalNamesEverySource: with no source present - no gcloud on PATH, no
// credentials file, no variable, and nothing answering at the metadata server's address - the
// sign-in stops at once, waiting on nothing (testwait.OnTimeWithin), before any Secret Manager call,
// with one refusal that names each of the six sources: the third by both its variables, the
// well-known file by the setting that names its directory, never its path.
func TestWithNoSourceTheRefusalNamesEverySource(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (useGcloudConfigurations' t.Setenv, and its own); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseMetadataServer(&opts)
	gcptest.UseFake(t, &opts, fake)
	dir := useGcloudConfigurations(t, &opts, "", nil)
	t.Setenv("PATH", t.TempDir())
	// A port the test holds and nothing listens on, so no other process can take it and answer
	// as a metadata server (testport.Refused).
	t.Setenv("GCE_METADATA_HOST", testport.Refused(t))
	meter := testwait.StartStallMeter(t)
	started := time.Now()
	_, err := gcptest.OpenWriter(t, opts)
	testwait.OnTimeWithin(t, meter, "the sign-in with no source present", started, 0, testwait.LateSlack)
	if err == nil {
		t.Fatal("OpenWriter signed in with no source present")
	}
	for _, source := range []string{
		"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS",
		"CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT",
		"the well-known credentials file (application_default_credentials.json in the directory CLOUDSDK_CONFIG names)", "gcloud", "metadata server",
	} {
		if !strings.Contains(err.Error(), source) {
			t.Fatalf("the refusal %q does not name %s", err, source)
		}
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("the refusal %q names the gcloud configuration directory %s", err, dir)
	}
	if _, calls := fake.CalledUnder(); calls != 0 {
		t.Fatalf("Secret Manager saw %d calls, want none", calls)
	}
}

// TestAPresentButBrokenSourceStopsTheSignIn: a source that is present but fails stops the sign-in
// with its own error, and never falls through to a later source; a store refusal under the first
// source is never retried under another. The metadata server is there in every row, through
// Google's own reads, so a fall through would show as a token it was asked for.
func TestAPresentButBrokenSourceStopsTheSignIn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startMetadataServer's, useGcloudConfigurations' and useOrderSources' t.Setenv, and its own).
	for _, row := range []struct {
		name     string
		use      func(t *testing.T, o *gcp.Options, dir, tokenURI string, fake *gcptest.FakeSecretManager)
		says     []string
		onlyCall string
	}{
		{
			name: "core account not held",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("CLOUDSDK_CORE_ACCOUNT", "nobody@example.com")
			},
			says: []string{"CLOUDSDK_CORE_ACCOUNT names an account gcloud holds no login for (not printed;"},
		},
		{
			name: "credentials file does not parse",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				path := filepath.Join(t.TempDir(), "credentials.json")
				if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
			},
			says: []string{"GOOGLE_APPLICATION_CREDENTIALS"},
		},
		{
			name: "well-known file does not parse",
			use: func(t *testing.T, _ *gcp.Options, dir, _ string, _ *gcptest.FakeSecretManager) {
				if err := os.WriteFile(filepath.Join(dir, "application_default_credentials.json"), []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			says: []string{"application_default_credentials.json"},
		},
		{
			name: "refused under the first source",
			use: func(t *testing.T, _ *gcp.Options, dir, tokenURI string, fake *gcptest.FakeSecretManager) {
				useOrderSources(t, dir, tokenURI, orderSetup{wellKnown: "wk@example.iam.gserviceaccount.com", chosenConfig: "person", credentialsFile: "gac@example.iam.gserviceaccount.com", lentToken: "lent-token"})
				fake.Mu.Lock()
				fake.RefuseMethods = map[string]codes.Code{"GetSecret": codes.PermissionDenied}
				fake.Mu.Unlock()
			},
			says: []string{"PermissionDenied"}, onlyCall: "Bearer lent-token",
		},
		{
			name: "chosen configuration names no account",
			use: func(t *testing.T, o *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				useGcloudConfigurations(t, o, "box", map[string]string{"box": "box@example.iam.gserviceaccount.com", "person": ""})
				t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person")
			},
			says: []string{"the gcloud configuration person", "names no account"},
		},
		{
			name: "missing configuration",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "missing")
			},
			says: []string{"CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud configuration this machine does not hold (not printed; gcloud configurations here: box, person)"},
		},
		{
			name: "active gcloud refresh fails",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("STUB_GCLOUD_REFUSE_TOKEN", "1")
			},
			says: []string{"the active gcloud account (gcloud configuration box)", "`gcloud auth print-access-token` failed for box@example.iam.gserviceaccount.com: exit status 1: run the same gcloud command yourself to see its message"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake, id := heldScratchTest()
			opts := gcptest.Failing(t)
			gcptest.UseMetadataServer(&opts)
			gcptest.UseCredentialsFileLoading(&opts)
			gcptest.UseFake(t, &opts, fake)
			metadata := startMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			dir := useGcloudConfigurations(t, &opts, "box", orderConfigurations)
			row.use(t, &opts, dir, startGoogleTokenServer(t), fake)
			w, err := gcptest.OpenWriter(t, opts)
			if err == nil {
				_, err = w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true})
			}
			if err == nil {
				t.Fatal("the sign-in and the describe succeeded; want the broken source's refusal")
			}
			for _, said := range row.says {
				if !strings.Contains(err.Error(), said) {
					t.Fatalf("the refusal %q does not say %q", err, said)
				}
			}
			got, calls := fake.CalledUnder()
			switch {
			case row.onlyCall == "" && calls != 0:
				t.Fatalf("Secret Manager saw %d calls under %q, want none", calls, got)
			case row.onlyCall != "" && (got != row.onlyCall || calls == 0):
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only %s", got, calls, row.onlyCall)
			}
			if n := metadata.tokenRequests(); n != 0 {
				t.Fatalf("the metadata server was asked for %d access tokens, want none", n)
			}
		})
	}
}

// TestTheMetadataServerIsPresentWhenItYieldsAToken: with no other source, the metadata server is
// present exactly when it yields a token, through Google's own token and email reads: a token with
// no answer to the email read signs in, naming the machine's identity generically; a server that
// answers neither, and an answer that is not Google's, are no metadata server, so the refusal lists
// every source; a Google server that answers the token read with an error is present and broken,
// so that error stops the sign-in. Each row is timed against the wait the metadata client's own
// deadlines allow it (waits), less the time this process was held up (testwait.OnTimeWithin).
func TestTheMetadataServerIsPresentWhenItYieldsAToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (useGcloudConfigurations' and startPartialMetadataServer's t.Setenv, and its own); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	for _, row := range []struct {
		name         string
		token, email metadataAnswer
		waits        time.Duration
		says         []string
		saysNot      string
	}{
		{"mints a token, never answers the email read", answerGoogle, answerHeld, googleidentity.ProbeTimeout,
			nil, ""},
		// 10 s is googleidentity's bound on a token read that connected (its timeout).
		{"answers neither", answerHeld, answerHeld, 10 * time.Second,
			[]string{"found no Google credential", "the metadata server: no metadata server"}, "ask the metadata server for this machine's access token"},
		{"answers, but not as Google", answerNotGoogle, answerNotGoogle, 0,
			[]string{"found no Google credential", "not a Google metadata server"}, "ask the metadata server for this machine's access token"},
		{"answers the token read with an error", answerGoogleFault, answerGoogle, 0,
			[]string{"ask the metadata server for this machine's access token", "answered HTTP 500"}, "found no Google credential"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake, id := heldScratchTest()
			opts := gcptest.Failing(t)
			gcptest.UseMetadataServer(&opts)
			gcptest.UseFake(t, &opts, fake)
			useGcloudConfigurations(t, &opts, "", nil)
			t.Setenv("PATH", t.TempDir())
			startPartialMetadataServer(t, row.token, row.email)
			meter := testwait.StartStallMeter(t)
			started := time.Now()
			w, err := gcptest.OpenWriter(t, opts)
			took := testwait.OnTimeWithin(t, meter, "the sign-in against this metadata server", started, row.waits, testwait.LateSlack)
			if row.says == nil {
				if err != nil {
					t.Fatalf("OpenWriter after %s: %v", took, err)
				}
				if got, want := w.Identity(), "the metadata server: this machine's or this pod's identity"; got != want {
					t.Fatalf("Identity() = %q, want %q", got, want)
				}
				if _, err := w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true}); err != nil {
					t.Fatalf("Describe: %v", err)
				}
				if got, calls := fake.CalledUnder(); got != "Bearer metadata-not-a-secret" || calls == 0 {
					t.Fatalf("Secret Manager calls ran under %q (%d calls), want only Bearer metadata-not-a-secret", got, calls)
				}
				return
			}
			if err == nil {
				t.Fatalf("OpenWriter after %s signed in; want a refusal saying %q", took, row.says)
			}
			for _, said := range row.says {
				if !strings.Contains(err.Error(), said) {
					t.Fatalf("the refusal %q does not say %q", err, said)
				}
			}
			if strings.Contains(err.Error(), row.saysNot) {
				t.Fatalf("the refusal %q says %q", err, row.saysNot)
			}
			if got, calls := fake.CalledUnder(); calls != 0 {
				t.Fatalf("Secret Manager saw %d calls under %q, want none", calls, got)
			}
		})
	}
}
