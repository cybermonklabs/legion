package cipherclient_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	internal "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type credentialCanaryCapture struct {
	Args        []string
	Error, Logs string
	Status      int
}

type canaryRoundTripper func(*http.Request) (*http.Response, error)

func (f canaryRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

//nolint:paralleltest // only the isolated subprocess changes the package's shared transport.
func TestCredentialCanaryChild(t *testing.T) {
	capturePath := os.Getenv("TEST_CREDENTIAL_CANARY_CAPTURE")
	if capturePath == "" {
		t.Fatal("TEST_CREDENTIAL_CANARY_CAPTURE is unset: this child runs only in the copy its parent test starts")
	}
	base := ownTransport(t)
	if endpoint := os.Getenv("TEST_CREDENTIAL_CANARY_GOOGLE"); endpoint != "" {
		provider, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal("invalid fake Google endpoint")
		}
		cipherclient.SetTransport(canaryRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "sts.googleapis.com" || r.URL.Host == "iamcredentials.googleapis.com" {
				r = r.Clone(r.Context())
				r.URL.Scheme, r.URL.Host = provider.Scheme, provider.Host
			}
			return base.RoundTrip(r)
		}))
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	target := os.Args[len(os.Args)-1]
	status, err := canaryCredentialRequest(t, target, logger, base)
	capture := credentialCanaryCapture{Args: os.Args, Status: status, Logs: logs.String()}
	if err != nil {
		capture.Error = err.Error()
	}
	data, err := json.Marshal(capture)
	if err != nil || os.WriteFile(capturePath, data, 0o600) != nil {
		t.Fatal("could not save the canary process observations")
	}
	if status != 0 {
		fmt.Printf("HTTP %d\n", status)
	} else {
		fmt.Fprintln(os.Stderr, "request failed")
	}
}

func canaryCredentialRequest(t *testing.T, target string, logger *slog.Logger, base http.RoundTripper) (int, error) {
	t.Helper()
	files, set, err := cipherclient.DispatchTokenFiles(os.Getenv)
	if err != nil {
		return 0, err
	}
	var transport http.RoundTripper
	if set {
		transport, err = cipherclient.NewTokenFilesTransport(files, base)
		if err != nil {
			return 0, err
		}
	} else {
		u, err := url.Parse(target)
		if err != nil {
			return 0, err
		}
		credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
			Getenv: os.Getenv, Origin: u.Scheme + "://" + u.Host, Log: logger,
		})
		if err != nil {
			return 0, err
		}
		transport = credential.Transport(base)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func TestCredentialCanaryCoversEveryRoute(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"kubernetes", "metadata", "pool", "github-actions", "github-actions-file", "pane", "device-login", "sign-in", "token-file", "dispatch-files"} {
		t.Run(route, func(t *testing.T) {
			marker := "fixture-canary-" + uuid.NewString()
			secrets := map[string]string{"planted value": marker}
			var subject, actor, tokenType string
			type exchangeInput struct{ subject, actor, tokenType string }
			var expected atomic.Pointer[exchangeInput]
			var refusing atomic.Bool
			var exchanges atomic.Int64
			var presentations atomic.Int64
			var tokenPosts atomic.Int64
			countTokenPost := func(r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/oauth/token" {
					tokenPosts.Add(1)
				}
			}
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				countTokenPost(r)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil || r.Header.Get("DPoP") == "" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if route == "device-login" && r.PostForm.Get("grant_type") == "refresh_token" && r.PostForm.Get("refresh_token") == marker+"-refresh" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"token_type": "DPoP", "access_token": marker, "expires_in": 3600, "scope": "machine",
						"credential_id": "canary-device", "credential_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
						"refresh_token": marker + "-rotated",
					})
					return
				}
				got := r.PostForm.Get("subject_token")
				if route == "sign-in" {
					got, _ = internal.PersonOf(got)
				}
				want := expected.Load()
				if want == nil || got != want.subject || got == "" || r.PostForm.Get("subject_token_type") != want.tokenType ||
					r.PostForm.Get("actor_token") != want.actor || r.PostForm.Get("grant_type") != cipherclient.GrantTypeTokenExchange {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				exchanges.Add(1)
				if refusing.Load() {
					if route == "github-actions-file" {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request", "error_description": marker})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": marker + "-session-access", "token_type": "DPoP", "expires_in": 3600})
			}))
			t.Cleanup(broker.Close)
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				countTokenPost(r)
				if r.Header.Get("Authorization") != "DPoP "+marker+"-session-access" || r.Header.Get("DPoP") == "" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				presentations.Add(1)
				_, _ = io.WriteString(w, r.Header.Get("Authorization"))
			}))
			t.Cleanup(service.Close)
			env := environment{"HOME": t.TempDir(), "AGENT_SECRETS_MACHINE_IDENTITY": route, "AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_SESSION": "canary-session"}
			keyDir, key, keyPEM := writeKeyDir(t)
			for name, value := range keySecrets(t, "fixture proof key", key) {
				secrets[name] = value
			}
			var credentialPath string
			switch route {
			case "kubernetes", "github-actions-file":
				env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = writeSecretFile(t, marker+"-subject", marker)
				env["AGENT_SECRETS_KEY_DIR"] = keyDir
				subject, tokenType = marker, oauthwire.SubjectTokenTypeKubernetes
				if route == "github-actions-file" {
					env["AGENT_SECRETS_MACHINE_IDENTITY"], tokenType = "github-actions", oauthwire.SubjectTokenTypeGitHub
				}
			case "metadata", "sign-in":
				issuer := oidctest.New(t)
				issuerKey := issuer.PublishKey(t, "metadata-key")
				const audience = "https://metadata.example"
				account := metadataAccount{email: "machine@example.iam.gserviceaccount.com"}
				account.assertion = issuer.Mint(t, issuerKey, map[string]any{
					"iss": issuer.URL(), "sub": account.email, "email": account.email, "aud": audience, "jti": marker,
					"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
				})
				secrets["metadata identity token"] = account.assertion
				env["GCE_METADATA_HOST"] = serveCanaryMetadata(t, account, audience)
				env["AGENT_SECRETS_MACHINE_AUDIENCE"] = audience
				env["AGENT_SECRETS_MACHINE_IDENTITY"] = "metadata"
				subject, tokenType = account.assertion, oauthwire.SubjectTokenTypeGoogle
				if route == "sign-in" {
					env["AGENT_SECRETS_SIGNIN_DIR"] = t.TempDir()
					person := configureMetadataActorSignIn(t, env, keyPEM, keyThumbprint(t, key))
					store := internal.SignInStore{Dir: env["AGENT_SECRETS_SIGNIN_DIR"]}
					signIn, err := store.Read(store.Path(person))
					secret, readErr := os.ReadFile(env["AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"])
					if err != nil || readErr != nil || signIn.RefreshToken == "" || len(secret) == 0 {
						t.Fatal("the sign-in fixture has no issuer credentials")
					}
					secrets["sign-in refresh token"], secrets["sign-in client secret"] = signIn.RefreshToken, string(secret)
					subject, tokenType, actor = person, oauthwire.SubjectTokenTypePerson, account.assertion
				}
			case "pool", "github-actions":
				configureCanaryProvider(t, env, route, marker)
				subject, tokenType = marker, oauthwire.SubjectTokenTypeGoogle
				if route == "github-actions" {
					tokenType = oauthwire.SubjectTokenTypeGitHub
					secrets["GitHub Actions request token"] = env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"]
				}
			case "pane":
				subject, tokenType = "account:system:serviceaccount:example:"+marker, oauthwire.SubjectTokenTypePaneSession
				env["AGENT_SECRETS_PANE_REGISTRAR"], env["AGENT_SECRETS_KEY_DIR"] = subject, keyDir
			case "device-login":
				subject, tokenType = marker, oauthwire.SubjectTokenTypeAccessToken
				env["AGENT_SECRETS_DEVICE_LOGIN_FILE"] = writeCanaryDeviceLogin(t, broker.URL, marker, key)
			case "token-file", "dispatch-files":
				credentialPath = configureCanaryTokenFiles(t, env, route, marker, service.URL, keyDir, keyPEM)
			}
			expected.Store(&exchangeInput{subject, actor, tokenType})
			for _, reject := range []bool{false, true} {
				refusing.Store(reject)
				if route == "github-actions" {
					env["XDG_RUNTIME_DIR"] = cacheRigRuntimeDir(t)
				}
				if reject && credentialPath != "" {
					if err := os.Remove(credentialPath); err != nil {
						t.Fatal("could not remove the fixture credential")
					}
				}
				beforeSends, beforeTrades, beforePosts := presentations.Load(), exchanges.Load(), tokenPosts.Load()
				checkCredentialCanaryProcess(t, executable, env, service.URL, secrets, reject, credentialPath == "")
				wantSends, wantTrades := int64(1), int64(1)
				if reject {
					wantSends = 0
				}
				if credentialPath != "" {
					wantTrades = 0
				}
				if sends, trades := presentations.Load()-beforeSends, exchanges.Load()-beforeTrades; sends != wantSends || trades != wantTrades {
					t.Errorf("reject=%t: got %d valid origin requests and %d accepted exchange inputs, want %d and %d", reject, sends, trades, wantSends, wantTrades)
				}
				posts := tokenPosts.Load() - beforePosts
				if credentialPath == "" && posts < 1 {
					t.Errorf("reject=%t: UNKNOWN: the token-endpoint counter saw no POST from a route that trades, so it cannot show a file-backed route's", reject)
				}
				if credentialPath != "" && posts != 0 {
					t.Errorf("reject=%t: the file-backed credential made %d POSTs to a token endpoint, at the broker or the service, want none: it reads its files and trades nothing", reject, posts)
				}
				if route == "github-actions" && !reject {
					requireCanaryCacheEntry(t, env["XDG_RUNTIME_DIR"], marker+"-session-access", secrets)
				}
			}
			if route == "device-login" {
				refusing.Store(false)
				binary := buildSessionRequest(t)
				run := runCommand(t, binary, env, service.URL+originPath)
				run.checkSecrets(t, secrets, nil)
				run.checkHTTPResult(t, http.StatusOK, 0)
			}
		})
	}
}

func checkCredentialCanaryProcess(t *testing.T, executable string, env environment, origin string, secrets map[string]string, reject, trades bool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.json")
	run := runCommand(t, executable, env.with("TEST_CREDENTIAL_CANARY_CAPTURE", path), "-test.run=^TestCredentialCanaryChild$", "--", origin+originPath)
	run.checkSecrets(t, secrets, nil)
	data, err := os.ReadFile(path)
	var capture credentialCanaryCapture
	if run.code != 0 || err != nil || json.Unmarshal(data, &capture) != nil || len(capture.Args) != 4 {
		t.Fatalf("the canary subprocess did not record a request and its argv (exit %d)", run.code)
	}
	for _, arg := range capture.Args {
		requireNoSecret(t, "a command argument", arg, secrets)
	}
	requireNoSecret(t, "the returned error", capture.Error, secrets)
	requireNoSecret(t, "the captured log", capture.Logs, secrets)
	if reject {
		if capture.Error == "" || capture.Status != 0 || run.stderr == "" {
			t.Error("the refusal did not propagate to the subprocess")
		}
	} else if capture.Error != "" || capture.Status != http.StatusOK || !strings.Contains(run.stdout, "HTTP 200\n") || trades && capture.Logs == "" {
		t.Error("the successful subprocess did not record its request result and exchange diagnostics")
	}
}

func requireCanaryCacheEntry(t *testing.T, runtime, accessToken string, secrets map[string]string) {
	t.Helper()
	dir := filepath.Join(runtime, "legion", "tokens")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("could not list the session cache directory")
	}
	var entries [][]byte
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatal("could not read a session cache file")
		}
		requireNoSecret(t, "the session cache file "+file.Name(), strings.ReplaceAll(string(data), accessToken, ""), secrets)
		if !strings.HasSuffix(file.Name(), ".lock") {
			entries = append(entries, data)
		}
	}
	if len(entries) != 1 {
		t.Fatalf("the session cache held %d entries after one trade, want one", len(entries))
	}
	var entry struct {
		Token struct {
			AccessToken string `json:"access_token"`
		} `json:"token"`
	}
	if json.Unmarshal(entries[0], &entry) != nil || entry.Token.AccessToken != accessToken {
		t.Fatal("the session cache entry does not hold the traded session token")
	}
}

func serveCanaryMetadata(t *testing.T, account metadataAccount, audience string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = io.WriteString(w, account.email+"\n")
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			if r.URL.Query().Get("audience") != audience || r.URL.Query().Get("format") != "full" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, account.assertion)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func writeCanaryDeviceLogin(t *testing.T, broker, marker string, key *ecdsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not encode the fixture device key")
	}
	data, err := json.Marshal(map[string]any{
		"key": base64.StdEncoding.EncodeToString(der), "credential_id": "canary-device", "refresh_token": marker + "-refresh",
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "broker": broker,
	})
	if err != nil {
		t.Fatal("could not encode the fixture device login")
	}
	return writeSecretFile(t, marker+"-device.json", string(data))
}

func configureCanaryTokenFiles(t *testing.T, env environment, route, marker, service, keyDir, keyPEM string) string {
	t.Helper()
	if route == "dispatch-files" {
		clear(env)
		env["HOME"] = t.TempDir()
		env["DISPATCH_URL"] = service
		env["DISPATCH_BROKER_TOKEN_FILE"] = writeSecretFile(t, marker+"-token", marker+"-session-access")
		env["DISPATCH_BROKER_DPOP_KEY_FILE"] = writeSecretFile(t, marker+"-key.pem", keyPEM)
		return env["DISPATCH_BROKER_TOKEN_FILE"]
	}
	data, err := json.Marshal(map[string]any{
		"token_type": "DPoP", "access_token": marker + "-session-access",
		"expires_at": time.Now().Add(time.Hour), "session": env["AGENT_SECRETS_SESSION"],
	})
	if err != nil {
		t.Fatal("could not encode the fixture runtime token")
	}
	path := writeSecretFile(t, marker+"-token.json", string(data))
	env["CIPHER_TOKEN_FILE"], env["AGENT_SECRETS_KEY_DIR"] = path, keyDir
	return path
}

func configureCanaryProvider(t *testing.T, env environment, route, marker string) {
	t.Helper()
	const poolAccount = "canary@example.iam.gserviceaccount.com"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case route == "github-actions" && r.URL.Path == "/"+marker && r.Method == http.MethodGet &&
			r.Header.Get("Authorization") == "bearer "+marker+"-request":
			_ = json.NewEncoder(w).Encode(map[string]string{"value": marker})
		case route == "pool" && r.URL.Path == "/v1/token" && r.Method == http.MethodPost:
			var form struct{ SubjectToken string }
			if json.NewDecoder(r.Body).Decode(&form) != nil || form.SubjectToken != marker+"-projected" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": marker + "-federated"})
		case route == "pool" && r.URL.Path == "/v1/projects/-/serviceAccounts/"+poolAccount+":generateIdToken" &&
			r.Method == http.MethodPost && r.Header.Get("Authorization") == "Bearer "+marker+"-federated":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": marker})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	env["AGENT_SECRETS_MACHINE_AUDIENCE"] = "https://audience.example"
	if route == "github-actions" {
		env["ACTIONS_ID_TOKEN_REQUEST_URL"] = server.URL + "/" + marker
		env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] = marker + "-request"
		return
	}
	env["TEST_CREDENTIAL_CANARY_GOOGLE"] = server.URL
	env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = writeSecretFile(t, marker+"-projected", marker+"-projected")
	env["AGENT_SECRETS_POOL_ACCOUNT"] = poolAccount
	env["AGENT_SECRETS_POOL_AUDIENCE"] = "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/example/providers/example"
}
